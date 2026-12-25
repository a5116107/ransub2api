"""Exercise upgrades, rollback and mixed-node shared state on disposable local data."""
import argparse
import base64
from concurrent.futures import ThreadPoolExecutor
from datetime import datetime, timedelta, timezone
import hashlib
import json
import os
import re
import secrets
import subprocess
import tarfile
import time
from pathlib import Path, PurePosixPath
from urllib.parse import parse_qs, urlencode, urlsplit
from uuid import uuid4


LABEL = 'io.ransub2api.rehearsal'
ROLLBACK_SQL = 'deploy/check-v2255-rollback.sql'
MIXED_HISTORY_FIXTURE = 'backend/internal/repository/testdata/v2255_mixed_history.sql'
# Same full journal digest as .9; only the pinned .14 release, not a development build.
MIXED_HISTORY_BUNDLE = ('2.25.5-ransub.14', '191ee122b23bedb3cd1c1b60bef5ecc5298c1e02')
# Each settled turn adds a usage row, a claim and a quote. The seeded bill has only usage.
HTTP_SETTLED = 6 + 2  # successful streams and drained cancellations
THROUGH_WS_SETTLED = HTTP_SETTLED + 6 * 3  # one holder and two recovery turns per case
OVERLAP_SETTLED = THROUGH_WS_SETTLED + 8 + 4  # recoveries and reported partial turns
HTTP_CLIENT = '''import json,sys
from urllib.request import Request,ProxyHandler,build_opener
from urllib.error import HTTPError,URLError
p=json.load(sys.stdin)
r=Request('http://127.0.0.1:8080'+p['path'],headers=p['headers'],method=p['method'],
          data=None if p['body'] is None else (p['body'] if isinstance(p['body'],str) else json.dumps(p['body'])).encode())
try:
    with build_opener(ProxyHandler({})).open(r,timeout=4) as response:
        result={'status':response.status,'data':json.load(response)}
except HTTPError as error:
    result={'status':error.code}
    if error.code in (401,403) and p['path'].startswith(('/api/v1/app-oauth/', '/api/v1/admin/oauth-apps')):
        try:
            reason=json.loads(error.read(4096)).get('reason')
            if reason in ('model_unavailable','group_unavailable','app_disabled','invalid_token','insufficient_scope'):
                result['reason']=reason
        except (ValueError,AttributeError):
            pass
except (URLError,TimeoutError,ConnectionError):
    result={'status':0}
print(json.dumps(result))
'''

# Small, bounded RFC6455 fixture codec shared by the actual client and server.
# No compression/extensions are negotiated, and payloads never leave the fixture.
WEBSOCKET_IO = r'''import base64,hashlib,secrets,socket,struct
def ws_exact(stream,size):
    value=b''
    while len(value)<size:
        chunk=stream.read(size-len(value))
        if not chunk:raise EOFError('WebSocket peer closed')
        value+=chunk
    return value
def ws_read(stream,masked):
    a,b=ws_exact(stream,2)
    if a&0x70 or not a&0x80 or bool(b&0x80)!=masked:
        raise ValueError('unsupported fixture WebSocket frame')
    size=b&127
    if size==126:size=struct.unpack('!H',ws_exact(stream,2))[0]
    elif size==127:size=struct.unpack('!Q',ws_exact(stream,8))[0]
    if size>1048576 or (a&15>=8 and size>125):raise ValueError('fixture frame too large')
    mask=ws_exact(stream,4) if masked else b''
    data=ws_exact(stream,size)
    if mask:data=bytes(v^mask[i%4] for i,v in enumerate(data))
    return a&15,data
def ws_send(sock,opcode,data,masked):
    size=len(data)
    if size>1048576:raise ValueError('fixture frame too large')
    prefix=bytes([0x80|opcode,(0x80 if masked else 0)|(size if size<126 else 126 if size<65536 else 127)])
    if size>=126:prefix+=struct.pack('!H' if size<65536 else '!Q',size)
    if masked:
        mask=secrets.token_bytes(4);prefix+=mask
        data=bytes(v^mask[i%4] for i,v in enumerate(data))
    sock.sendall(prefix+data)
def ws_accept(key):
    return base64.b64encode(hashlib.sha1((key+'258EAFA5-E914-47DA-95CA-C5AB0DC85B11').encode()).digest()).decode()
'''

# This upstream lives on the rehearsal's internal network. It emits no model
# claims and never forwards a request outside the fixture.
REQUEST_UPSTREAM = WEBSOCKET_IO + r'''import json,threading,time
from http.server import BaseHTTPRequestHandler,ThreadingHTTPServer
lock=threading.Lock()
gate=threading.Event();gate.set()
state={'active':0,'peak':0,'calls':0,'hold_next':False,'partial_usage_next':False,
       'ws_calls':0,'ws_continuations':0,'ws_cancelled':0}
class Handler(BaseHTTPRequestHandler):
    def log_message(self,*args):pass
    def reply(self,body):
        data=json.dumps(body).encode()
        self.send_response(200);self.send_header('Content-Type','application/json')
        self.send_header('Content-Length',str(len(data)));self.end_headers();self.wfile.write(data)
    def do_GET(self):
        if self.path=='/v1/responses' and self.headers.get('Upgrade','').lower()=='websocket':
            self.websocket();return
        with lock:self.reply(dict(state))
    def websocket(self):
        self.send_response(101);self.send_header('Upgrade','websocket');self.send_header('Connection','Upgrade')
        self.send_header('Sec-WebSocket-Accept',ws_accept(self.headers['Sec-WebSocket-Key']));self.end_headers()
        self.close_connection=True;self.connection.settimeout(35)
        previous=None
        try:
            while True:
                opcode,raw=ws_read(self.rfile,True)
                if opcode==8:
                    ws_send(self.connection,8,raw,False);return
                if opcode==9:ws_send(self.connection,10,raw,False);continue
                if opcode==10:continue
                if opcode!=1:raise ValueError('fixture expected text')
                body=json.loads(raw)
                if body.get('type')!='response.create':raise ValueError('fixture expected response.create')
                if body.get('previous_response_id'):
                    if body['previous_response_id']!=previous:raise ValueError('fixture continuation changed')
                    with lock:state['ws_continuations']+=1
                with lock:state['ws_calls']+=1
                def emit(event):ws_send(self.connection,1,json.dumps(event).encode(),False)
                previous=self.generate(body,emit)
        except (EOFError,OSError,TimeoutError,ValueError):return
    def do_POST(self):
        size=int(self.headers.get('Content-Length','0'))
        body=json.loads(self.rfile.read(size) or b'{}')
        if self.path=='/arm':
            with lock:
                if state['active']:self.send_error(409);return
                state['hold_next']=True;state['partial_usage_next']=body.get('partial_usage') is True;gate.clear()
            self.reply({'armed':True});return
        if self.path=='/release':
            gate.set();self.reply({'released':True});return
        if self.path!='/v1/responses':self.send_error(404);return
        self.send_response(200);self.send_header('Content-Type','text/event-stream');self.end_headers()
        def emit(event):
            self.wfile.write(('data: '+json.dumps(event)+'\n\n').encode());self.wfile.flush()
        self.generate(body,emit)
    def generate(self,body,emit):
        with lock:
            state['active']+=1;state['calls']+=1
            state['peak']=max(state['peak'],state['active'])
            hold=state['hold_next'];state['hold_next']=False
            partial_usage=state['partial_usage_next'];state['partial_usage_next']=False
            number=state['calls']
        try:
            rid='resp_rehearsal_'+str(number)
            emit({'type':'response.created','response':{'id':rid,'status':'in_progress'}})
            if partial_usage:
                emit({'type':'response.in_progress','response':{'id':rid,'status':'in_progress','model':body['model'],
                      'usage':{'input_tokens':3,'output_tokens':2}}})
            emit({'type':'response.output_text.delta','delta':'fixture OK'})
            deadline=time.monotonic()+30
            while hold and not gate.wait(.1):
                if time.monotonic()>=deadline:raise TimeoutError('fixture release deadline')
                if self.headers.get('Upgrade','').lower()=='websocket':
                    ws_send(self.connection,9,b'fixture heartbeat',False)
                else:
                    self.wfile.write(b': fixture heartbeat\n\n');self.wfile.flush()
            emit({'type':'response.completed','response':{'id':rid,'status':'completed','model':body['model'],
                  'output':[{'type':'message','role':'assistant','content':[{'type':'output_text','text':'fixture OK'}]}],
                  'usage':{'input_tokens':16,'output_tokens':4}}})
            return rid
        except OSError as error:
            if hold and not isinstance(error,TimeoutError) and self.headers.get('Upgrade','').lower()=='websocket':
                with lock:state['ws_cancelled']+=1
        finally:
            with lock:state['active']-=1
ThreadingHTTPServer(('0.0.0.0',8787),Handler).serve_forever()
'''

STREAM_CLIENT = WEBSOCKET_IO + r'''import json,sys,time
from urllib.request import Request,ProxyHandler,build_opener
from urllib.error import HTTPError,URLError
p=json.load(sys.stdin)
headers={'Content-Type':'application/json','Authorization':'Bearer '+p['key'],
         'session_id':p['case'],'X-Request-ID':p['case']}
request=Request('http://127.0.0.1:8080/v1/responses',headers=headers,
                data=json.dumps({'model':'gpt-6.1-sol','input':p['case'],'stream':True,
                                 'store':False,'max_output_tokens':32}).encode())
result={'status':0,'completed':0,'deltas':0,'errors':0,'cancelled':False,'client_request_id':'','error_code':''}
if p.get('websocket'):
    result.update(close_code=0,response_ids=[],active_response_id='')
    with socket.create_connection(('127.0.0.1',8080),timeout=15) as sock:
        with sock.makefile('rb',buffering=0) as stream:
            key=base64.b64encode(secrets.token_bytes(16)).decode()
            raw=('GET /v1/responses HTTP/1.1\r\nHost: 127.0.0.1:8080\r\nUpgrade: websocket\r\n'
                 'Connection: Upgrade\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: '+key+'\r\n'
                 'Authorization: Bearer '+p['key']+'\r\nSession_id: '+p['case']+'\r\nX-Request-ID: '+p['case']+'\r\n\r\n')
            sock.sendall(raw.encode())
            status=stream.readline(8192).decode().split();result['status']=int(status[1])
            received={};total=0
            while True:
                line=stream.readline(8192);total+=len(line)
                if total>65536 or not line:raise ValueError('invalid fixture handshake')
                if line==b'\r\n':break
                name,value=line.decode().split(':',1);received[name.lower()]=value.strip()
            result['client_request_id']=received.get('x-client-request-id','')
            if result['status']!=101:raise ValueError('fixture WebSocket upgrade failed')
            if received.get('sec-websocket-accept')!=ws_accept(key):raise ValueError('invalid fixture WebSocket accept')
            for turn in range(p.get('turns',1)):
                body={'type':'response.create','model':'gpt-6.1-sol','input':p['case'],'store':False,'max_output_tokens':32}
                if result['response_ids']:body['previous_response_id']=result['response_ids'][-1]
                ws_send(sock,1,json.dumps(body).encode(),True)
                deadline=time.monotonic()+35
                while time.monotonic()<deadline:
                    opcode,raw=ws_read(stream,False)
                    if opcode==8:
                        result['close_code']=struct.unpack('!H',raw[:2])[0] if len(raw)>=2 else 1005
                        break
                    if opcode==9:ws_send(sock,10,raw,True);continue
                    if opcode==10:continue
                    if opcode!=1:raise ValueError('fixture expected text event')
                    event=json.loads(raw);kind=event.get('type')
                    if kind in ('response.created','response.in_progress'):
                        result['active_response_id']=event.get('response',{}).get('id','')
                    if kind in ('response.failed','response.incomplete','error'):
                        result['errors']+=1
                        result['error_code']=event.get('error',{}).get('code','')
                    if kind=='response.output_text.delta' and event.get('delta'):
                        result['deltas']+=1
                        if p.get('cancel'):
                            result['cancelled']=True;break
                    if kind=='response.completed':
                        result['completed']+=1;result['response_ids'].append(event['response']['id']);break
                else:raise ValueError('fixture WebSocket terminal absent')
                if result['close_code'] or result['cancelled']:break
            if p.get('cancel')=='abort':sock.shutdown(socket.SHUT_RDWR)
            elif not result['close_code']:ws_send(sock,8,struct.pack('!H',1000),True)
    print(json.dumps(result));raise SystemExit(0)
try:
    with build_opener(ProxyHandler({})).open(request,timeout=15) as response:
        result.update(status=response.status,client_request_id=response.headers.get('x-client-request-id',''))
        for line in response:
            if not line.startswith(b'data:'):continue
            event=json.loads(line[5:]);kind=event.get('type')
            if kind=='response.completed':result['completed']+=1
            if kind in ('response.failed','response.incomplete','error'):result['errors']+=1
            if kind=='response.output_text.delta' and event.get('delta'):
                result['deltas']+=1
                if p.get('cancel'):
                    result['cancelled']=True;break
except HTTPError as error:
    result.update(status=error.code,client_request_id=error.headers.get('x-client-request-id',''))
    try:result['error_code']=json.loads(error.read(65536)).get('error',{}).get('code','')
    except (ValueError,AttributeError):pass
except (URLError,TimeoutError,ConnectionError):result['status']=0
print(json.dumps(result))
'''

MIXED_KEY = 'synthetic-rehearsal-shared-upstream-key'

# The disposable single-node Redis uses DB 0. Do not expose key names in evidence.
REDIS_FUNDING_CHECK = """
local cursor = '0'
repeat
    local page = redis.call('SCAN', cursor, 'MATCH', 'billing:*', 'COUNT', 100)
    cursor = page[1]
    for _, key in ipairs(page[2]) do
        if key:match('^billing:inflight') or key:match('^billing:transfer:') then return 1 end
    end
until cursor == '0'
return 0
"""
REDIS_FUNDING_FIXTURE = """
local key, member, kind = KEYS[1], ARGV[1], ARGV[2]
if ARGV[3] == 'create' then
    if redis.call('EXISTS', key) == 1 then return 0 end
    if kind == 'index' then return redis.call('ZADD', key, '+inf', member) end
    if kind == 'amount' then return redis.call('HSET', key, member, '4.5') end
    redis.call('SET', key, member)
    return 1
end
if kind == 'index' then return redis.call('ZREM', key, member) end
if kind == 'amount' then return redis.call('HDEL', key, member) end
if redis.call('GET', key) ~= member then return 0 end
return redis.call('DEL', key)
"""


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


def tar_executable(archive):
    # The online updater matches either basename, even in a nested directory.
    roots = ('sub2api', './sub2api')
    members = [m for m in archive.getmembers() if m.name in roots or
               (m.isfile() and PurePosixPath(m.name).name in ('sub2api', 'sub2api.exe'))]
    if len(members) != 1 or members[0].name not in roots or not members[0].isfile():
        raise ValueError('archive must contain one regular sub2api binary')
    return members[0]


class Rehearsal:
    def __init__(self, args):
        self.args = args
        self.owner = args.candidate_sha
        self.run_id = uuid4().hex
        self.snapshot_until = getattr(args, 'snapshot_until', None)
        self.prefix = 'ransub-upgrade-' + self.owner[:12]
        self.endpoint = None
        self.resources = []
        self.password = secrets.token_urlsafe(32) + '!Aa9'
        self.jwt = secrets.token_hex(32)
        self.app_secrets = set()
        self.request_keys = []
        self.baseline = Path(args.scratch).resolve() / 'baseline-sub2api'
        self.candidate = Path(args.candidate).absolute()
        self.bundle_sql = None
        self.extracted = {}
        self.result = {'source': self.owner, 'run_id': self.run_id, 'production_changed': False,
                       'rollout_mode': 'drained_serial', 'mixed_version_isolation_verified': False,
                       'stages': [], 'cleanup': [], 'passed': False}

    def redacted_tail(self, text, limit):
        # Truncating first could leave a partial credential at the start of the excerpt.
        values = {self.password, self.jwt, MIXED_KEY, *self.app_secrets, *self.request_keys}
        for secret in sorted(values, key=len, reverse=True):
            if secret:
                text = text.replace(secret, '[redacted]')
        return text[-limit:]

    def docker(self, *args, input=None, check=True):
        command = ['docker']
        env = os.environ.copy()
        if self.endpoint is None:
            require(args[:2] == ('context', 'inspect'), 'Docker endpoint not verified')
        else:
            # Pin the verified socket even if the default context changes during cleanup.
            command.extend(('--host', self.endpoint))
            env.pop('DOCKER_CONTEXT', None)
            env.pop('DOCKER_HOST', None)
        try:
            result = subprocess.run([*command, *args], env=env, input=input, capture_output=True,
                                    text=True, encoding='utf-8', timeout=180)
        except subprocess.TimeoutExpired:
            raise RuntimeError('Docker operation timed out: ' + args[0]) from None
        if check and result.returncode:
            # Commands may carry generated credentials. Do not include argv or
            # unfiltered application/engine output in errors or evidence.
            detail = self.redacted_tail(result.stderr, 2000)
            self.result['docker_failure'] = {'operation': args[0], 'stderr_tail': detail}
            raise RuntimeError('Docker operation failed: ' + args[0])
        return result

    def preflight(self):
        if getattr(self.args, 'video_recovery', False):
            require(self.args.l1_peer == 'candidate', 'video recovery needs --l1-peer candidate')
        if getattr(self.args, 'app_rollback', False):
            require(getattr(self.args, 'overlap_requests', False), 'application rollback needs --overlap-requests')
        cutoff = self.snapshot_until
        if cutoff is not None:
            require(getattr(self.args, 'overlap_requests', False), 'admin snapshots need --overlap-requests')
            require(cutoff > datetime.min.replace(tzinfo=timezone.utc) + timedelta(hours=36),
                    'cutoff must allow the full historical usage window')
            require(cutoff <= datetime.now(timezone.utc) - timedelta(days=1), 'fixed snapshot must end at least 24 hours ago')
        require(re.fullmatch(r'[0-9a-f]{40}', self.owner), 'invalid candidate source SHA')
        candidate = self.candidate
        require(candidate.is_file() and not candidate.is_symlink(), 'candidate must be a regular file')
        with candidate.open('rb') as stream:
            header = stream.read(20)
        require(header[:6] == b'\x7fELF\x02\x01' and header[18:20] == b'\x3e\x00',
                'candidate must be a Linux amd64 ELF binary')
        endpoint = os.environ.get('DOCKER_HOST')
        if os.environ.get('DOCKER_CONTEXT') or not endpoint:
            endpoint = self.docker('context', 'inspect', '--format', '{{.Endpoints.docker.Host}}').stdout.strip()
        require(re.fullmatch(r'unix:///(?!/)[^\r\n\x00]+|npipe:////\./pipe/[^/\\\r\n\x00]+', endpoint),
                'rehearsal requires a local Docker endpoint')
        self.endpoint = endpoint
        for image in (self.args.runtime_image, self.args.postgres_image, self.args.redis_image):
            self.docker('image', 'inspect', image)
        names = [self.prefix + suffix for suffix in ('-legacy', '', '-db', '-redis', '-app',
                                                     '-version-baseline', '-version-candidate')]
        if getattr(self.args, 'overlap_config', False) or getattr(self.args, 'overlap_requests', False):
            names.append(self.prefix + '-peer')
        if getattr(self.args, 'overlap_requests', False):
            names.append(self.prefix + '-upstream')
        for name in names:
            kind = 'network' if name == self.prefix else 'container'
            require(self.docker(kind, 'inspect', name, check=False).returncode != 0,
                    'existing rehearsal resource requires owner recovery: ' + name)
        require(not self.baseline.exists() and not self.baseline.is_symlink(),
                'scratch baseline already exists; preserve it before retrying')

    def create(self, kind, *args):
        command = ('network', 'create') if kind == 'network' else ('run', '--pull', 'never', '-d')
        # Docker may create the resource before the CLI loses its receipt.
        name = args[-1] if kind == 'network' else args[args.index('--name') + 1]
        self.resources.append((kind, name))
        identity = self.docker(*command, '--label', LABEL + '=' + self.owner,
                               '--label', LABEL + '.run=' + self.run_id, *args).stdout.strip()
        require(re.fullmatch(r'[0-9a-f]{64}', identity), 'Docker did not return a resource ID')
        self.resources[-1] = (kind, identity)
        return identity

    def cleanup(self):
        while self.resources:
            kind, reference = self.resources.pop()
            pending = reference.startswith(self.prefix)
            entry = {'kind': kind, 'name' if pending else 'id': reference, 'removed': False}
            self.result['cleanup'].append(entry)
            labels = '.Config.Labels' if kind == 'container' else '.Labels'
            scope = ('{{.Id}} {{index ' + labels + ' "' + LABEL + '"}} '
                     '{{index ' + labels + ' "' + LABEL + '.run"}}')
            try:
                inspected = self.docker(kind, 'inspect', '--format', scope, reference, check=False)
                if inspected.returncode == 0:
                    fields = inspected.stdout.split()
                    require(len(fields) == 3 and fields[1:] == [self.owner, self.run_id], 'cleanup ownership mismatch')
                    identity = fields[0]
                    require(re.fullmatch(r'[0-9a-f]{64}', identity) and (pending or identity == reference),
                            'cleanup ID mismatch')
                    entry['id'] = identity
                    command = ('rm', '-f', '-v', identity) if kind == 'container' else ('network', 'rm', identity)
                    self.docker(*command)
                else:
                    # A timed-out create may still complete after a negative name lookup.
                    require(not pending and re.search(r'No such (?:object|container|network)|network .* not found',
                                                       inspected.stderr, re.I), 'resource state is unknown')
                entry['removed'] = True
            except (RuntimeError, OSError, subprocess.SubprocessError):
                continue

        if any(not item['removed'] for item in self.result['cleanup']):
            self.result['passed'] = False
            return
        for role, (path, created, expected) in self.extracted.items():
            try:
                require(os.path.samestat(created, path.lstat()), f'extracted {role} was replaced; retained')
                with path.open('rb') as binary:
                    require(hashlib.file_digest(binary, 'sha256').digest() == expected.digest(),
                            f'extracted {role} was modified; retained')
                require(os.path.samestat(created, path.lstat()), f'extracted {role} was replaced; retained')
                path.unlink()
            except FileNotFoundError:
                continue
            except RuntimeError as error:
                self.result.update(passed=False, cleanup_error=str(error))
            except OSError:
                self.result.update(passed=False, cleanup_error=f'could not remove extracted {role}')

    def stop_app(self, app=None, *, restart_token=None):
        kind, identity = self.resources[-1]
        require(kind == 'container' and identity == (app or self.app), 'application cleanup order changed')
        if restart_token is None:
            self.docker('stop', '--time', '20', identity)
        else:
            require(identity == self.app and restart_token, 'expected active candidate and admin login')
            receipt = self.api('POST', '/api/v1/admin/system/restart', {}, restart_token)
            require(isinstance(receipt, dict) and receipt.get('operation_id'), 'missing restart receipt')
            deadline = time.monotonic() + 20
            while True:
                state = self.docker('inspect', '--format', '{{.State.Status}} {{.State.ExitCode}}', identity).stdout.strip()
                if state == 'exited 0':
                    break
                require(state == 'running 0' and time.monotonic() < deadline, 'admin restart did not exit cleanly')
                time.sleep(.2)
            logs = self.docker('logs', '--tail', '300', identity)
            text = logs.stdout + logs.stderr
            require(all(marker in text for marker in ('Service restart requested', 'Shutting down server', 'Server exited'))
                    and 'Active request drain deadline reached' not in text and 'Server forced to shutdown' not in text,
                    'admin restart did not drain successfully')
        self.docker('rm', '-v', identity)
        self.resources.pop()
        self.result['cleanup'].append({'kind': 'container', 'id': identity, 'removed': True})

    def extract(self, archive, role, digest):
        path = self.baseline if role == 'baseline' else self.candidate
        path.parent.mkdir(parents=True, exist_ok=True)
        with archive.open('rb') as stream:
            if digest:
                require(hashlib.file_digest(stream, 'sha256').hexdigest() == digest,
                        f'{role} archive changed after verification')
                stream.seek(0)
            with tarfile.open(fileobj=stream, mode='r:gz') as source:
                if role == 'candidate':
                    with source.extractfile(ROLLBACK_SQL) as check:
                        self.bundle_sql = check.read().replace(b'\r\n', b'\n').decode('utf-8')
                binary_hash = hashlib.sha256()
                member = tar_executable(source)
                with source.extractfile(member) as binary, path.open('xb') as dest:
                    self.extracted[role] = (path, os.fstat(dest.fileno()), binary_hash)
                    while data := binary.read(1024 * 1024):
                        dest.write(data)
                        binary_hash.update(data)
        path.chmod(0o755)
        return binary_hash.hexdigest()

    def version(self, binary):
        role = 'baseline' if binary == self.baseline else 'candidate'
        identity = self.create('container', '--name', self.prefix + '-version-' + role, '--network', 'none',
                               '--mount', f'type=bind,source={binary},target=/rehearsal-bin,readonly',
                               self.args.runtime_image, '/rehearsal-bin', '-version')
        require(self.docker('wait', identity).stdout.strip() == '0', f'{role} version probe failed')
        result = self.docker('logs', identity)
        return result.stdout + result.stderr

    def sql(self, query):
        return self.docker('exec', '-i', self.db, 'psql', '-X', '-v', 'ON_ERROR_STOP=1',
                           '-U', 'postgres', '-d', 'sub2api_test', '-Atq', input=query).stdout.strip()

    def api(self, method, path, body=None, token=None, *, app=None, expected_status=200,
            expected_reason=None, basic=None):
        headers = {'Content-Type': 'application/json'}
        if path == '/api/v1/admin/system/restart':
            headers['Idempotency-Key'] = str(uuid4())
        if basic:
            require(not token and method == 'POST' and path == '/api/v1/app-oauth/token', 'unexpected application exchange')
            headers['Content-Type'] = 'application/x-www-form-urlencoded'
            headers['Authorization'] = 'Basic ' + basic
            body = urlencode(body)
        elif token:
            headers['Authorization'] = 'Bearer ' + token
        result = self.docker('exec', '-i', app or self.app, 'python', '-c', HTTP_CLIENT,
                             input=json.dumps({'method': method, 'path': path, 'headers': headers, 'body': body}))
        response = json.loads(result.stdout)
        reason = ' ' + response['reason'] if 'reason' in response else ''
        require(response['status'] == expected_status, f'local API {method} {path}: HTTP {response["status"]}{reason}')
        if expected_reason:
            require(response.get('reason') == expected_reason, 'unexpected rejection reason for ' + path)
        if expected_status not in (200, 201):
            return None
        data = response['data']
        require(data.get('code', 0) == 0, 'local API rejected ' + path)
        payload = data.get('data', data)
        if isinstance(payload, dict):
            for field in ('key', 'access_token', 'refresh_token', 'client_secret'):
                value = payload.get(field)
                if isinstance(value, str) and value:
                    self.app_secrets.add(value)
        return payload

    def verify_announcement(self, token, notice_id, excluded_id, title, *, enabled, read):
        items = self.api('GET', '/api/v1/announcements', token=token)
        require(isinstance(items, list) and not any(a['id'] == excluded_id for a in items),
                'announcement targeting was not preserved')
        visible = [a for a in items if a['id'] == notice_id]
        require(len(visible) == 1 and visible[0]['title'] == title and
                visible[0].get('show_in_header') is enabled and bool(visible[0].get('read_at')) is read and
                visible[0].get('notify_mode') == 'silent', 'announcement visibility or read state changed')

    def read_historical_bill(self, token, request_id):
        require(re.fullmatch(r'[a-z0-9-]{1,64}', request_id) is not None,
                'invalid historical bill fixture request ID')
        result = self.api('GET', f'/api/v1/admin/usage?request_id={request_id}&exact_total=true', token=token)
        require(isinstance(result, dict) and isinstance(result.get('items'), list),
                'admin usage response did not contain a record list')
        matches = [item for item in result['items']
                   if isinstance(item, dict) and item.get('request_id') == request_id]
        require(len(matches) == 1, 'historical bill is not uniquely visible')
        fields = ('id', 'request_id', 'model', 'input_tokens', 'output_tokens', 'total_cost', 'actual_cost')
        return {field: matches[0].get(field) for field in fields}

    def verify_snapshot(self, stage, window, until, expected, token):
        bounds = {'from': until - timedelta(days=1), 'until': until}
        query = urlencode({k: v.isoformat() for k, v in bounds.items()})
        started = time.monotonic()
        snapshot = self.api('GET', '/api/v1/admin/upstream-operations/snapshot?' + query, token=token)
        elapsed = time.monotonic() - started
        label = f'{stage} {window} snapshot'
        require(isinstance(snapshot, dict), label + ' invalid response')
        scope = snapshot.get('scope')
        require(isinstance(scope, dict) and all(isinstance(scope.get(k), str) and
                datetime.fromisoformat(scope[k]) == v for k, v in bounds.items()),
                label + ' changed the requested window')
        sections = ('source_usage', 'quality', 'errors', 'raw_cache', 'attempts', 'model_tests', 'availability')
        for key in sections:
            section = snapshot.get(key)
            require(isinstance(section, dict) and section.get('status') == 'ready'
                    and section.get('data') is not None and not section.get('error'),
                    label + ' incomplete section: ' + key)
        usage = snapshot.get('usage')
        summary = usage.get('summary') if isinstance(usage, dict) else None
        require(isinstance(summary, dict) and type(summary.get('requests')) is int
                and expected > 0 and summary['requests'] == expected,
                label + ' usage count mismatch')
        # One account can span several model/tier buckets. The fixture has no supplier receipts.
        sources = snapshot['source_usage']['data']
        rows = sources.get('rows') if isinstance(sources, dict) else None
        require(isinstance(rows, list) and rows and type(sources.get('total')) is int
                and len(rows) == sources['total'], label + ' incomplete sources')
        dimensions = ('requested_model', 'upstream_model', 'service_tier')
        counters = ('requests', 'input_tokens', 'output_tokens', 'cache_creation_tokens', 'cache_read_tokens')
        observed = {}
        for row in rows:
            require(isinstance(row, dict) and type(row.get('account_id')) is int, label + ' invalid account')
            require(row.get('supplier_group_status') == 'pending' and all(row.get(k) is None for k in
                    ('supplier_group_id', 'supplier_provider_id', 'supplier_site_ref', 'supplier_current_name')),
                    label + ' inferred a supplier group without a receipt')
            require(all(k in row and (row[k] is None or isinstance(row[k], str)) for k in dimensions),
                    label + ' invalid source dimensions')
            key = (row['account_id'], *(row[k] for k in dimensions))
            require(key not in observed, label + ' duplicate source bucket')
            require(all(type(row.get(k)) is int and row[k] >= 0 for k in counters), label + ' invalid source count')
            observed[key] = [row[k] for k in counters]

        # Independently group the small fixture's raw bills, not the API's aggregate rows.
        bills = json.loads(self.sql(f"""SELECT jsonb_agg(jsonb_build_array(account_id,requested_model,
            upstream_model,service_tier,input_tokens,output_tokens,cache_creation_tokens,cache_read_tokens))
            FROM usage_logs WHERE created_at >= '{bounds['from'].isoformat()}' AND created_at < '{until.isoformat()}'"""))
        require(isinstance(bills, list) and len(bills) == expected, label + ' stored bill count mismatch')
        stored = {}
        for account, requested, upstream, tier, *tokens in bills:
            key = (account, *((value or '').strip(' ') or None for value in (requested, upstream, tier)))
            totals = stored.setdefault(key, [0] * len(counters))
            for index, value in enumerate((1, *tokens)):
                totals[index] += value or 0
        require(observed == stored, label + ' source buckets differ from stored bills')
        self.result.setdefault('workbench', []).append(dict(stage=stage, window=window, until=until.isoformat(),
            ready=len(sections), requests=expected, accounts=len({key[0] for key in stored}),
            buckets=len(stored), elapsed=round(elapsed, 3)))

    def verify_personal_usage(self, stage, token):
        bill = self.result['historical_bill']['snapshot']
        boundary = self.snapshot_until - timedelta(hours=12)
        day, tick = timedelta(days=1), timedelta(microseconds=1)
        windows = [(boundary - day, boundary, 0), (boundary, boundary + day, 1),
                   (boundary - tick, boundary, 0), (boundary, boundary + tick, 1),
                   (boundary + tick, boundary + 2 * tick, 0)]
        # PostgreSQL groups by the application session's UTC hour, not the query's calendar zone.
        hour = boundary.astimezone(timezone.utc).strftime('%Y-%m-%d %H:00')
        total = bill['input_tokens'] + bill['output_tokens']
        point = dict(date=hour, requests=1, input_tokens=bill['input_tokens'], output_tokens=bill['output_tokens'],
                     total_tokens=total, cost=bill['total_cost'], actual_cost=bill['actual_cost'])
        product = dict(model=bill['model'], requests=1, total_tokens=total, user_cost=bill['actual_cost'])

        def matches(row, expected):
            # JSON false/true compare equal to 0/1 in Python, but are not usage counters.
            return isinstance(row, dict) and all(row.get(k) == v and type(row[k]) is not bool
                    and (type(v) is not int or type(row[k]) is int) for k, v in expected.items())

        observed = []
        for start, end, count in windows:
            bounds = dict(start_date=start.isoformat(), end_date=end.isoformat())
            query = urlencode(dict(bounds, model=bill['model'], timezone='America/New_York'))
            label = f'{stage} personal usage [{start.isoformat()}, {end.isoformat()})'
            for path, expected in [('', bill), ('/dashboard/product-models', product)]:
                page = self.api('GET', '/api/v1/usage' + path + '?' + query, token=token)
                require(matches(page, dict(total=count)) and isinstance(page.get('items'), list)
                        and len(page['items']) == count and all(matches(row, expected) for row in page['items']),
                        label + (path or '/list') + ' mismatch')
            stats = self.api('GET', '/api/v1/usage/stats?' + query, token=token)
            require(matches(stats, dict(total_requests=count, total_tokens=total * count,
                                       total_actual_cost=bill['actual_cost'] * count)), label + ' statistics mismatch')
            chart = self.api('GET', '/api/v1/usage/dashboard/snapshot-v2?' + query +
                             '&granularity=hour&include_model_stats=false', token=token)
            require(matches(chart, dict(bounds, granularity='hour')) and 'trend' in chart,
                    label + ' chart range changed')
            trend = chart['trend'] if chart['trend'] is not None else []
            require(isinstance(trend, list) and len(trend) == count and all(matches(row, point) for row in trend),
                    label + ' trend mismatch')
            observed.append(stats['total_requests'])
        self.result.setdefault('personal_usage', []).append(dict(
            stage=stage, before=observed[0], after=observed[1], microseconds=observed[2:]))

    def verify_workbench(self, stage, token):
        if self.snapshot_until is None:
            return
        self.verify_personal_usage(stage, token)
        self.verify_snapshot(stage, 'fixed', self.snapshot_until, 1, token)
        # Use PostgreSQL's clock so no persisted turn is lost to host/container skew.
        now = datetime.fromisoformat(self.sql("SELECT clock_timestamp() AT TIME ZONE 'UTC'")).replace(tzinfo=timezone.utc)
        self.verify_snapshot(stage, 'rolling', now, self.result['billing_counts'][stage]['claims'], token)

    def start_app(self, binary, stage, *, name='app', slot=None, l1_enabled=False):
        name = slot or name
        require(name in ('app', 'legacy', 'peer'), 'invalid fixture application slot')
        env = {'AUTO_SETUP': 'true', 'DATABASE_HOST': 'db', 'DATABASE_PORT': '5432',
               'DATABASE_USER': 'postgres', 'DATABASE_PASSWORD': self.password,
               'DATABASE_DBNAME': 'sub2api_test', 'DATABASE_SSLMODE': 'disable',
               'REDIS_HOST': 'redis', 'REDIS_PORT': '6379', 'REDIS_DB': '0',
               'ADMIN_EMAIL': 'rehearsal@example.invalid', 'ADMIN_PASSWORD': self.password,
               'JWT_SECRET': self.jwt, 'SERVER_HOST': '0.0.0.0', 'SERVER_PORT': '8080',
               'SERVER_MODE': 'release', 'RUN_MODE': 'standard', 'DATA_DIR': '/app/data', 'TZ': 'UTC',
               'API_KEY_AUTH_CACHE_L1_SIZE': '1024' if l1_enabled else '0',
               'API_KEY_AUTH_CACHE_L1_TTL_SECONDS': '600'}
        command = ['/rehearsal-bin']
        if getattr(self.args, 'overlap_requests', False):
            policy = {'gateway': {'openai_ws': {'mode_router_v2_enabled': True, 'apikey_enabled': True},
                                  'upstream_key_concurrency': {'revision': 1, 'limits': {
                hashlib.sha256(MIXED_KEY.encode()).hexdigest(): 1}}}}
            env['CONFIG_FILE'] = '/app/data/rehearsal.yaml'
            launcher = ("import os,pathlib;pathlib.Path('/app/data/rehearsal.yaml').write_text("
                        + repr(json.dumps(policy)) + ");os.execv('/rehearsal-bin',['/rehearsal-bin'])")
            command = ['python', '-c', launcher]
        flags = [part for key, value in env.items() for part in ('--env', key + '=' + value)]
        app = self.create('container', '--name', self.prefix + '-' + name, '--network', self.prefix,
                               '--tmpfs', '/app/data', '--workdir', '/app',
                               '--mount', f'type=bind,source={binary},target=/rehearsal-bin,readonly',
                               *flags, self.args.runtime_image, *command)
        if name == "app":
            self.app = app
        deadline = time.monotonic() + 120
        while True:
            try:
                self.api('GET', '/health', app=app)
                break
            except (RuntimeError, TimeoutError, ConnectionError):
                state = self.docker('inspect', '--format', '{{.State.Running}}', app).stdout.strip()
                if state != 'true' or time.monotonic() >= deadline:
                    log = self.docker('logs', '--tail', '12', app, check=False)
                    self.result['startup_log'] = self.redacted_tail(log.stdout + log.stderr, 3000)
                    raise RuntimeError('local application startup failed at ' + stage)
                time.sleep(0.5)
        loaded = self.docker('exec', app, 'python', '-c',
                             "import hashlib; print(hashlib.file_digest(open('/proc/1/exe','rb'),'sha256').hexdigest())").stdout.strip()
        expected = 'baseline_binary_sha256' if Path(binary) == self.baseline else 'candidate_binary_sha256'
        require(loaded == self.result[expected], 'running binary identity mismatch at ' + stage)
        login = self.api('POST', '/api/v1/auth/login', {'email': 'rehearsal@example.invalid', 'password': self.password}, app=app)
        require(bool(login.get('access_token')), 'local login did not return an access token')
        token = login['access_token']
        compliance = self.api('GET', '/api/v1/admin/compliance', token=token, app=app)
        if compliance['required']:
            compliance = self.api('POST', '/api/v1/admin/compliance/accept', {
                'language': 'en', 'phrase': compliance['ack_phrase_en']}, token, app=app)
        require(compliance['required'] is False, 'local fixture onboarding did not complete')
        self.result['stages'].append({'stage': stage, 'health': True, 'login': True,
                                     'fixture_onboarding': True, 'container_id': app, 'loaded_sha256': loaded,
                                     'auth_l1_size': 1024 if l1_enabled else 0})
        return login['access_token']

    def seed_mixed_history(self, original):
        require(len(original) == 520, 'expected 520 migrations on the pristine baseline')
        fixture = Path(__file__).resolve().parents[2] / MIXED_HISTORY_FIXTURE
        self.sql(fixture.read_text(encoding='utf-8'))
        mixed = self.migrations()
        # Match every filename/checksum pair in the observed journal, independent of row order.
        digest = hashlib.sha256(json.dumps(mixed, sort_keys=True, separators=(',', ':')).encode()).hexdigest()
        require(digest == 'd7d4468ec6fc425d8bf34ac538210ecddd2cd92b563d642f3e0c8d760013e301',
                'mixed 2.25.5 journal digest mismatch')
        self.result['mixed_history_sha256'] = digest
        return mixed

    def migrations(self):
        return json.loads(self.sql("SELECT jsonb_object_agg(filename,checksum) FROM schema_migrations"))

    def rollback_blockers(self):
        sql = self.bundle_sql
        if sql is None:
            sql = (Path(__file__).resolve().parents[2] / ROLLBACK_SQL).read_text(encoding='utf-8')
        digest = hashlib.sha256(sql.encode()).hexdigest()
        require(self.result.setdefault('rollback_sql_sha256', digest) == digest,
                'rollback SQL changed during rehearsal')
        reasons = json.loads(self.sql(sql))
        require(isinstance(reasons, list) and all(isinstance(r, str) for r in reasons),
                'unexpected rollback check result')
        return reasons

    def require_drained(self):
        blockers = self.rollback_blockers()
        self.result['rollback_blockers'] = blockers
        require(not blockers, 'unsafe legacy rollback: ' + ', '.join(blockers))

    def exercise_cache_rollback(self, user, key, account, group):
        # No worker may see a synthetic intent. This runs only in the stopped, disposable database.
        self.require_drained()
        public_id = 'r3-' + self.run_id
        insert = f"""INSERT INTO gemini_cached_contents(public_id,user_id,api_key_id,account_id,group_id,
            upstream_name,model,upstream_model,expire_time,mutation_token,mutation_lease_until)
            VALUES('{public_id}',{user},{key},{account},{group},'cachedContents/{public_id}','fixture',
                   'models/fixture',now()+interval '1 hour','r3-patch',now()+interval '1 minute')"""
        def update(token, change):
            return f"""UPDATE gemini_cached_contents SET {change}
                WHERE public_id='{public_id}' AND mutation_token='{token}' AND deleted_at IS NULL"""

        for stage, query in (
            ('patch', insert),
            ('stale delete', update('r3-patch', "mutation_token='delete:r3',mutation_lease_until=now()-interval '1 minute'")),
            ('expired delete', update('delete:r3', "expire_time=now()-interval '1 minute'")),
        ):
            require(self.sql(query + ' RETURNING true') == 't', 'missing cache fixture: ' + stage)
            require(self.rollback_blockers() == ['gemini_cache_mutations'], stage + ' did not block rollback')
        retire = update('delete:r3', 'deleted_at=now(),mutation_token=NULL,mutation_lease_until=NULL')
        require(self.sql(retire + ' RETURNING true') == 't', 'failed to retire cache fixture')
        self.require_drained()
        self.result['gemini_cache_rollback'] = dict(patch_blocked=True, stale_delete_blocked=True,
                                                    expired_delete_blocked=True, drained=True)

    def redis_flag(self, *args):
        reply = self.docker('exec', self.redis, 'redis-cli', '-n', '0', '-e', '--raw', *args).stdout
        require(reply in ('0\n', '1\n'), 'unexpected Redis rollback check result')
        return reply == '1\n'

    def exercise_funding_rollback(self, user, key):
        # All writers are stopped. Never erase an existing lease or infer release from age or amount.
        self.require_drained()
        proof = {}
        fixture = 'r3-' + self.run_id
        for stage, state, amount in (('legacy', 'legacy', 'NULL'), ('active', 'active', 'NULL'),
                                     ('review', 'review', 'NULL'), ('bounded_zero', 'bounded', '0'),
                                     ('bounded_positive', 'bounded', '4.5')):
            inserted = self.sql(f"""INSERT INTO personal_transfer_leases(id,user_id,funding_state,reserved_amount)
                VALUES('{fixture}',{user},'{state}',{amount}) RETURNING true""")
            require(inserted == 't', 'missing personal lease fixture: ' + stage)
            require(self.rollback_blockers() == ['personal_leases'], stage + ' personal lease did not block rollback')
            removed = self.sql(f"""DELETE FROM personal_transfer_leases WHERE id='{fixture}' AND user_id={user}
                AND funding_state='{state}' AND reserved_amount IS NOT DISTINCT FROM {amount} RETURNING true""")
            require(removed == 't', 'failed to retire personal lease fixture: ' + stage)
            self.require_drained()
            proof[stage + '_blocked'] = True

        # Exercise orphaned indexes and amounts independently, even when PostgreSQL reports [].
        check = ('EVAL_RO', REDIS_FUNDING_CHECK, '0')
        require(not self.redis_flag(*check), 'Redis still has in-flight funding before rollback')
        wallet, scope = f'{{{user}}}', f'{{apikey:{key}}}'
        for stage, name, kind in (
            ('wallet_index', 'inflight:' + wallet, 'index'), ('wallet_amount', 'inflight_amt:' + wallet, 'amount'),
            ('scope_index', 'inflight_scope:' + scope, 'index'),
            ('scope_amount', 'inflight_scope_amt:' + scope, 'amount'), ('transfer', 'transfer:' + wallet, 'lock'),
        ):
            operation = ('EVAL', REDIS_FUNDING_FIXTURE, '1', 'billing:' + name, fixture, kind)
            require(self.redis_flag(*operation, 'create'), 'occupied Redis fixture: ' + stage)
            require(self.redis_flag(*check), 'Redis did not block rollback: ' + stage)
            require(self.redis_flag(*operation, 'retire'), 'lost Redis fixture: ' + stage)
            require(not self.redis_flag(*check), 'Redis still blocks rollback: ' + stage)
            proof[stage + '_blocked'] = True
        self.require_drained()
        self.result['funding_rollback'] = dict(proof, postgres_drained=True, redis_drained=True)

    def video_snapshot(self):
        # Read only the two synthetic records. Preserve exact PostgreSQL decimal and timestamp values.
        return self.sql("""SELECT to_jsonb(t)::text, to_jsonb(v)::text FROM video_tasks t
            JOIN video_precharges v ON v.task_uuid=t.id WHERE t.task_id IN ('r3-settled','r3-refunded')
            AND v.user_id=t.user_id AND v.api_key_id=t.api_key_id ORDER BY t.task_id""")

    def exercise_video_rollback(self, user, key, account, group):
        # All writers are stopped. These synthetic rows never enter the charging or polling paths.
        self.require_drained()
        self.sql(f"""WITH tasks AS (
            INSERT INTO video_tasks(id,user_id,api_key_id,account_id,group_id,task_id,model,protocol,endpoint,created_at)
            SELECT gen_random_uuid(),{user},{key},{account},{group},n,'fixture','fixture','fixture',now()
            FROM unnest(ARRAY['r3-settled','r3-refunded']) n RETURNING id,user_id,api_key_id,task_id)
            INSERT INTO video_precharges(task_uuid,user_id,api_key_id,idempotency_hash,state,amount,event,final_at,cache_dirty)
            SELECT id,user_id,api_key_id,task_id,CASE WHEN task_id='r3-settled' THEN 'settled' ELSE 'review' END,
                   2.00000001,'{{}}',now(),false FROM tasks""")
        require(self.rollback_blockers() == ['video_precharges'], 'video review state did not block rollback')
        for update, reason in (("state='refunded',final_at=NULL", 'missing final timestamp'),
                               ('final_at=now(),cache_dirty=true', 'unacknowledged video cache'),
                               ('cache_dirty=false', None)):
            changed = self.sql(f"""UPDATE video_precharges SET {update} WHERE user_id={user} AND api_key_id={key}
                AND idempotency_hash='r3-refunded' RETURNING amount=2.00000001""")
            require(changed == 't', 'unexpected video fixture amount or identity')
            if reason:
                require(self.rollback_blockers() == ['video_precharges'], reason + ' did not block rollback')
        self.require_drained()
        snapshot = self.video_snapshot()
        require(len(snapshot.splitlines()) == 2, 'expected both terminal video records')
        self.result['video_rollback'] = dict(review_blocked=True, missing_final_blocked=True,
                                             dirty_cache_blocked=True, passed=False)
        return snapshot

    def stage_video_refund(self, key, account):
        # Keep the subscription absent until the original worker has stopped.
        # The reserved intent has never been dispatched and has no provider ID.
        task = str(uuid4())
        user, group, sub = map(int, self.sql(f"""SELECT user_id,group_id,
            nextval(pg_get_serial_sequence('user_subscriptions','id')) FROM api_keys WHERE id={key}""").split('|'))
        common = dict(RequestID='grok-video:video_proxy_' + task, UserID=user, APIKeyID=key,
                      AccountID=account, SubscriptionID=sub, BillingType=1, Model='fixture')
        event = dict(version=1, route_fingerprint=[1] * 32,
                     command=dict(common, RequestFingerprint=task, QuotedActualCost=2, SubscriptionCost=2),
                     usage=dict(common, GroupID=group, ActualCost=2, RequestedModel='fixture', VideoCount=1,
                                BillingMode='video', CreatedAt=datetime.now(timezone.utc).isoformat()))
        self.sql(f"""WITH task AS (
            INSERT INTO video_tasks(id,user_id,api_key_id,account_id,group_id,task_id,model,platform,protocol,endpoint,created_at)
            VALUES ('{task}',{user},{key},{account},{group},'video_proxy_{task}','fixture','openai',
                    'openai_video_create','/v1/videos',now()) RETURNING id,user_id,api_key_id)
            INSERT INTO video_precharges(task_uuid,user_id,api_key_id,state,amount,event,subscription_windows)
            SELECT id,user_id,api_key_id,'reserved',2,'{json.dumps(event)}',ARRAY[now(),now(),now()] FROM task""")
        # Pin just this lease across restart. Only a live worker can make the
        # reserved -> refund transition and acknowledge the initial cache flush.
        deadline = time.monotonic() + 15
        while self.sql(f"""UPDATE video_precharges SET due_at='infinity' WHERE task_uuid='{task}'
                AND state='refund' AND attempts=1 AND NOT cache_dirty AND final_at IS NULL
                AND upstream_id IS NULL AND due_at>now() RETURNING true""") != 't':
            require(time.monotonic() < deadline, 'original worker did not claim the unsent reservation')
            time.sleep(0.25)
        return task, user, group, sub

    def resume_video_refund(self, task, user, group, sub):
        # Leave a stale entry so a database ACK without Redis eviction fails.
        cache = ('exec', self.redis, 'redis-cli')
        cache_key = f'billing:sub:{user}:{group}'
        require(self.docker(*cache, 'HSET', cache_key, 'fixture', 'stale').stdout.strip() == '1',
                'subscription cache fixture already exists')
        restored = self.sql(f"""WITH due AS (
            UPDATE video_precharges SET due_at=now() WHERE task_uuid='{task}' AND state='refund'
                AND due_at='infinity' AND attempts=1 AND final_at IS NULL AND NOT cache_dirty
                AND user_id={user} AND upstream_id IS NULL RETURNING subscription_windows w)
            INSERT INTO user_subscriptions(id,user_id,group_id,starts_at,expires_at,
                daily_window_start,weekly_window_start,monthly_window_start,
                daily_usage_usd,weekly_usage_usd,monthly_usage_usd)
            SELECT {sub},{user},{group},now(),now()+interval '2 days',now(),w[2],w[3],3,5,6 FROM due
            WHERE now()>w[1] RETURNING true""")
        require(restored == 't', 'pending refund lease was lost during restart')
        deadline = time.monotonic() + 15
        while True:
            windows = self.sql(f"""SELECT trim_scale(s.daily_usage_usd),trim_scale(s.weekly_usage_usd),trim_scale(s.monthly_usage_usd)
                FROM video_precharges v JOIN video_tasks t ON t.id=v.task_uuid
                JOIN user_subscriptions s ON s.id={sub} AND s.user_id=t.user_id AND s.group_id=t.group_id
                WHERE v.task_uuid='{task}' AND v.state='refunded' AND v.final_at IS NOT NULL
                  AND NOT v.cache_dirty AND v.upstream_id IS NULL AND t.status='failed' AND t.completed_at IS NOT NULL""")
            if windows:
                break
            require(time.monotonic() < deadline, 'replacement workers did not finalize and acknowledge refund')
            time.sleep(0.25)
        require(windows == '3|3|4', 'refund affected the wrong window or ran twice')
        require(self.docker(*cache, 'EXISTS', cache_key).stdout.strip() == '0', 'stale subscription cache after ACK')
        self.verify_billing_counts('video_recovery')
        self.result['video_recovery'] = dict(passed=True, original_state='refund', final_state='refunded',
                                             usage_after=list(map(int, windows.split('|'))), cache_evicted=True)

    def exercise_app_rollback(self, token, user_id, group_id):
        self.require_drained()
        client = 'rollback-' + self.owner[:12]
        redirect = 'https://app.example.invalid/callback'
        admin = '/api/v1/admin/oauth-apps'
        oauth = '/api/v1/app-oauth'
        config = dict(client_id=client, name='Rehearsal', status='active', consent_mode='confirm',
                      launch_url='https://app.example.invalid/', redirect_uris=[redirect],
                      allowed_scopes=['profile', 'inference:invoke'], group_id=group_id,
                      default_model='gpt-6.1-sol', allowed_models=['gpt-6.1-sol'], auto_create_key=True)
        secret = self.api('POST', admin, config, token).get('client_secret')
        require(isinstance(secret, str) and secret, 'application creation returned no secret')
        basic = base64.b64encode(f'{client}:{secret}'.encode()).decode()
        verifier, state = secrets.token_urlsafe(48), secrets.token_urlsafe(24)
        self.app_secrets.update((basic, verifier, state))
        challenge = base64.urlsafe_b64encode(hashlib.sha256(verifier.encode()).digest()).rstrip(b'=').decode()
        request = dict(client_id=client, response_type='code', redirect_uri=redirect, state=state,
                       scope=' '.join(config['allowed_scopes']), code_challenge=challenge, code_challenge_method='S256')
        preview = self.api('POST', oauth + '/preview', request, token)
        require(preview.get('needs_confirmation') is True and preview.get('request_id'), 'missing consent request')
        decision = self.api('POST', oauth + '/decision', dict(request_id=preview['request_id'], approved=True), token)
        callback = urlsplit(decision.get('callback_url', ''))
        query = parse_qs(callback.query, keep_blank_values=True)
        require(callback._replace(query='').geturl() == redirect and query.get('state') == [state]
                and len(query.get('code', [])) == 1 and query['code'][0], 'invalid consent response')
        self.app_secrets.add(query['code'][0])
        form = dict(grant_type='authorization_code', code=query['code'][0], redirect_uri=redirect, code_verifier=verifier)
        access = self.api('POST', oauth + '/token', form, basic=basic).get('access_token')
        require(isinstance(access, str) and access, 'application exchange returned no access token')
        me = self.api('GET', oauth + '/me', token=access)
        binding = me.get('binding') or {}
        require(me.get('client_id') == client and me.get('sub') == f'u_{user_id}' and binding.get('group_id') == group_id
                and binding.get('status') == 'active', 'unexpected consent binding')
        grants = self.api('GET', '/api/v1/user/app-grants', token=token)
        ids = [g.get('id') for g in grants if g.get('client_id') == client and g.get('user_id') == user_id]
        require(len(ids) == 1 and type(ids[0]) is int and ids[0] > 0, 'expected one application grant')
        grant = ids[0]
        row = self.sql(f"""SELECT b.id,k.id FROM oauth_app_bindings b JOIN api_keys k ON k.id=b.api_key_id
            WHERE b.grant_id={grant} AND b.retired_at IS NULL AND k.user_id={user_id} AND k.group_id={group_id}
            AND k.key LIKE 'app:%' AND k.status='active' AND k.deleted_at IS NULL""")
        require(re.fullmatch(r'[1-9][0-9]*\|[1-9][0-9]*', row), 'missing or duplicate active application binding')
        binding_id, key_id = map(int, row.split('|'))
        require(binding.get('id') == f'b_{binding_id}', 'application binding mismatch')
        require(self.rollback_blockers() == ['app_keys'], 'active application key must block rollback')
        self.api('DELETE', f'/api/v1/user/app-grants/{grant}', token=token)
        self.api('GET', oauth + '/me', token=access, expected_status=401, expected_reason='invalid_token')
        # Revocation alone preserves the quota. Exercise the independent disabled-key guard.
        changed = self.sql(f"UPDATE api_keys SET status='disabled' WHERE id={key_id} AND key LIKE 'app:%' "
                           "AND deleted_at IS NULL RETURNING id")
        require(changed == str(key_id) and self.rollback_blockers() == ['app_keys'],
                'disabled application key must block rollback')
        self.api('DELETE', admin + '/' + client, token=token)
        self.require_drained()
        self.result['app_rollback'] = dict(active_blocked=True, disabled_blocked=True, revoked_status=401, passed=False)
        return (grant, binding_id, key_id, user_id, group_id), access

    def verify_retired_app(self, identity):
        grant, binding, key, user, group = identity
        retained = self.sql(f"""SELECT b.id={binding} AND k.id={key} AND g.user_id={user} AND k.user_id={user}
            AND b.group_id={group} AND k.group_id={group} AND k.status='disabled' AND k.key LIKE 'app:%'
            AND k.deleted_at IS NOT NULL AND b.retired_at IS NOT NULL AND g.revoked_at IS NOT NULL
            AND a.deleted_at IS NOT NULL FROM oauth_app_grants g JOIN oauth_apps a ON a.id=g.app_id
            JOIN oauth_app_bindings b ON b.grant_id=g.id JOIN api_keys k ON k.id=b.api_key_id WHERE g.id={grant}""")
        require(retained == 't', 'retired application binding changed or duplicated')

    def exercise_team_keys(self, token, group_id, personal_id, routes=None):
        # Only disposable data in the isolated database. Leave the wallet and
        # ledger intact for verification across both subsequent restarts.
        self.require_drained()
        self.sql("UPDATE settings SET value='true' WHERE key='teams_enabled'")
        team_id = self.api('POST', '/api/v1/teams', {'name': 'upgrade-team'}, token)['id']
        require(type(team_id) is int and team_id > 0, 'invalid team fixture ID')
        base = f'/api/v1/teams/{team_id}'
        verify = {'verification': {'password': self.password}}
        balance_units = int(self.sql(f"""SELECT (u.balance * 100000000)::bigint FROM users u
            JOIN teams t ON t.owner_user_id=u.id WHERE t.id={team_id} AND t.balance=0"""))
        deposit = dict(verify, amount=2.00000001, ref_id='team-rehearsal')
        self.api('POST', base + '/wallet/deposit', deposit, token)
        keys = base + '/api-keys'
        if routes:
            group_id = routes[0][1]
        key = self.api('POST', keys, dict(verify, name='disposable', group_id=group_id), token, expected_status=201)
        require(key.get('team_id') == team_id and key.get('key') and type(key.get('id')) is int,
                'team key issuance failed')
        path = keys + '/' + str(key['id'])
        rotated = self.api('PUT', path, dict(verify, regenerate_key=True), token)
        require(rotated.get('key') and rotated['key'] != key['key'], 'team credential did not rotate')
        rows = self.api('GET', keys, token=token)['items']
        require(len(rows) == 1 and rows[0]['id'] == key['id'] and not rows[0].get('key'),
                'unexpected team key listing')
        personal = self.api('GET', '/api/v1/keys', token=token)['items']
        ids = {row['id'] for row in personal}
        require(personal_id in ids and key['id'] not in ids, 'personal key scope changed')
        if routes:
            self.exercise_team_overlap(team_id, rotated['key'], routes)
        disabled = self.api('PUT', path, {'status': 'disabled'}, token)
        require(disabled['status'] == 'disabled', 'team key did not enter disabled state')
        self.sql("UPDATE settings SET value='false' WHERE key='teams_enabled'")
        require(self.rollback_blockers() == ['team_keys'], 'disabled team key must block rollback')
        self.sql("UPDATE settings SET value='true' WHERE key='teams_enabled'")
        require(self.api('DELETE', path, token=token)['deleted'] is True, 'fixture key deletion failed')
        self.sql("UPDATE settings SET value='false' WHERE key='teams_enabled'")
        self.result['team_rollback'] = {'disabled_key_blocked': True, 'passed': False}
        return team_id, deposit, balance_units

    def verify_team_wallet(self, team_id, balance_units):
        # Compare NUMERIC in PostgreSQL so the last decimal place is checked.
        spending = self.result.get('team_overlap', {})
        team = spending.get('team_units', 0)
        personal = spending.get('personal_units', 0)
        valid = self.sql(f"""SELECT l.amount=2.00000001 AND l.team_balance_after=l.amount
            AND l.action='deposit' AND l.actor_user_id=u.id
            AND (u.balance + t.balance) * 100000000 + {team} + {personal} = {balance_units}
            AND (l.user_balance_after-u.balance)*100000000 = {personal}
            AND (l.team_balance_after-t.balance)*100000000 = {team}
            AND (SELECT quota_used*100000000 FROM team_members
                 WHERE team_id=t.id AND user_id=u.id AND deleted_at IS NULL)={team}
            AND (SELECT coalesce(sum(actual_cost),0)*100000000={team}
                 AND coalesce(sum(requests),0)={HTTP_SETTLED // 2 if spending else 0} FROM team_usage_daily
                 WHERE team_id=t.id AND user_id=u.id)
            AND (SELECT count(*) FROM team_wallet_ledger WHERE team_id=t.id)=1
            AND (SELECT count(*) FROM api_keys WHERE team_id=t.id AND deleted_at IS NOT NULL)=1
            FROM teams t JOIN users u ON u.id=t.owner_user_id
            JOIN team_wallet_ledger l ON l.team_id=t.id WHERE t.id={team_id} AND l.ref_id='team-rehearsal'""")
        require(valid == 't', 'team wallet, ledger or deleted key changed')

    def snapshot(self, account):
        return self.sql(f"""SELECT jsonb_build_object(
          'account',(SELECT jsonb_build_object('credentials',credentials,'extra',extra,
              'concurrency',concurrency,'rate_multiplier',rate_multiplier,'status',status,
              'schedulable',schedulable) FROM accounts WHERE id={account}),
          'monitor',(SELECT jsonb_build_object('config',config,'paused',paused,'revision',revision,
              'pause_generation',pause_generation) FROM account_performance_monitors WHERE account_id={account}))""")

    def exercise_config_overlap(self, config_path, account, original, legacy_fields, token=None):
        overlap = {'scope': 'priority_configuration_and_account_fields', 'status': 'running',
                   'candidate_node': self.app, 'database_container': self.db, 'redis_container': self.redis}
        self.result['config_overlap'] = overlap
        current = self.api('GET', config_path, token=token)
        require('cache_weight' in current, 'candidate does not support the cache-weight compatibility check')
        overlap.update(checked_fields=sorted(current),
                       candidate_only_fields=sorted(set(current) - set(legacy_fields)))
        current.update(cache_weight=17, target_tps=47, preserve_session_affinity=True, enabled=False)
        self.api('PUT', config_path, current, token)
        peer = None

        def verify(expected, stage, load_choices=None):
            stored = json.loads(self.sql("SELECT value FROM settings WHERE key='priority_scheduling_v1'"))
            changed = [key for key, value in expected.items() if stored.get(key) != value and
                       not (key == 'max_load_percent' and load_choices and stored.get(key) in load_choices)]
            if changed:
                overlap.update(status='incompatible', failed_stage=stage, changed_fields=sorted(changed))
                raise RuntimeError('mixed configuration incompatible at ' + stage + ': ' + ','.join(sorted(changed)))
            require(self.snapshot(account) == original, 'overlap changed retained account fields at ' + stage)

        try:
            peer_token = self.start_app(self.baseline, 'baseline_overlap', name='peer')
            peer = self.result['stages'][-1]['container_id']
            require(peer != self.app, 'overlap needs independent application instances')
            overlap['baseline_node'] = peer
            for identity in (peer, self.app):
                require(self.docker('inspect', '--format', '{{.State.Running}}', identity).stdout.strip() == 'true',
                        'both overlap instances must be running')
            legacy = {key: value for key, value in current.items() if key in legacy_fields}
            legacy.pop('cache_weight', None)
            legacy.pop('target_tps', None)
            legacy['max_load_percent'] = 75
            expected = dict(current, max_load_percent=75)
            self.api('PUT', config_path, legacy, peer_token, app=peer)
            verify(expected, 'baseline_save')
            self.api('PUT', config_path, legacy, token)
            verify(expected, 'candidate_legacy_save')
            latest = dict(expected, cache_weight=29, target_tps=53, max_load_percent=77)
            legacy['max_load_percent'] = 73
            with ThreadPoolExecutor(max_workers=2) as pool:
                old_write = pool.submit(self.api, 'PUT', config_path, legacy, peer_token, app=peer)
                new_write = pool.submit(self.api, 'PUT', config_path, latest, token)
                old_write.result()
                new_write.result()
            verify(latest, 'concurrent_saves', (73, 77))
            self.api('PUT', f'/api/v1/admin/accounts/{account}', {'name': 'upgrade-overlap-account'}, peer_token, app=peer)
            require(self.snapshot(account) == original, 'baseline account edit changed retained fields')
            self.api('GET', '/health', app=peer)
            self.api('GET', '/health')
            overlap.update(status='compatible', concurrent_writes=2, checked_fields=sorted(current),
                           candidate_only_fields=sorted(set(current) - set(legacy_fields)), account_fields_preserved=True)
        except (RuntimeError, OSError, subprocess.SubprocessError, ValueError):
            if overlap['status'] != 'incompatible':
                overlap['status'] = 'failed'
            raise
        finally:
            if peer is not None:
                self.stop_app(peer)

    def fixture_api(self, path, body=None):
        client = HTTP_CLIENT.replace('127.0.0.1:8080', '127.0.0.1:8787')
        reply = self.docker('exec', '-i', self.upstream, 'python', '-c', client,
                            input=json.dumps({'method': 'GET' if body is None else 'POST',
                                              'path': path, 'headers': {'Content-Type': 'application/json'}, 'body': body}))
        response = json.loads(reply.stdout)
        require(response['status'] == 200, 'isolated upstream control failed at ' + path)
        return response['data']

    def stream_request(self, node, key, case, *, cancel=False, websocket=False, turns=1):
        payload = {'key': key, 'case': case, 'cancel': cancel}
        if websocket:
            payload.update(websocket=True, turns=turns)
        reply = self.docker('exec', '-i', node, 'python', '-c', STREAM_CLIENT,
                            input=json.dumps(payload))
        return json.loads(reply.stdout)

    def wait_request_state(self, *, active, slots, calls=None):
        fingerprint = hashlib.sha256(MIXED_KEY.encode()).hexdigest()
        started = time.monotonic()
        deadline = started + 15
        samples = []
        while True:
            state = self.fixture_api('/stats')
            held = int(self.docker('exec', self.redis, 'redis-cli', '--raw', 'ZCARD',
                                  'concurrency:upstream_key:slots:' + fingerprint).stdout.strip())
            now = time.monotonic()
            samples.append({'elapsed_ms': int((now - started) * 1000),
                            'active': state['active'], 'slots': held, 'calls': state['calls'],
                            'hold_next': state.get('hold_next'), 'ws_cancelled': state.get('ws_cancelled')})
            samples = samples[-16:]
            if state['active'] == active and held == slots and (calls is None or state['calls'] == calls):
                return state
            if now >= deadline:
                self.result['request_state_failure'] = {'samples': samples, 'expected_active': active,
                                                       'expected_slots': slots, 'expected_calls': calls}
            require(now < deadline, 'mixed request/slot state did not converge: '
                    + json.dumps({'active': state['active'], 'slots': held, 'calls': state['calls'],
                                  'expected_active': active, 'expected_slots': slots, 'expected_calls': calls}))
            time.sleep(.1)

    def verify_stream_settlement(self, response, account, group, multiplier, team_id=None):
        require(response['status'] == 200 and response['completed'] == 1 and response['deltas'] > 0
                and response['errors'] == 0 and not response['cancelled'], 'mixed stream did not complete exactly once')
        return self.verify_request_settlement(response['client_request_id'], account, group, multiplier, team_id=team_id)

    def verify_request_settlement(self, request_id, account, group, multiplier, *, websocket=False,
                                  input_tokens=16, output_tokens=4, usage_reported=True, team_id=None):
        require(re.fullmatch(r'[A-Za-z0-9_-]{1,255}', request_id), 'invalid mixed-stream request identity')
        billing_id = request_id if websocket else 'client:' + request_id
        owner = 'q.debited_user_id=u.user_id'
        if team_id is not None:
            require(type(team_id) is int and team_id > 0, 'invalid settlement team ID')
            owner = f'q.debited_team_id={team_id} AND q.debited_user_id IS NULL AND k.team_id={team_id}'
        query = f"""SELECT jsonb_build_object('usage',count(*),'account',min(u.account_id),'group',min(u.group_id),
            'rate',min(u.rate_multiplier),'input_tokens',min(u.input_tokens),'output_tokens',min(u.output_tokens),
            'claims',(SELECT count(*) FROM usage_billing_dedup WHERE request_id='{billing_id}'),
            'quotes',(SELECT count(*) FROM usage_billing_quotes WHERE request_id='{billing_id}'),
            'canonical_matches',bool_and(q.canonical_actual_cost=u.actual_cost),
            'debit_units',trunc(min(q.wallet_debit)*100000000),
            'debit_matches',bool_and(q.wallet_debit=u.actual_cost AND {owner}))
            FROM usage_logs u LEFT JOIN api_keys k ON k.id=u.api_key_id
            LEFT JOIN usage_billing_quotes q
            ON q.request_id=u.request_id AND q.api_key_id=u.api_key_id WHERE u.request_id='{billing_id}'"""
        deadline = time.monotonic() + 15
        while True:
            observed = json.loads(self.sql(query))
            if not usage_reported:
                require(observed['usage'] == observed['claims'] == observed['quotes'] == 0,
                        'unreported upstream usage created a usage/claim/quote')
                return observed
            if observed['usage']:
                break
            require(time.monotonic() < deadline, 'mixed stream usage was not persisted')
            time.sleep(.1)
        require(observed['usage'] == observed['claims'] == observed['quotes'] == 1,
                'mixed stream usage/claim/quote was not unique')
        require(observed['account'] == account and observed['group'] == group
                and observed['rate'] == multiplier, 'mixed stream changed account/group or selling rate')
        require(observed['canonical_matches'] and observed['debit_matches'], 'mixed stream debit attribution mismatch')
        require(observed['input_tokens'] == input_tokens and observed['output_tokens'] == output_tokens,
                'mixed stream billed usage differs from the actual current upstream turn')
        return observed

    def verify_billing_counts(self, stage, settled=None):
        history = self.result.get('historical_bill', {}).get('row_count')
        require(type(history) is int, 'historical bill fixture was not recorded')
        if settled is None:
            settled = OVERLAP_SETTLED if getattr(self.args, 'overlap_requests', False) else 0
            if self.result.get('team_overlap', {}).get('status') == 'passed':
                settled += HTTP_SETTLED  # repeat the HTTP cases on two candidates
        expected = {'usage': history + settled, 'claims': settled, 'quotes': settled}
        actual = json.loads(self.sql("""SELECT jsonb_build_object(
            'usage',(SELECT count(*) FROM usage_logs),
            'claims',(SELECT count(*) FROM usage_billing_dedup),
            'quotes',(SELECT count(*) FROM usage_billing_quotes))"""))
        self.result.setdefault('billing_counts', {})[stage] = actual
        require(actual == expected, f'{stage} billing count mismatch, expected {expected}, got {actual}')

    def exercise_websocket_overlap(self, peer, keys, accounts, groups, rates):
        proof = {'scope': 'native_responses_websocket_capacity_continuation_and_settlement',
                 'status': 'running', 'cases': [], 'shared_key_limit': 1}
        self.result['websocket_overlap'] = proof
        try:
            for index, (first, second) in enumerate(((peer, self.app), (self.app, peer))):
                for holder_ws, contender_ws in ((True, True), (True, False), (False, True)):
                    before = self.wait_request_state(active=0, slots=0)['calls']
                    case = f'mixed-ws-{index}-{int(holder_ws)}-{int(contender_ws)}'
                    self.fixture_api('/arm', {})
                    with ThreadPoolExecutor(max_workers=1) as pool:
                        pending = pool.submit(self.stream_request, first, keys[index], case, websocket=holder_ws)
                        try:
                            proof['active_case'] = {'direction': index, 'holder_ws': holder_ws,
                                                    'contender_ws': contender_ws, 'node': first}
                            self.wait_request_state(active=1, slots=1, calls=before + 1)
                            rejected = self.stream_request(second, keys[1-index], case+'-full', websocket=contender_ws)
                            if contender_ws:
                                require(rejected['status'] == 101 and rejected['close_code'] == 1013
                                        and not rejected['response_ids'] and rejected['deltas'] == 0,
                                        'mixed WS saturation did not close without output')
                            else:
                                require(rejected['status'] == 503 and rejected['error_code'] == 'upstream_key_admission_unavailable',
                                        'mixed HTTP saturation lost admission reason')
                            self.wait_request_state(active=1, slots=1, calls=before + 1)
                        except (RuntimeError, OSError, subprocess.SubprocessError, ValueError):
                            if pending.done():
                                try:
                                    proof['holder_failure'] = pending.result()
                                except (RuntimeError, OSError, subprocess.SubprocessError, ValueError) as error:
                                    proof['holder_failure_type'] = type(error).__name__
                            raise
                        finally:
                            self.fixture_api('/release', {})
                        completed = pending.result(timeout=20)
                    if holder_ws:
                        require(completed['status'] == 101 and completed['completed'] == 1 and completed['deltas'] > 0
                                and not completed['errors'] and not completed['close_code'], 'native WS holder failed')
                        self.verify_request_settlement(completed['response_ids'][0], accounts[index], groups[index], rates[index], websocket=True)
                    else:
                        self.verify_stream_settlement(completed, accounts[index], groups[index], rates[index])
                    self.wait_request_state(active=0, slots=0, calls=before + 1)
                    recovered = self.stream_request(second, keys[1-index], case+'-recovery', websocket=True, turns=2)
                    require(recovered['status'] == 101 and recovered['completed'] == 2 and recovered['deltas'] >= 2
                            and not recovered['errors'] and not recovered['close_code']
                            and len(set(recovered['response_ids'])) == 2, 'native WS continuation did not complete two unique turns')
                    for response_id in recovered['response_ids']:
                        self.verify_request_settlement(response_id, accounts[1-index], groups[1-index], rates[1-index], websocket=True)
                    state = self.wait_request_state(active=0, slots=0, calls=before + 3)
                    require(state['peak'] == 1, 'mixed WS/HTTP doubled physical generation')
                    proof['cases'].append({'direction': 'baseline_to_candidate' if index == 0 else 'candidate_to_baseline',
                        'holder': 'ws' if holder_ws else 'http', 'contender': 'ws' if contender_ws else 'http',
                        'rejected_sends': 0, 'held_unique_settlement': True, 'recovery_unique_turns': 2})
            proof.pop('active_case', None)
            proof.update(status='compatible', successful_turns=18, rejected_requests=6,
                         continuation_roundtrips=state['ws_continuations'], peak_physical_concurrency=state['peak'])
            require(state['ws_calls'] == 16 and state['ws_continuations'] == 6, 'native WS evidence missing or contaminated by HTTP fallback')
            self.verify_billing_counts('ws_admission', THROUGH_WS_SETTLED)
            proof['rejection_billing_rows'] = 0
            proof['cancellations'] = []
            for index, (first, second) in enumerate(((peer, self.app), (self.app, peer))):
                for close_mode, usage_reported in (('normal', True), ('abort', True),
                                                   ('normal', False), ('abort', False)):
                    before = self.wait_request_state(active=0, slots=0)['calls']
                    case = f'mixed-ws-cancel-{index}-{close_mode}-{int(usage_reported)}'
                    attempt = {'direction': 'baseline_to_candidate' if index == 0 else 'candidate_to_baseline',
                               'close_mode': close_mode, 'usage_reported': usage_reported, 'status': 'running'}
                    proof['cancellations'].append(attempt)
                    self.fixture_api('/arm', {'partial_usage': usage_reported})
                    try:
                        cancelled = self.stream_request(first, keys[index], case, websocket=True,
                                                        cancel=True if close_mode == 'normal' else 'abort')
                        require(cancelled['status'] == 101 and cancelled['cancelled'] and cancelled['completed'] == 0
                                and cancelled['deltas'] > 0 and not cancelled['response_ids'],
                                'native WS cancellation accepted a terminal or never received output')
                        ended = self.wait_request_state(active=0, slots=0, calls=before + 1)
                        require(ended['ws_cancelled'] == len(proof['cancellations']),
                                'native WS cancellation did not end the physical upstream generation')
                        attempt.update(downstream_completed=False, physical_upstream_ended=True,
                                       slots_released=True, replayed=False)
                    finally:
                        self.fixture_api('/release', {})
                    recovered = self.stream_request(second, keys[1-index], case+'-recovery', websocket=True)
                    require(recovered['status'] == 101 and recovered['completed'] == 1 and recovered['deltas'] > 0
                            and not recovered['errors'] and not recovered['close_code'],
                            'peer did not recover after the native WS cancellation')
                    self.verify_request_settlement(recovered['response_ids'][0], accounts[1-index],
                                                   groups[1-index], rates[1-index], websocket=True)
                    state = self.wait_request_state(active=0, slots=0, calls=before + 2)
                    require(state['peak'] == 1, 'native WS cancellation/recovery exceeded physical capacity')
                    # Check missing-usage cancellation only after the peer has
                    # settled, not while the first node may still be draining.
                    settlement = self.verify_request_settlement(cancelled['active_response_id'], accounts[index],
                            groups[index], rates[index], websocket=True, input_tokens=3, output_tokens=2,
                            usage_reported=usage_reported)
                    attempt.update(status='compatible', recovery_unique_settlement=True)
                    attempt['partial_settlement' if usage_reported else 'unreported_usage_settlement'] = settlement
            self.verify_billing_counts('ws_cancellation', OVERLAP_SETTLED)
            require(state['ws_calls'] == 32 and state['ws_cancelled'] == 8,
                    'native WS cancellation fell back to HTTP or failed to terminate')
            proof.update(cancelled_turns=8, cancellation_recovery_turns=8, partial_usage_cancelled_turns=4,
                         unreported_usage_cancelled_turns=4, partial_usage_unique=True, unreported_usage_not_invented=True)
        except (RuntimeError, OSError, subprocess.SubprocessError, ValueError):
            proof['status'] = 'failed'
            for attempt in proof.get('cancellations', []):
                if attempt['status'] == 'running':
                    attempt['status'] = 'failed'
            raise

    def exercise_http_capacity(self, peer, keys, routes, overlap, team_id=None):
        rejected_ids = []
        pairs = ((peer, self.app), (self.app, peer))
        directions = ('baseline_to_candidate', 'candidate_to_baseline')
        prefix = 'mixed-'
        if team_id is not None:
            # Each candidate must serve both wallets. Never send team traffic to the baseline.
            pairs = ((self.app, peer), (self.app, peer))
            directions = ('team_to_personal', 'personal_to_team')
            prefix = 'funding-'
        owners = (team_id, None)
        overlap['cancellations'] = []
        for cancel in (False, True):
            for index, (first, second) in enumerate(pairs):
                case = prefix + ('cancel-' if cancel else 'held-') + str(index)
                before = self.wait_request_state(active=0, slots=0)['calls']
                self.fixture_api('/arm', {})
                with ThreadPoolExecutor(max_workers=1) as pool:
                    pending = pool.submit(self.stream_request, first, keys[index], case, cancel=cancel)
                    try:
                        if cancel:
                            # The client has disconnected but HTTP must still drain the real usage.
                            response = pending.result(timeout=20)
                            require(response['status'] == 200 and response['cancelled'] and response['completed'] == 0
                                    and response['deltas'] > 0, 'mixed cancellation did not close an active stream')
                        try:
                            self.wait_request_state(active=1, slots=1, calls=before + 1)
                        except RuntimeError:
                            if pending.done():
                                overlap['held_request_failure'] = pending.result()
                            raise
                        rejected = self.stream_request(second, keys[1-index], case + '-full')
                        require(rejected['status'] == 503 and rejected['error_code'] == 'upstream_key_admission_unavailable',
                                'mixed shared-key saturation did not return its local admission reason')
                        rejected_ids.append(rejected['client_request_id'])
                        self.wait_request_state(active=1, slots=1, calls=before + 1)
                        if team_id is not None:
                            leases = self.sql('SELECT team_id FROM team_request_leases')
                            require(leases == (str(team_id) if index == 0 else ''),
                                    'unexpected team lease after local rejection')
                    finally:
                        self.fixture_api('/release', {})
                    response = pending.result(timeout=20)
                self.wait_request_state(active=0, slots=0, calls=before + 1)
                if cancel:
                    held = self.verify_request_settlement(response['client_request_id'], *routes[index], team_id=owners[index])
                else:
                    held = self.verify_stream_settlement(response, *routes[index], team_id=owners[index])
                recovered = self.stream_request(second, keys[1-index], case + '-recovery')
                recovery = self.verify_stream_settlement(recovered, *routes[1-index], team_id=owners[1-index])
                state = self.wait_request_state(active=0, slots=0, calls=before + 2)
                require(state['peak'] == 1, 'mixed requests exceeded shared capacity')
                result = {'direction': directions[index], 'rejected_status': rejected['status'],
                          'rejected_physical_sends': 0, 'recovery_settlement': recovery}
                if cancel:
                    result.update(downstream_completed=False, held_until_upstream_terminal=True,
                                  replayed=False, drained_settlement=held)
                    overlap['cancellations'].append(result)
                else:
                    overlap['cases'].append(dict(result, held_settlement=held))
        self.verify_rejections(rejected_ids)
        overlap.update(peak_physical_concurrency=state['peak'], cancellation_released_after_terminal=True,
                       rejection_billing_rows=0, successful_streams=6, drained_cancelled_calls=2,
                       rejected_requests=len(rejected_ids))

    def verify_rejections(self, rejected_ids):
        for request_id in rejected_ids:
            require(re.fullmatch(r'[A-Za-z0-9_-]{1,255}', request_id), 'invalid rejected-request identity')
            billing = json.loads(self.sql(f"""SELECT jsonb_build_object(
                'usage',(SELECT count(*) FROM usage_logs WHERE request_id='client:{request_id}'),
                'claims',(SELECT count(*) FROM usage_billing_dedup WHERE request_id='client:{request_id}'),
                'quotes',(SELECT count(*) FROM usage_billing_quotes WHERE request_id='client:{request_id}'))"""))
            require(all(count == 0 for count in billing.values()), 'local admission rejection created usage or a charge')

    def exercise_team_overlap(self, team_id, key, routes):
        overlap = {'status': 'running', 'scope': 'candidate_pair_responses_http', 'cases': []}
        self.result['team_overlap'] = overlap
        peer = None
        try:
            self.start_app(self.candidate, 'candidate_team_requests', name='peer')
            peer = self.result['stages'][-1]['container_id']
            require(peer != self.app, 'team overlap needs independent candidates')
            self.exercise_http_capacity(peer, (key, self.request_keys[1]), routes, overlap, team_id)
            require(self.sql('SELECT count(*) FROM team_request_leases') == '0', 'team leases not drained')
            team = personal = 0
            for cases, field in ((overlap['cases'], 'held_settlement'), (overlap['cancellations'], 'drained_settlement')):
                first, second = cases
                team += first[field]['debit_units'] + second['recovery_settlement']['debit_units']
                personal += first['recovery_settlement']['debit_units'] + second[field]['debit_units']
            require(type(team) is int and type(personal) is int and team > 0 and personal > 0,
                    'invalid team or personal debit')
            self.verify_billing_counts('team_http', OVERLAP_SETTLED + HTTP_SETTLED)
            overlap.update(status='passed', team_units=team, personal_units=personal)
        finally:
            if peer is not None:
                self.stop_app(peer)
            if overlap['status'] == 'running':
                overlap['status'] = 'failed'

    def exercise_request_overlap(self, token):
        overlap = {'scope': 'responses_http_shared_key_capacity_cancellation_and_settlement', 'status': 'running',
                   'candidate_node': self.app, 'database_container': self.db, 'redis_container': self.redis,
                   'upstream_container': self.upstream, 'shared_key_limit': 1, 'cases': []}
        self.result['request_overlap'] = overlap
        peer = None
        try:
            self.start_app(self.baseline, 'baseline_requests', name='peer')
            peer = self.result['stages'][-1]['container_id']
            overlap['baseline_node'] = peer
            require(peer != self.app, 'request overlap needs independent application instances')
            for node in (peer, self.app):
                require(self.docker('inspect', '--format', '{{.State.Running}}', node).stdout.strip() == 'true',
                        'both mixed-request instances must be running')
            self.sql("UPDATE users SET balance=100, concurrency=16 WHERE email='rehearsal@example.invalid'")
            accounts, groups, keys, rates = [], [], [], [.12, .15]
            self.request_keys = keys
            for index, rate in enumerate(rates):
                group = self.api('POST', '/api/v1/admin/groups', {'name': 'mixed-requests-' + str(index),
                                 'platform': 'openai', 'rate_multiplier': rate, 'subscription_type': 'standard'}, token)['id']
                account = self.api('POST', '/api/v1/admin/accounts', {
                    'name': 'mixed-key-' + str(index), 'platform': 'openai', 'type': 'apikey',
                    'credentials': {'api_key': MIXED_KEY, 'base_url': 'http://upstream:8787/v1'},
                    'extra': {'openai_responses_mode': 'force_responses',
                              'openai_apikey_responses_websockets_v2_enabled': True,
                              'openai_apikey_responses_websockets_v2_mode': 'passthrough'},
                    'concurrency': 2, 'rate_multiplier': 1, 'group_ids': [group]}, token)['id']
                key = self.api('POST', '/api/v1/keys', {'name': 'mixed-' + str(index), 'group_id': group}, token)['key']
                accounts.append(account)
                groups.append(group)
                keys.append(key)
            target = int(self.sql('SELECT COALESCE(MAX(id),0) FROM scheduler_outbox'))
            deadline = time.monotonic() + 30
            while int(self.docker('exec', self.redis, 'redis-cli', '--raw', 'GET',
                                  'sched:outbox:watermark').stdout.strip() or '0') < target:
                require(time.monotonic() < deadline, 'mixed request account snapshot was not consumed')
                time.sleep(.2)
            self.verify_billing_counts('before_http', 0)
            routes = list(zip(accounts, groups, rates))
            self.exercise_http_capacity(peer, keys, routes, overlap)
            self.verify_billing_counts('http', HTTP_SETTLED)
            overlap['status'] = 'compatible'
            self.exercise_websocket_overlap(peer, keys, accounts, groups, rates)
            return routes
        except (RuntimeError, OSError, subprocess.SubprocessError, ValueError):
            overlap['status'] = 'failed'
            raise
        finally:
            if peer is not None:
                self.stop_app(peer)

    def exercise(self):
        self.create('network', '--internal', self.prefix)
        self.db = self.create('container', '--name', self.prefix + '-db', '--network', self.prefix,
                               '--network-alias', 'db', '--tmpfs', '/var/lib/postgresql:rw,size=1073741824',
                               '--env', 'PGDATA=/var/lib/postgresql/rehearsal',
                               '--env', 'POSTGRES_PASSWORD=' + self.password,
                               '--env', 'POSTGRES_DB=sub2api_test', self.args.postgres_image)
        self.redis = self.create('container', '--name', self.prefix + '-redis', '--network', self.prefix,
                    '--network-alias', 'redis', '--tmpfs', '/data', self.args.redis_image,
                    'redis-server', '--save', '', '--appendonly', 'no')
        deadline = time.monotonic() + 60
        while self.docker('exec', self.db, 'pg_isready', '-U', 'postgres', check=False).returncode:
            require(time.monotonic() < deadline, 'isolated PostgreSQL startup timed out')
            time.sleep(0.5)
        if getattr(self.args, 'overlap_requests', False):
            self.upstream = self.create('container', '--name', self.prefix + '-upstream', '--network', self.prefix,
                                        '--network-alias', 'upstream', self.args.runtime_image,
                                        'python', '-u', '-c', REQUEST_UPSTREAM)
        token = self.start_app(self.baseline, 'baseline')
        config_path = '/api/v1/admin/priority-scheduling/config'
        legacy = self.api('GET', config_path, token=token)
        baseline_fields = set(legacy)
        legacy.update(enabled=False, preserve_session_affinity=True)
        self.api('PUT', config_path, legacy, token)
        group = self.api('POST', '/api/v1/admin/groups', {
            'name': 'r3-history-' + self.owner[:12], 'platform': 'openai',
            'rate_multiplier': 1, 'is_exclusive': False, 'subscription_type': 'standard'}, token)
        group_id = group.get('id')
        require(type(group_id) is int and group_id > 0, 'historical bill fixture group creation failed')
        account = self.api('POST', '/api/v1/admin/accounts', {
            'name': 'upgrade-fixture', 'platform': 'openai', 'type': 'apikey',
            'credentials': {'api_key': 'synthetic-rehearsal-key', 'base_url': 'https://fixture.invalid'},
            'extra': {'rehearsal_marker': self.owner, 'upstream_key_concurrency_limit': 5}, 'concurrency': 2,
            'rate_multiplier': 0.12, 'group_rate_multiplier': 1, 'group_ids': [group_id]}, token)['id']
        require(isinstance(account, int) and account > 0, 'invalid fixture account ID')
        self.sql(f"INSERT INTO account_performance_monitors(account_id,config,paused,revision,pause_generation) VALUES({account},'{{\"enabled\":false}}',true,1,1)")
        self.sql("UPDATE users SET balance=100 WHERE email='rehearsal@example.invalid'")
        key = self.api('POST', '/api/v1/keys', {
            'name': 'r3-history-' + self.owner[:12], 'group_id': group_id, 'concurrency_limit': 3}, token)
        key_id, credential = key.get('id'), key.get('key')
        require(isinstance(key_id, int) and key_id > 0 and isinstance(credential, str) and bool(credential),
                'historical bill fixture API key creation failed')
        user_id = int(self.sql(f'SELECT user_id FROM api_keys WHERE id={key_id}'))
        historical_request_id = 'r3-history-' + self.owner[:12]
        cutoff = self.snapshot_until
        bill_time = f"'{(cutoff - timedelta(hours=12)).isoformat()}'" if cutoff else "NOW()-INTERVAL '1 day'"
        usage_id = int(self.sql(f"""INSERT INTO usage_logs
          (user_id,api_key_id,account_id,group_id,request_id,model,input_tokens,output_tokens,total_cost,actual_cost,created_at)
          VALUES({user_id},{key_id},{account},{group_id},'{historical_request_id}',
                 'r3-history-model',123,45,2.5,1.25,{bill_time}) RETURNING id"""))
        historical_bill = {
            'request_id': historical_request_id,
            'snapshot': {
                'id': usage_id, 'request_id': historical_request_id,
                'model': 'r3-history-model', 'input_tokens': 123, 'output_tokens': 45,
                'total_cost': 2.5, 'actual_cost': 1.25,
            },
            'visible_stages': [], 'row_count': int(self.sql('SELECT count(*) FROM usage_logs')), 'passed': False,
        }
        require(historical_bill['row_count'] == 1, 'historical bill fixture did not create exactly one usage row')
        self.result['historical_bill'] = historical_bill

        def verify_historical_bill(stage, access_token):
            observed = self.read_historical_bill(access_token, historical_request_id)
            require(observed == historical_bill['snapshot'], 'historical bill changed or disappeared at ' + stage)
            historical_bill['visible_stages'].append(stage)

        verify_historical_bill('baseline', token)
        check_announcements = getattr(self.args, 'announcement_rollback', False)
        if check_announcements:
            notices = '/api/v1/admin/announcements'
            notice = dict(title='Legacy notice', content='Maintenance', status='active', notify_mode='silent')
            notice_id = self.api('POST', notices, notice, token)['id']
            notice_path = f'{notices}/{notice_id}'
        before, original = self.migrations(), self.snapshot(account)
        if getattr(self.args, 'mixed_v2255_history', False):
            before = self.seed_mixed_history(before)
        self.result['before_migrations'] = len(before)
        self.stop_app()
        token = self.start_app(self.candidate, 'candidate')
        verify_historical_bill('candidate_upgrade', token)
        after = self.migrations()
        if check_announcements:
            migration = '433_announcement_show_in_header.sql'
            require(migration in after and migration not in before, 'expected migration 433 during upgrade')
            original_notice = self.api('GET', notice_path, token=token)
            require(original_notice.get('show_in_header') is False, 'legacy notice unexpectedly opted in')
            version = original_notice['updated_at']
            self.api('PUT', notice_path, {'show_in_header': True, 'expected_updated_at': version}, token)
            self.api('PUT', notice_path, {'show_in_header': False, 'expected_updated_at': version}, token,
                     expected_status=409)
            condition = {'type': 'user', 'operator': 'in', 'user_ids': [user_id + 1]}
            excluded = dict(notice, title='Other audience', show_in_header=True,
                            targeting={'any_of': [{'all_of': [condition]}]})
            hidden = self.api('POST', notices, excluded, token)
            require(hidden.get('show_in_header') is True, 'targeted notice not opted in')
            self.verify_announcement(token, notice_id, hidden['id'], notice['title'], enabled=True, read=False)
            self.api('POST', f'/api/v1/announcements/{notice_id}/read', {}, token)
        require(all(after.get(name) == digest for name, digest in before.items()), 'existing migration checksum changed')
        require(self.snapshot(account) == original, 'upgrade changed fixture credentials, pricing or monitor')
        current = self.api('GET', config_path, token=token)
        require(current['preserve_session_affinity'] and current['enabled'] is False, 'legacy policy was not preserved')
        current['target_tps'] = 47
        self.api('PUT', config_path, current, token)
        legacy.pop('target_tps', None)
        self.api('PUT', config_path, legacy, token)
        current = self.api('GET', config_path, token=token)
        if getattr(self.args, 'overlap_config', False):
            self.exercise_config_overlap(config_path, account, original, baseline_fields, token)
            self.api('PUT', config_path, current, token)
        routes = self.exercise_request_overlap(token) if getattr(self.args, 'overlap_requests', False) else None
        require(current['target_tps'] == 47, 'legacy-shaped save erased the new TPS target')
        require(current['preserve_session_affinity'] and not current['enabled'], 'legacy-shaped save changed policy')
        self.result.update(after_migrations=len(after), old_checksums_preserved=True,
                           fixture_preserved=True, legacy_client_save_preserved_tps=True)
        legacy_funding = '416_company_teams.sql' in after and '416_company_teams.sql' not in before
        if legacy_funding:
            team_id, deposit, balance_units = self.exercise_team_keys(token, group_id, key_id, routes)
            self.verify_team_wallet(team_id, balance_units)
        app_rollback = getattr(self.args, 'app_rollback', False)
        if app_rollback:
            require('421_oauth_apps.sql' in after, 'application rollback requires migration 421')
            identity, access = self.exercise_app_rollback(token, user_id, routes[0][1])
            self.verify_retired_app(identity)
        self.verify_billing_counts('candidate_upgrade')
        self.verify_workbench('candidate_upgrade', token)
        self.stop_app()
        video = '423_video_precharges.sql' in after and '423_video_precharges.sql' not in before
        if video:
            terminal_records = self.exercise_video_rollback(user_id, key_id, account, group_id)
        funding = '429_ransub_personal_transfer_bounds.sql' in after
        if self.bundle_sql and requires_funding_proof(self.bundle_sql):
            require(funding, 'candidate did not apply personal transfer bounds before rollback')
        if funding:
            self.exercise_cache_rollback(user_id, key_id, account, group_id)
            self.exercise_funding_rollback(user_id, key_id)
        elif not video and (legacy_funding or app_rollback):
            self.require_drained()
        token = self.start_app(self.baseline, 'rollback')
        verify_historical_bill('rollback', token)
        if check_announcements:
            old_edit = 'Edited on rollback'
            self.api('PUT', notice_path, {'title': old_edit}, token)
        self.verify_billing_counts('rollback')
        self.api('PUT', f'/api/v1/admin/accounts/{account}', {'name': 'upgrade-fixture-rollback'}, token)
        require(self.snapshot(account) == original, 'rollback account edit changed retained fields')
        require(self.migrations() == after, 'rollback rewrote the migrated schema history')
        if legacy_funding:
            self.verify_team_wallet(team_id, balance_units)
            self.api('PUT', f'/api/v1/keys/{key_id}', {'name': 'rolled-back'}, token)
        if app_rollback:
            self.verify_retired_app(identity)
        if video:
            require(self.video_snapshot() == terminal_records, 'rollback changed terminal video records')
        self.result['rollback_read_write'] = True
        self.stop_app()
        token = self.start_app(self.candidate, 'candidate_again')
        verify_historical_bill('candidate_reupgrade', token)
        if check_announcements:
            self.verify_announcement(token, notice_id, hidden['id'], old_edit, enabled=True, read=True)
            self.api('PUT', notice_path, {'show_in_header': False}, token)
            self.verify_announcement(token, notice_id, hidden['id'], old_edit, enabled=False, read=True)
            self.result['announcement_rollback'] = dict(passed=True, old_edit_preserved=True, stale_edit_rejected=True,
                                                        read_preserved=True, other_audience_hidden=True)
        self.verify_billing_counts('candidate_reupgrade')
        self.verify_workbench('candidate_reupgrade', token)
        final = self.api('GET', config_path, token=token)
        require(final['target_tps'] == 47 and final['preserve_session_affinity'] and not final['enabled'],
                're-upgrade lost saved policy')
        require(self.migrations() == after and self.snapshot(account) == original, 're-upgrade was not idempotent')
        if legacy_funding:
            personal = self.api('GET', f'/api/v1/keys/{key_id}', token=token)
            require(personal.get('name') == 'rolled-back', 'legacy personal key edit was lost')
            self.sql("UPDATE settings SET value='true' WHERE key='teams_enabled'")
            base = f'/api/v1/teams/{team_id}'
            require(self.api('GET', base + '/api-keys', token=token)['total'] == 0, 'deleted team key returned')
            replay = self.api('POST', base + '/wallet/deposit', deposit, token)
            require(replay.get('idempotent_replay') is True, 'team deposit was not replayed')
            self.verify_team_wallet(team_id, balance_units)
            self.sql("UPDATE settings SET value='false' WHERE key='teams_enabled'")
        if legacy_funding or app_rollback or video:
            self.require_drained()
        if video:
            require(self.video_snapshot() == terminal_records, 're-upgrade changed terminal video records')
            self.result['video_rollback'].update(passed=True, terminal_records=2)
        if legacy_funding:
            self.result['team_rollback'].update(passed=True, ledger_entries=1, deposit_replay=True, funds_conserved=True)
        if app_rollback:
            self.verify_retired_app(identity)
            self.api('GET', '/api/v1/app-oauth/me', token=access, expected_status=403, expected_reason='app_disabled')
            self.result['app_rollback'].update(passed=True, retired_history_preserved=True, reupgrade_status=403,
                                               reupgrade_reason='app_disabled')
        self.result['reupgrade_idempotent'] = True
        if getattr(self.args, 'admin_restart', False):
            self.stop_app(restart_token=token)
            token = self.start_app(self.candidate, 'admin_restart')
            require(self.migrations() == after and self.snapshot(account) == original,
                    'admin restart changed migrations or account settings')
            self.verify_billing_counts('admin_restart')
            self.result['admin_restart'] = dict(passed=True, exit_code=0, drain_completed=True)
        key_id, credential = self.exercise_shared_state(account, original, token)
        self.exercise_l1_invalidation(key_id, credential, account, original)
        historical_bill = self.result.get('historical_bill', {})
        require(historical_bill.get('visible_stages') == [
            'baseline', 'candidate_upgrade', 'rollback', 'candidate_reupgrade'],
            'historical bill was not read at every upgrade stage')
        historical_bill['passed'] = True
        self.result['passed'] = True

    def exercise_shared_state(self, account, original, candidate_token):
        # This checks shared configuration/authentication, not whether an old
        # forwarder implements every new scheduling or admission policy.
        candidate = self.app
        migrations = self.migrations()
        legacy_token = self.start_app(self.baseline, 'mixed_legacy', slot='legacy')
        legacy = self.result['stages'][-1]['container_id']
        require(candidate != legacy, 'mixed nodes must have different container identities')
        nodes = self.docker('inspect', '--format', '{{.State.Running}}', candidate, legacy).stdout.splitlines()
        require(nodes == ['true', 'true'], 'both application versions must be running')
        require(int(self.sql("SELECT count(DISTINCT client_addr) FROM pg_stat_activity "
                             "WHERE datname='sub2api_test' AND client_addr IS NOT NULL")) >= 2,
                'mixed nodes did not connect to the shared database')
        probe = {'passed': False, 'candidate_container_id': candidate, 'legacy_container_id': legacy,
                 'database_container_id': self.db, 'redis_container_id': self.redis,
                 'overlap_verified': True, 'l1_cache_enabled': False, 'rounds': []}
        self.result['mixed_shared_state'] = probe
        self.sql("UPDATE users SET balance=100 WHERE email='rehearsal@example.invalid'")
        group = self.api('POST', '/api/v1/admin/groups', {
            'name': 'mixed-state-fixture', 'platform': 'openai',
            'rate_multiplier': 1, 'is_exclusive': False, 'subscription_type': 'standard'},
            candidate_token, app=candidate)
        group_id = group.get('id')
        require(type(group_id) is int and group_id > 0, 'fixture group creation did not return a usable group')
        key = self.api('POST', '/api/v1/keys', {
            'name': 'mixed-state-fixture', 'group_id': group_id, 'concurrency_limit': 3},
                       candidate_token, app=candidate)
        key_id, credential = key.get('id'), key.get('key')
        require(isinstance(key_id, int) and key_id > 0 and isinstance(credential, str) and bool(credential),
                'fixture API key creation did not return a usable key')
        cache_key = 'apikey:auth:' + hashlib.sha256(credential.encode()).hexdigest()
        self.api('PUT', f'/api/v1/admin/api-keys/{key_id}',
                 {'context_token_limit': 1234, 'allow_long_context': False}, candidate_token, app=candidate)
        with ThreadPoolExecutor(max_workers=2) as executor:
            for index, ceiling in enumerate((2345, 3456, 4567), start=1):
                writes = [
                    executor.submit(self.api, 'PUT', f'/api/v1/keys/{key_id}',
                                    {'name': f'legacy-write-{index}'}, legacy_token, app=legacy),
                    executor.submit(self.api, 'PUT', f'/api/v1/admin/api-keys/{key_id}',
                                    {'context_token_limit': ceiling}, candidate_token, app=candidate),
                ]
                for write in writes:
                    write.result()
                edited_account = self.api('PUT', f'/api/v1/admin/accounts/{account}',
                                          {'name': f'mixed-account-{index}'}, legacy_token, app=legacy)
                require(edited_account.get('name') == f'mixed-account-{index}', 'mixed legacy account save was lost')
                require(self.snapshot(account) == original, 'mixed legacy save changed account or monitor fields')
                state = self.api('GET', f'/api/v1/keys/{key_id}', token=candidate_token, app=candidate)
                require(state.get('name') == f'legacy-write-{index}', 'mixed legacy key save was lost')
                require(state.get('context_token_limit') == ceiling and state.get('allow_long_context') is False,
                        'mixed key save erased the candidate policy')
                require(state.get('concurrency_limit') == 3, 'mixed key save erased its concurrency limit')
                versions = []
                for node in (legacy, candidate, legacy, candidate):
                    self.api('GET', '/v1/usage', token=credential, app=node)
                    cached = self.docker('exec', self.redis, 'redis-cli', '--raw', 'GET', cache_key).stdout
                    snapshot = json.loads(cached).get('snapshot', {})
                    version = snapshot.get('version')
                    require(isinstance(version, int), 'authentication did not persist a versioned snapshot')
                    versions.append(version)
                    if node == candidate:
                        require(snapshot.get('context_token_limit') == ceiling and snapshot.get('allow_long_context') is False,
                                'candidate accepted a stale authentication policy')
                        require(snapshot.get('concurrency_limit') == 3, 'authentication lost the shared key limit')
                require(versions[0] == versions[2] and versions[1] == versions[3], 'auth snapshot version is unstable')
                probe['rounds'].append({'context_token_limit': ceiling, 'concurrency_limit': 3,
                                        'allow_long_context': False, 'snapshot_versions': versions,
                                        'old_snapshot_reloaded': versions[0] != versions[1]})
        require(self.migrations() == migrations and self.snapshot(account) == original,
                'mixed writers changed protected state or migration history')
        self.verify_billing_counts('mixed_shared_state')
        probe.update(passed=True, generation_requests=0)
        return key_id, credential

    def exercise_l1_invalidation(self, key_id, credential, account, original):
        candidate = self.result['mixed_shared_state']['candidate_container_id']
        self.stop_app(self.result['mixed_shared_state']['legacy_container_id'])
        refund = self.stage_video_refund(key_id, account) if getattr(self.args, 'video_recovery', False) else None
        self.stop_app(candidate)
        candidate_token = self.start_app(self.candidate, 'mixed_l1_candidate', l1_enabled=True)
        candidate = self.app
        peer_binary = self.baseline if self.args.l1_peer == 'baseline' else self.candidate
        peer_token = self.start_app(peer_binary, 'mixed_l1_peer', slot='legacy', l1_enabled=True)
        peer = self.result['stages'][-1]['container_id']
        nodes = (peer, candidate)
        migrations = self.migrations()
        probe = {'passed': False, 'l1_ttl_seconds': 600, 'l1_reuse_observed': False, 'transitions': [],
                 'peer_kind': self.args.l1_peer}
        self.result['mixed_l1_invalidation'] = probe
        for node in nodes:
            self.api('GET', '/v1/usage', token=credential, app=node)
        # Ristretto admits writes asynchronously. Evict only this fixture's L2
        # entry, then require both warmed nodes to serve without repopulating it.
        time.sleep(0.1)
        cache_key = 'apikey:auth:' + hashlib.sha256(credential.encode()).hexdigest()
        self.docker('exec', self.redis, 'redis-cli', 'DEL', cache_key)
        for node in nodes:
            self.api('GET', '/v1/usage', token=credential, app=node)
        exists = self.docker('exec', self.redis, 'redis-cli', 'EXISTS', cache_key).stdout.strip()
        require(exists == '0', 'warmed nodes did not reuse their process-local authentication cache')
        probe['l1_reuse_observed'] = True

        def observe(expected, stale):
            started = time.monotonic()
            attempts = []
            for node in nodes:
                count = 0
                while True:
                    count += 1
                    try:
                        self.api('GET', '/v1/usage', token=credential, app=node, expected_status=expected)
                        break
                    except RuntimeError as error:
                        if str(error) != f'local API GET /v1/usage: HTTP {stale}' or time.monotonic() - started >= 3:
                            raise
                        time.sleep(0.05)
                attempts.append(count)
            return {'expected_status': expected, 'attempts': attempts,
                    'seconds': round(time.monotonic() - started, 3)}

        self.api('PUT', f'/api/v1/keys/{key_id}', {'status': 'inactive'}, peer_token, app=peer)
        probe['transitions'].append(observe(401, 200))
        self.api('PUT', f'/api/v1/keys/{key_id}', {'status': 'active'}, candidate_token, app=candidate)
        probe['transitions'].append(observe(200, 401))
        self.exercise_missed_invalidation(key_id, credential, nodes, (peer_token, candidate_token), observe)
        state = self.api('GET', f'/api/v1/keys/{key_id}', token=candidate_token, app=candidate)
        require(state.get('status') == 'active' and state.get('context_token_limit') == 4567
                and state.get('allow_long_context') is False and state.get('concurrency_limit') == 3,
                'L1 invalidation or recovery changed the key policy')
        require(self.migrations() == migrations and self.snapshot(account) == original,
                'L1 invalidation or recovery changed protected state')
        self.verify_billing_counts('mixed_l1_invalidation')
        if refund:
            require(len(set(nodes)) == 2 and self.result['mixed_shared_state']['candidate_container_id'] not in nodes,
                    'expected two replacement containers')
            running = self.docker('inspect', '--format', '{{.State.Running}}', *nodes).stdout.splitlines()
            require(running == ['true', 'true'], 'both replacement workers must be running')
            self.resume_video_refund(*refund)
            self.result['video_recovery']['replacement_nodes'] = len(nodes)
        probe.update(passed=True, generation_requests=0)

    def exercise_missed_invalidation(self, key_id, credential, nodes, tokens, observe):
        channel = 'auth:cache:invalidate'

        def subscribers():
            result = self.docker('exec', self.redis, 'redis-cli', '--raw', 'PUBSUB', 'NUMSUB', channel)
            lines = result.stdout.strip().splitlines()
            require(len(lines) == 2 and lines[0] == channel, 'invalid fixture subscription observation')
            return int(lines[1])

        def set_subscriptions(enabled):
            sign = '+' if enabled else '-'
            response = self.docker('exec', self.redis, 'redis-cli', 'ACL', 'SETUSER', 'default',
                                   sign + 'subscribe', sign + 'psubscribe')
            require(response.stdout.strip() == 'OK', 'fixture subscription permissions were not changed')

        result = {'passed': False, 'rounds': []}
        self.result.setdefault('mixed_l1_invalidation', {})['missed_invalidation'] = result
        require(subscribers() == len(nodes), 'both fixture authentication subscribers must be ready')
        for index, label in enumerate(('peer', 'candidate')):
            current = {'writer': label, 'permissions_restored': False}
            result['rounds'].append(current)
            for node in nodes:
                self.api('GET', '/v1/usage', token=credential, app=node)
            time.sleep(0.1)
            # Restrict only this disposable Redis. GET/DEL/PUBLISH and the DB
            # remain available, while resubscription is impossible during the save.
            try:
                set_subscriptions(False)
                killed = self.docker('exec', self.redis, 'redis-cli', 'CLIENT', 'KILL', 'TYPE', 'pubsub')
                require(int(killed.stdout.strip()) >= len(nodes), 'fixture pubsub connections were not interrupted')
                require(subscribers() == 0, 'fixture subscriptions survived the interruption')
                self.api('PUT', f'/api/v1/keys/{key_id}', {'status': 'inactive'}, tokens[index], app=nodes[index])
                require(subscribers() == 0, 'the invalidation was not published during the subscription gap')
                current['subscribers_at_save'] = 0
            finally:
                set_subscriptions(True)
                current['permissions_restored'] = True
            deadline = time.monotonic() + 12
            while True:
                recovered = subscribers()
                current['subscribers_after_recovery'] = recovered
                if recovered == len(nodes):
                    break
                require(time.monotonic() < deadline, 'fixture authentication subscriptions did not recover')
                time.sleep(0.1)
            revoked = observe(401, 200)
            other = 1 - index
            self.api('PUT', f'/api/v1/keys/{key_id}', {'status': 'active'}, tokens[other], app=nodes[other])
            restored = observe(200, 401)
            current.update(revoked=revoked, restored=restored)
        result['passed'] = True
        return result


def requires_funding_proof(sql):
    # The verified candidate, not the supplied standard result, determines the required evidence.
    return 'personal_leases' in sql or 'gemini_cache_mutations' in sql


def check_bundle_run(result, sql, label):
    sql_digest = hashlib.sha256(sql.encode()).hexdigest()
    required = ('passed', 'old_checksums_preserved', 'rollback_read_write', 'reupgrade_idempotent')
    require(isinstance(result, dict) and all(result.get(field) is True for field in required)
            and result.get('production_changed') is False and result.get('rollback_sql_sha256') == sql_digest
            and result.get('rollback_blockers') == [], f'{label} is missing completed upgrade or rollback checks')
    if requires_funding_proof(sql):
        for section, fields in (
            ('gemini_cache_rollback', ('patch_blocked', 'stale_delete_blocked', 'expired_delete_blocked', 'drained')),
            ('funding_rollback', ('legacy_blocked', 'active_blocked', 'review_blocked', 'bounded_zero_blocked',
                                  'bounded_positive_blocked', 'wallet_index_blocked', 'wallet_amount_blocked',
                                  'scope_index_blocked', 'scope_amount_blocked', 'transfer_blocked',
                                  'postgres_drained', 'redis_drained')),
        ):
            proof = result.get(section)
            require(isinstance(proof, dict) and all(proof.get(field) is True for field in fields),
                    f'{label} is missing {section} checks')
    before, after = result.get('before_migrations'), result.get('after_migrations')
    require(type(before) is int and type(after) is int and 0 < before <= after,
            f'{label} is missing migration counts')
    expected = ('baseline', 'candidate', 'rollback', 'candidate_again')
    stages = result.get('stages')
    require(isinstance(stages, list) and all(isinstance(s, dict) for s in stages), f'{label} is missing runtime evidence')
    core = [s for s in stages if s.get('stage') in expected]
    require(tuple(s['stage'] for s in core) == expected, f'{label} is missing required runtime stages')
    for stage in core:
        role = 'baseline' if stage['stage'] in ('baseline', 'rollback') else 'candidate'
        require(all(stage.get(key) is True for key in ('health', 'login', 'fixture_onboarding'))
                and stage.get('loaded_sha256') == result.get(role + '_binary_sha256'),
                f'{label} does not prove the running {role} binary')


def local_rehearse(args, verify, sha256):
    baseline = Path(args.baseline).resolve()
    metadata = json.loads((baseline / 'release-manifest.json').read_text(encoding='utf-8'))
    require(metadata['repository'] == 'a5116107/ransub2api', 'unexpected baseline repository')
    require(metadata.get('simple') is True, 'baseline rehearsal expects the Linux amd64 release')
    mixed = getattr(args, 'mixed_v2255_history', False)
    require(mixed != '', 'standard result path must not be empty')
    baseline_args = argparse.Namespace(input=str(baseline / 'input'), version=metadata['version'],
                                       sha=metadata['sha'], simple=True)
    run = Rehearsal(args)
    candidate = run.candidate
    bundle = candidate.resolve() if candidate.is_dir() else None
    require(not candidate.is_symlink(), 'candidate must not be a symlink')
    if mixed:
        identity = (metadata['version'], metadata['sha'])
        require(identity == ('2.25.5-ransub.9', '6a1a140fa5955af33152b49bc23098a821eeae2d')
                or (bundle is not None and identity == MIXED_HISTORY_BUNDLE),
                'mixed history requires 2.25.5-ransub.9 or the published .14 bundle')
    verified = verify(baseline_args, rehearsal_baseline=metadata) if bundle else verify(baseline_args)
    roots = [baseline]
    if bundle:
        roots.append(bundle)
        require(not mixed or isinstance(mixed, str), 'supply the standard result for a mixed bundle rehearsal')
        run.candidate = run.baseline.with_name('candidate-sub2api')
    else:
        require(not isinstance(mixed, str), 'standard result requires a candidate bundle')
    output = Path(args.output)
    destination = output.resolve()
    require(output.parent.is_dir() and destination not in (run.baseline, run.candidate.resolve())
            and not any(destination.is_relative_to(root) or run.baseline.parent.is_relative_to(root) for root in roots),
            'invalid rehearsal scratch or output location')
    try:
        evidence = output.open('x', encoding='utf-8')
    except OSError as error:
        raise RuntimeError('rehearsal output must be a new writable file') from error
    with evidence:
        try:
            if bundle:
                info = json.loads((bundle / 'release-manifest.json').read_text(encoding='utf-8'))
                require(isinstance(info, dict) and info.get('repository') == metadata['repository']
                        and info.get('simple') is True and info.get('build_type') == 'release'
                        and info.get('targets') == [{'goos': 'linux', 'goarch': 'amd64'}]
                        and isinstance(info.get('version'), str)
                        and info.get('sha') == run.owner and re.fullmatch(r'[0-9a-f]{40}', run.owner),
                        'candidate release identity mismatch')
                version = info['version']
                files = verify(argparse.Namespace(input=str(bundle / 'input'), version=version,
                                                  sha=run.owner, simple=True), require_rollback=True)
                (name, digest), = files.items()
                require((bundle / 'checksums.txt').read_text(encoding='utf-8') == f'{digest}  {name}\n',
                        'candidate release checksum mismatch')
                candidate_hash = run.extract(bundle / 'input' / name, 'candidate', digest)
                run.result.update(candidate_version=version, candidate_archive_sha256=digest)
            run.preflight()
            archive = baseline / 'input' / f"sub2api_{metadata['version']}_linux_amd64.tar.gz"
            baseline_digest = verified[archive.name] if bundle else None
            baseline_hash = run.extract(archive, 'baseline', baseline_digest)
            run.result.update(baseline_source=metadata['sha'], baseline_version=metadata['version'],
                              baseline_binary_sha256=sha256(run.baseline), candidate_binary_sha256=sha256(run.candidate))
            if bundle:
                require(run.result['candidate_binary_sha256'] == candidate_hash and
                        run.result['baseline_binary_sha256'] == baseline_hash, 'extracted binary mismatch')
                run.result['baseline_archive_sha256'] = baseline_digest
                if mixed:
                    raw = Path(mixed).read_bytes()
                    previous = json.loads(raw)
                    check_bundle_run(previous, run.bundle_sql, 'standard result')
                    cleanup = previous.get('cleanup')
                    require(isinstance(cleanup, list) and cleanup and not previous.get('cleanup_error')
                            and all(isinstance(item, dict) and item.get('removed') is True for item in cleanup),
                            'standard result is missing successful cleanup')
                    fields = ('source', 'candidate_version', 'candidate_archive_sha256', 'candidate_binary_sha256',
                              'baseline_source', 'baseline_version', 'baseline_archive_sha256', 'baseline_binary_sha256')
                    require(previous.get('before_migrations') == 520 and 'mixed_history_sha256' not in previous
                            and all(previous.get(field) == run.result[field] for field in fields),
                            'standard result did not pass with this baseline, candidate archive, binary and rollback SQL')
                    run.result['standard_result_sha256'] = hashlib.sha256(raw).hexdigest()
            for name, binary, sha in (('baseline', run.baseline, metadata['sha']), ('candidate', run.candidate, run.owner)):
                banner = run.version(binary)
                commits = re.findall(r'\bcommit: *([^,\s)]*)', banner)
                require(re.fullmatch(r'[0-9a-f]{40}', sha) and commits == [sha], f'{name} binary source mismatch')
                if bundle:
                    require(re.findall(r'\bSub2API (\S+) \(commit:', banner) == [run.result[name + '_version']],
                            f'{name} binary version mismatch')
            run.exercise()
            if bundle:
                check_bundle_run(run.result, run.bundle_sql, 'candidate result')
        except (RuntimeError, OSError, subprocess.SubprocessError, ValueError, tarfile.TarError, KeyError) as error:
            run.result.update(passed=False, error=str(error))
        finally:
            run.cleanup()
            evidence.write(json.dumps(run.result, indent=2) + '\n')
    print(json.dumps(run.result))
    require(run.result['passed'], 'local rehearsal failed; inspect the result for the remaining observation')
