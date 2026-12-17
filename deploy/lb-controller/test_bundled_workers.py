import io
import hashlib
import json
from pathlib import Path
import subprocess
import sys
import tarfile
import tempfile
import unittest
from unittest.mock import patch

import bootstrap
import controller
import ingress
import node
import schema
from controller import Controller


class BundleTests(unittest.TestCase):
    def test_verified_archive_requires_every_worker_file(self):
        with tempfile.TemporaryDirectory() as tmp:
            root=Path(tmp)
            archive=root/'archive.tar.gz'
            def build(names):
                with tarfile.open(archive,'w:gz') as tar:
                    for name in names:
                        item=tarfile.TarInfo('deploy/lb-controller/'+name)
                        item.size=3
                        tar.addfile(item,io.BytesIO(b'key'))
                return {'version':'1.2.3','commit':'a'*40,'assets':{'amd64':{'sha256':node.digest(archive)}}}
            with self.assertRaisesRegex(RuntimeError,'release_has_no_worker_bundle'):
                bootstrap.install_bundle(root,build(['node.py']),'amd64',archive)
            release=build(bootstrap.FILES)
            dest=bootstrap.install_bundle(root,release,'amd64',archive)
            self.assertEqual(json.loads((dest/'bundle.json').read_text())['commit'],release['commit'])
            self.assertFalse((root/'node-current').exists())

    def test_missing_enrollment_script_is_rejected(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            archive = root/'release.tar.gz'
            with tarfile.open(archive, 'w:gz') as tar:
                for name in bootstrap.FILES:
                    if name == 'enroll.py':
                        continue
                    entry = tarfile.TarInfo('deploy/lb-controller/'+name)
                    entry.size = 3
                    tar.addfile(entry, io.BytesIO(b'key'))
            release = {'version': '2.29.5-ransub.1', 'commit': 'a'*40,
                       'assets': {'amd64': {'sha256': node.digest(archive)}}}
            with self.assertRaisesRegex(RuntimeError, 'release_has_no_worker_bundle'):
                bootstrap.install_bundle(root, release, 'amd64', archive)
            self.assertFalse((root/release['commit']).exists())

    def test_extracted_custom_bundle_loads_all_worker_entrypoints(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            archive = root/'release.tar.gz'
            with tarfile.open(archive, 'w:gz') as tar:
                for name in bootstrap.FILES:
                    tar.add(Path(__file__).with_name(name), 'deploy/lb-controller/'+name)
            release = {'version': '2.29.5-ransub.10', 'commit': 'a'*40,
                       'assets': {'amd64': {'sha256': node.digest(archive)}}}
            dest = bootstrap.install_bundle(root, release, 'amd64', archive)
            result = subprocess.run([sys.executable, '-B', '-c',
                "import bootstrap,controller,enroll,ingress,node,schema; "
                "assert node.version_key('2.29.5-ransub.10') == (2,29,5,10); "
                "print(node.GITHUB_REPOSITORY)"], cwd=dest, check=True, capture_output=True, text=True)
            self.assertEqual(result.stdout.strip(), 'a5116107/ransub2api')
            self.assertEqual({p.name for p in dest.iterdir()}, {*bootstrap.FILES, 'bundle.json'})

    def test_node_request_requires_local_inventory_and_canonical_job(self):
        inventory={'id':'node'}
        import sys
        for supplied, args in [({'id':'another'},{}),(inventory,{'task_id':'../outside'})]:
            message={'node':supplied,'action':'cleanup','args':args}
            with patch.object(sys,'stdin') as stdin:
                stdin.buffer=io.BytesIO(json.dumps(message).encode())
                with self.assertRaises((RuntimeError,ValueError)):
                    bootstrap.read_spec(inventory)


class ManagedIngressTests(unittest.TestCase):
    def setUp(self):
        temp=tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root=Path(temp.name)
        self.conf=self.root/'nginx.conf'
        self.original='upstream demo_pool {\n server 127.0.0.1:8001 weight=4;\n server 127.0.0.2:8001 weight=1;\n keepalive 32;\n}'
        self.prefix='# Existing HTTPS config\n'
        self.suffix='\nserver { listen 443; }\n'
        self.conf.write_text(self.prefix+self.original+self.suffix)
        self.ids={'a':'a'*32,'b':'b'*32}
        for name,value in [('CONF',self.root),('safe_file',lambda p:None),('loaded',lambda *args:True),('reload_pool',lambda:None)]:
            ctx=patch.object(ingress,name,value);ctx.start();self.addCleanup(ctx.stop)
        ctx=patch.object(ingress,'probe',side_effect=lambda addr,endpoint:(True,self.ids['a' if addr.startswith('127.0.0.1') else 'b']))
        self.probe=ctx.start();self.addCleanup(ctx.stop)
        self.plan=ingress.prepare('demo',self.root,self.ids)

    def test_withdraw_restore_preserves_weights_and_other_config(self):
        fingerprint=self.plan['fingerprint']
        result=ingress.switch(self.root,'a',True,self.ids,fingerprint)
        self.assertEqual(result['excluded'],['a'])
        self.assertIn('weight=4 down;',self.conf.read_text())
        self.assertEqual(ingress.switch(self.root,'a',False,self.ids,fingerprint)['excluded'],[])
        self.assertEqual(self.conf.read_text(),self.prefix+self.original+self.suffix)

    def test_single_origin_temporarily_adds_verified_standby(self):
        single=self.original.replace(' server 127.0.0.2:8001 weight=1;\n','')
        self.conf.write_text(self.prefix+single+self.suffix)
        plan=ingress.prepare('demo',self.root,self.ids,standbys={'b':'127.0.0.2:8001'})
        self.assertNotIn('backup;',self.conf.read_text())
        ingress.switch(self.root,'a',True,self.ids,plan['fingerprint'])
        self.assertIn('127.0.0.2:8001 backup;',self.conf.read_text())
        ingress.switch(self.root,'a',False,self.ids,plan['fingerprint'])
        self.assertEqual(self.conf.read_text(),self.prefix+single+self.suffix)

    def test_dead_peer_and_operator_edit_block_changes(self):
        self.probe.side_effect=lambda *args:(False,'')
        with self.assertRaisesRegex(RuntimeError,'no_ready_replacement'):
            ingress.switch(self.root,'a',True,self.ids,self.plan['fingerprint'])
        self.conf.write_text(self.conf.read_text()+'# change')
        with self.assertRaisesRegex(RuntimeError,'configuration_changed'):
            ingress.switch(self.root,'a',True,self.ids,self.plan['fingerprint'])

    def test_reload_failure_restores_file_and_does_not_confirm_switch(self):
        with patch.object(ingress,'reload_pool',side_effect=[OSError(),None]):
            with self.assertRaisesRegex(RuntimeError,'ingress_reload_failed'):
                ingress.switch(self.root,'a',True,self.ids,self.plan['fingerprint'])
        self.assertEqual(self.conf.read_text(),self.prefix+self.original+self.suffix)
        self.assertEqual(ingress.status(self.root)['excluded'],[])


class SetupTests(unittest.TestCase):
    def test_incomplete_ingress_check_never_enables_rolling(self):
        with tempfile.TemporaryDirectory() as tmp:
            cfg={'site_id':'demo','nodes':[{'id':'a','role':'full'},{'id':'b','role':'gateway'}]}
            c=Controller(cfg,Path(tmp))
            self.addCleanup(c.db.close)
            task={'id':'id','kind':'check_ingress','node_ids':['a','b'],'steps':[]}
            c.instances=lambda:{'a':'a'*32,'b':'b'*32}
            c.cancelled=lambda t:False
            c.mutate=lambda t,n,action,args: {'configured':n=='a','members':['a','b'],'fingerprint':'x'}
            with self.assertRaisesRegex(RuntimeError,'pool_not_identified'):
                c.setup_task(task)
            self.assertFalse(c.routing_plan())
            self.assertFalse(c.routing_available())


class SchemaPlanTests(unittest.TestCase):
    def test_catalog_uses_custom_source_root_and_preserves_migration_checksums(self):
        commit = 'a'*40
        source = io.BytesIO()
        body = b'-- preserve traffic\nSELECT 1;\n'
        with tarfile.open(fileobj=source, mode='w:gz') as tar:
            for prefix, name, data in [
                    ('ransub2api-'+commit, '398_drop_user_traffic.sql', body),
                    ('ransub2api-'+commit, '419_balance_billing.sql', b'SELECT 2;'),
                    ('sub2api-'+commit, '398_drop_user_traffic.sql', b'DROP TABLE user_traffic_events;')]:
                entry = tarfile.TarInfo(prefix+'/backend/migrations/'+name)
                entry.size = len(data)
                tar.addfile(entry, io.BytesIO(data))
        source.seek(0)
        with tempfile.TemporaryDirectory() as tmp, patch.object(schema.urllib.request, 'urlopen', return_value=source) as request:
            expected = {'398_drop_user_traffic.sql': hashlib.sha256(body.strip()).hexdigest(),
                        '419_balance_billing.sql': hashlib.sha256(b'SELECT 2;').hexdigest()}
            self.assertEqual(schema.catalog(Path(tmp), commit), expected)
            self.assertEqual(schema.catalog(Path(tmp), commit), expected)
            request.assert_called_once_with('https://codeload.github.com/a5116107/ransub2api/tar.gz/'+commit, timeout=30)

    def test_invalid_catalog_commit_is_rejected_before_read_or_download(self):
        with tempfile.TemporaryDirectory() as tmp, patch.object(schema.urllib.request, 'urlopen') as request:
            with self.assertRaisesRegex(RuntimeError, 'invalid_release_commit'):
                schema.catalog(Path(tmp), '../other')
            request.assert_not_called()

    def test_custom_schema_downgrade_is_rejected_before_observation(self):
        with patch.object(controller, 'release', return_value={'version': '2.29.5-ransub.2'}), \
                patch.object(node, 'identity', return_value={'version': '2.29.5-ransub.10'}), \
                patch.object(schema, 'observation') as observed:
            with self.assertRaisesRegex(RuntimeError, 'downgrade_not_supported'):
                schema.execute('demo', {'binary_path': '/service'}, Path('/unused'), 'schema_preview', {'version': '2.29.5-ransub.2'})
            observed.assert_not_called()

    def test_preview_must_match_on_every_node_before_apply(self):
        with tempfile.TemporaryDirectory() as tmp:
            c=Controller({'site_id':'demo','nodes':[{'id':'p','role':'full'},{'id':'g','role':'gateway'}]},Path(tmp))
            self.addCleanup(c.db.close)
            c.cfg['migration_write_enabled'] = True
            task={'id':'t','kind':'schema_apply','preview_id':'old','version':'3.0.0',
                  'apply_migrations':True,'steps':[]}
            c.db.execute('INSERT INTO tasks VALUES(?,?,?)',(task['id'],'fixture',json.dumps(task)))
            c.db.commit()
            sample={'fingerprint':'abc','database':'db','commit':'f'*40,'pending':['sample.sql']}
            c.remote=lambda n,*args: dict(sample,fingerprint=n)
            with self.assertRaisesRegex(RuntimeError,'nodes_do_not_share_schema'):
                c.schema_task(task)
            c.remote=lambda *args: dict(sample)
            c.task=lambda *_:{'kind':'schema_preview','state':'complete','node_ids':['p','g'],
                              'version':'3.0.0','schema_plan':dict(sample,pending=[])}
            with self.assertRaisesRegex(RuntimeError,'schema_preview_changed'):
                c.schema_task(task)


class CustomReleaseTests(unittest.TestCase):
    def test_stable_versions_sort_numerically_and_reject_other_channels(self):
        versions = ['2.25.5-ransub.9', '2.29.5', '2.29.5-ransub.1', '2.29.5-ransub.2', '2.29.5-ransub.10', '2.30.0']
        self.assertEqual(sorted(reversed(versions), key=node.version_key), versions)
        for version in ('v2.29.5', '2.29.5-rc.1', '2.29.5-ransub.0', '2.29.5-ransub.01',
                        '02.29.5', '2.29.5-ransub.1+dirty', '2.29.5\n', None, 123):
            with self.subTest(version=version), self.assertRaisesRegex(ValueError, 'stable_release_required'):
                node.version_key(version)

    def test_release_metadata_and_catalog_use_the_custom_repository(self):
        version = '2.29.5-ransub.10'
        payload = {'draft': False, 'prerelease': False, 'assets': [{
            'name': 'sub2api_'+version+'_linux_amd64.tar.gz', 'digest': 'sha256:'+'f'*64,
            'browser_download_url': 'https://github.com/a5116107/ransub2api/releases/download/v'+version+'/sub2api_'+version+'_linux_amd64.tar.gz'}]}
        response = json.dumps(payload).encode()
        with patch.object(controller.urllib.request, 'urlopen') as request:
            request.return_value.__enter__.return_value.read.return_value = response
            self.assertEqual(controller.github('/releases/latest'), payload)
            self.assertEqual(request.call_args.args[0].full_url,
                             'https://api.github.com/repos/a5116107/ransub2api/releases/latest')
        with patch.object(controller, 'github', side_effect=[payload, {'object': {'type': 'commit', 'sha': 'a'*40}}]) as request:
            release = controller.release(version)
            self.assertEqual(release['version'], version)
            self.assertEqual(release['assets']['amd64']['sha256'], 'f'*64)
            self.assertEqual([call.args[0] for call in request.call_args_list],
                             ['/releases/tags/v'+version, '/git/ref/tags/v'+version])

    def test_release_catalog_keeps_custom_stable_and_excludes_prereleases(self):
        items = [{'tag_name': 'v'+version, 'published_at': 'now', 'draft': draft, 'prerelease': prerelease}
                 for version, draft, prerelease in [('2.29.5-ransub.2', False, False),
                    ('2.29.5-ransub.10', False, False), ('2.29.5', False, False),
                    ('2.30.0-rc.1', False, True), ('2.30.0-ransub.1', True, False)]]
        handler = object.__new__(controller.HTTP)
        handler.path = '/releases'
        with patch.object(controller, 'github', return_value=items), patch.object(handler, 'reply') as reply:
            handler.do_GET()
        self.assertEqual([item['version'] for item in reply.call_args.args[0]],
                         ['2.29.5-ransub.10', '2.29.5-ransub.2', '2.29.5'])

    def test_worker_selection_rejects_revision_downgrade_before_fetch(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            bundle = root/('a'*40)
            bundle.mkdir()
            (bundle/'bundle.json').write_text(json.dumps({'version': '2.29.5-ransub.10', 'commit': 'a'*40}))
            (root/'node-current').write_text('a'*40)
            with patch.object(controller, 'release') as release:
                with self.assertRaisesRegex(RuntimeError, 'worker_downgrade_refused'):
                    bootstrap.select(root, 'node', '2.29.5-ransub.2', 'amd64')
                release.assert_not_called()
