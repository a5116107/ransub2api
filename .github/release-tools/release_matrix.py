#!/usr/bin/env python3
"""Split GoReleaser builds across runners without requiring GoReleaser Pro."""
import argparse
import hashlib
import itertools
import json
import os
import posixpath
from pathlib import Path
import re
import shutil
import stat
import subprocess
import tarfile
import tempfile
import zipfile
from datetime import datetime, timezone
from urllib.parse import quote

import yaml
from github_api import github
from release_rehearsal import MIXED_HISTORY_FIXTURE, ROLLBACK_SQL, local_rehearse, tar_executable

FULL_CONFIG = Path('.goreleaser.yaml')
SIMPLE_CONFIG = Path('.goreleaser.simple.yaml')
VERSION_FILE = Path('backend/cmd/server/VERSION')
VERSION_RE = re.compile(r'\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?')
CUSTOM_STABLE_RE = re.compile(r'\d+\.\d+\.\d+-ransub\.[1-9]\d*')
CUSTOM_REPOSITORY = 'a5116107/ransub2api'
# Match the existing updater; a valid checksum alone does not make an installable archive.
MAX_UPDATE_DOWNLOAD_BYTES = 500 * 1024 * 1024
MAX_UPDATE_BINARY_BYTES = 500 * 1024 * 1024
WORKER_FILES = ('bootstrap.py', 'controller.py', 'enroll.py', 'ingress.py', 'node.py', 'schema.py')
WORKER_BUNDLE_MIN_VERSION = (2, 29, 5)
LEGACY_CUSTOM_MAX = (2, 25, 5, 9)
# Actual owner releases only. Local builds with the same version may already include workers.
PUBLISHED_PRE_WORKER_BASELINES = {
    ('2.25.5-ransub.10', 'd17c1da8c01e4bd5588759b7d348fa20ef0274c7'):
        '45f62f9c4ee163ca905fa530b1b8139099ad1992217d5f44942d564d560fc76a',
    ('2.25.5-ransub.11', '370dc1870106ba4a363a68bc322504bd3272e864'):
        'e79c7572202b8d6146eca4b70fc08b525ffafa940cda9a4596a4d7d307d1d43c',
    ('2.25.5-ransub.12', '7df3854e08d9a39ae05faa475a26078b40d98368'):
        'e2480c023888d35c6f728540bec71c3e6ced2f00ac908184e30899dddb2a4ad8',
    ('2.25.5-ransub.13', '26066588fc3aa3a1559da46310e74e85d22e7739'):
        '3ef652fa0670b849fc3a51019ad8388ac8fd807930f73d24daafc40ad8e68734',
    ('2.25.5-ransub.14', '191ee122b23bedb3cd1c1b60bef5ecc5298c1e02'):
        'a23da1030c076df5a2963746dced88e185f29412ea0e51a5c768cebb2b2b30f6',
    ('2.25.5-ransub.15', '8171b29aeecff419d4a939f148098ed31148bfa4'):
        '18c33a4874ab031b21b098a92877e960f726a50751bd6e6cc48ca32c7f70fd0b',
    ('2.25.5-ransub.16', 'd89860475e670b7116a48e3db6101f120637075e'):
        'f50ed17f61af13e4a2aae4ada2b21d768897bf179d0de8309cc4ac4538741edb',
}
IMAGE_NOTICES = ('THIRD_PARTY_NOTICES.md', 'LICENSES/BEpusdt-GPL-3.0.txt')
RELEASE_FILES = (ROLLBACK_SQL, *IMAGE_NOTICES)


def custom_version(tag):
    match = re.fullmatch(r'v(\d+)\.(\d+)\.(\d+)-ransub\.([1-9]\d*)', tag)
    if not match:
        raise ValueError('automatic publication requires a custom stable tag')
    return tuple(map(int, match.groups()))


def automatic_source():
    if os.environ.get('GITHUB_REPOSITORY') != CUSTOM_REPOSITORY or os.environ.get('GITHUB_REF') != 'refs/heads/production':
        raise ValueError('automatic publication requires the owner production branch')
    sha = subprocess.check_output(['git', 'rev-parse', 'HEAD'], text=True, encoding='utf-8').strip()
    remote = subprocess.check_output(['git', 'ls-remote', 'origin', 'refs/heads/production'], text=True, encoding='utf-8').split()
    return sha, bool(remote and remote[0] == sha)


def automatic_plan(args):
    sha, current = automatic_source()
    result = {'publish': 'false', 'sha': sha, 'reason': 'production advanced before this run'}
    if current:
        latest = github('GET', f'repos/{CUSTOM_REPOSITORY}/releases/latest')
        latest_tag = latest['tag_name']
        if latest.get('draft') or latest.get('prerelease'):
            raise ValueError('automatic publication requires an existing custom stable channel')
        published_version = custom_version(latest_tag)
        pinned = VERSION_FILE.read_text(encoding='utf-8').strip()
        if not VERSION_RE.fullmatch(pinned) or ('-' in pinned and not CUSTOM_STABLE_RE.fullmatch(pinned)):
            raise ValueError('automatic publication requires a stable VERSION')
        base = pinned.split('-')[0]
        if tuple(map(int, base.split('.'))) < published_version[:3]:
            raise ValueError('automatic publication must not downgrade the stable channel')
        subprocess.run(['git', 'merge-base', '--is-ancestor', f'{latest_tag}^{{commit}}', 'HEAD'], check=True)
        changed = subprocess.run(['git', 'diff', '--quiet', f'{latest_tag}^{{commit}}', 'HEAD', '--', '.',
                                  ':(exclude).github/**', ':(exclude)docs/**', ':(exclude)**/*.md',
                                  ':(exclude)backend/**/*_test.go',
                                  ':(exclude,literal)' + MIXED_HISTORY_FIXTURE,
                                  ':(exclude)backend/cmd/server/VERSION'], check=False).returncode
        if changed not in (0, 1):
            raise ValueError('could not compare production with the published source')
        result.update(reason='published application source is unchanged', image_tag=latest_tag, image_version=latest_tag[1:])
        if changed:
            tags = subprocess.check_output(['git', 'tag', '--list', f'v{base}-ransub.*'], text=True, encoding='utf-8').splitlines()
            valid = {tag: custom_version(tag) for tag in tags if CUSTOM_STABLE_RE.fullmatch(tag.removeprefix('v'))}
            here = subprocess.check_output(['git', 'tag', '--points-at', 'HEAD', '--list', f'v{base}-ransub.*'],
                                           text=True, encoding='utf-8').splitlines()
            pending = [tag for tag in here if tag in valid and valid[tag] > published_version]
            if pending:
                tag = max(pending, key=valid.get)
            else:
                revision = max((value[-1] for value in valid.values()), default=0) + 1
                tag = f'v{base}-ransub.{revision}'
            result.update(publish='true', tag=tag, version=tag[1:], image_tag=tag, image_version=tag[1:], reason='production application changed')
    with Path(os.environ['GITHUB_OUTPUT']).open('a', encoding='utf-8') as output:
        for key, value in result.items():
            output.write(f'{key}={value}\n')
    print(json.dumps(result))


def automatic_publish(args):
    sha, current = automatic_source()
    if not current:
        raise ValueError('production advanced during the build; no release was published')
    output = Path(args.input).resolve()
    manifest = json.loads((output / 'release-manifest.json').read_text(encoding='utf-8'))
    if manifest['repository'] != CUSTOM_REPOSITORY or manifest['sha'] != sha or not CUSTOM_STABLE_RE.fullmatch(manifest['version']):
        raise ValueError('automatic release does not match the selected production source')
    verify(argparse.Namespace(input=str(output / 'input'), version=manifest['version'], sha=sha, simple=manifest['simple']))
    tag = 'v' + manifest['version']
    latest = github('GET', f'repos/{CUSTOM_REPOSITORY}/releases/latest')
    if custom_version(tag) <= custom_version(latest['tag_name']):
        raise ValueError('selected release must be newer than the published stable version')
    notes = output / 'release-notes.md'
    changes = subprocess.check_output(['git', 'log', '--format=- %s', '-30', f'{latest["tag_name"]}..HEAD'], text=True, encoding='utf-8').strip()
    notes.write_text(f'# RanSub2API {manifest["version"]}\n\nProduction source: `{sha}`\n\n{changes}\n', encoding='utf-8')
    tagged = subprocess.run(['git', 'rev-parse', '--verify', '--quiet', f'refs/tags/{tag}^{{commit}}'], capture_output=True, text=True, encoding='utf-8')
    if tagged.returncode == 0:
        if tagged.stdout.strip() != sha:
            raise ValueError('existing release tag identifies different source')
    elif tagged.returncode == 1:
        subprocess.run(['git', '-c', 'tag.gpgSign=false', 'tag', '-a', tag, '-m', f'RanSub2API {manifest["version"]}'], check=True)
    else:
        raise ValueError('could not inspect the selected release tag')
    subprocess.run(['git', 'push', 'origin', f'refs/tags/{tag}'], check=True)
    local_publish(argparse.Namespace(input=str(output), notes=str(notes), automatic=True))


def config(simple=False):
    return yaml.safe_load((SIMPLE_CONFIG if simple else FULL_CONFIG).read_text(encoding='utf-8'))


def targets(simple=False):
    build = config()['builds'][0]
    result = []
    for goos, goarch in itertools.product(build['goos'], build['goarch']):
        item = {'goos': goos, 'goarch': goarch}
        if any(all(item.get(k) == v for k, v in rule.items()) for rule in build.get('ignore', [])):
            continue
        if not simple or item == {'goos': 'linux', 'goarch': 'amd64'}:
            result.append(item)
    if not result:
        raise ValueError('empty release target matrix')
    return result


def archive_name(version, target):
    if not VERSION_RE.fullmatch(version) or target not in targets():
        raise ValueError('invalid release version or target')
    suffix = 'zip' if target['goos'] == 'windows' else 'tar.gz'
    return f"sub2api_{version}_{target['goos']}_{target['goarch']}.{suffix}"


def sha256(path):
    with path.open('rb') as stream:
        return hashlib.file_digest(stream, 'sha256').hexdigest()


def plan(args):
    sha = subprocess.check_output(['git', 'rev-parse', 'HEAD'], text=True, encoding='utf-8').strip()
    if args.dry_run:
        version = VERSION_FILE.read_text(encoding='utf-8').strip()
        tag = 'v' + version
    else:
        tag = args.ref
        version = tag.removeprefix('v')
        if not tag.startswith('v') or not VERSION_RE.fullmatch(version):
            raise ValueError('publishing requires a v-prefixed release version tag')
        tagged_sha = subprocess.check_output(['git', 'rev-parse', '--verify', f'refs/tags/{tag}^{{commit}}'], text=True, encoding='utf-8').strip()
        if sha != tagged_sha:
            raise ValueError('checkout does not match the selected release tag')
        committed = VERSION_FILE.read_text(encoding='utf-8').strip()
        if committed != version:
            message = (f'{VERSION_FILE} at {tag} is {committed!r}, expected {version!r}; '
                       'commit the VERSION bump first, then tag that commit')
            if not getattr(args, 'allow_version_mismatch', False):
                raise ValueError(message)
            print(f'::warning::{message}')
    if not VERSION_RE.fullmatch(version):
        raise ValueError('invalid VERSION')
    VERSION_FILE.write_text(version + '\n')
    result = {'sha': sha, 'tag': tag, 'version': version,
              'prerelease': str('-' in version and not CUSTOM_STABLE_RE.fullmatch(version)).lower(),
              'owner_lower': os.environ.get('GITHUB_REPOSITORY_OWNER', '').lower(),
              'simple': str(args.simple).lower(), 'dry_run': str(args.dry_run).lower(),
              'date': datetime.now(timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ'),
              'matrix': json.dumps({'include': targets(args.simple)}, separators=(',', ':'))}
    with Path(os.environ['GITHUB_OUTPUT']).open('a') as output:
        for key, value in result.items():
            output.write(f'{key}={value}\n')


def generate_config(args):
    data = config(args.simple if args.mode == 'publish' else False)
    data['snapshot'] = {'version_template': '{{ .Env.RELEASE_VERSION }}'}
    data['dockers'] = []
    data['docker_manifests'] = []
    if CUSTOM_STABLE_RE.fullmatch(os.environ.get('RELEASE_VERSION', '')):
        data['release']['prerelease'] = False
    if args.mode == 'build':
        target = {'goos': args.goos, 'goarch': args.goarch}
        if target not in targets():
            raise ValueError('unsupported build target')
        for build in data['builds']:
            build['goos'], build['goarch'], build['ignore'] = [args.goos], [args.goarch], []
            build['ldflags'] = [re.sub(r'{{\s*\.Date\s*}}', '{{ .Env.RELEASE_DATE }}', flag)
                                for flag in build.get('ldflags', [])]
    else:
        # Artifacts are supplied through the OSS extra_files mechanism. No build
        # is repeated on the publishing runner, and release templates stay intact.
        data['before'] = {'hooks': []}
        data['builds'] = [{'id': 'sub2api', 'skip': True}]
        data['archives'] = []
        extra = [{'glob': 'release-input/sub2api_*.tar.gz'}, {'glob': 'release-input/sub2api_*.zip'}]
        if args.simple:
            data['checksum'] = {'disable': True}
        else:
            data['release']['extra_files'] = extra
            data['checksum'] = {'name_template': 'checksums.txt', 'algorithm': 'sha256', 'extra_files': extra}
    Path(args.output).write_text(yaml.safe_dump(data, sort_keys=False, allow_unicode=True), encoding='utf-8')


def collect(args):
    target = {'goos': args.goos, 'goarch': args.goarch}
    name = archive_name(args.version, target)
    source = Path('dist') / name
    checksums = {line.split()[1].lstrip('*'): line.split()[0] for line in Path('dist/checksums.txt').read_text(encoding='utf-8').splitlines()}
    digest = sha256(source)
    if checksums.get(name) != digest:
        raise ValueError('archive does not match the build checksum')
    verify_archive(source, target, args.version, args.sha)
    output = Path(args.output)
    output.mkdir(parents=True, exist_ok=True)
    shutil.copy2(source, output / name)
    manifest = {'sha': args.sha, 'version': args.version, 'target': target, 'archive': name, 'sha256': digest}
    (output / f"manifest-{args.goos}-{args.goarch}.json").write_text(json.dumps(manifest) + '\n')


def verify_workers(archive, version):
    # Custom revisions can ship enrolled workers before the upstream base advances.
    if CUSTOM_STABLE_RE.fullmatch(version):
        if custom_version('v' + version) <= LEGACY_CUSTOM_MAX:
            return
    elif tuple(map(int, version.split('-', 1)[0].split('.'))) < WORKER_BUNDLE_MIN_VERSION:
        return
    members = archive.getmembers()
    for filename in WORKER_FILES:
        entries = [member for member in members if member.name == 'deploy/lb-controller/' + filename]
        if len(entries) != 1 or not entries[0].isfile() or not 0 < entries[0].size <= 256 * 1024:
            raise ValueError('Linux archive is missing its enrolled worker runtime: ' + filename)


def release_source(sha, name):
    # Verification may be run from a different checkout than the selected tag.
    if not re.fullmatch(r'[0-9a-f]{40}', sha):
        raise ValueError('invalid release source commit')
    return subprocess.check_output(['git', 'cat-file', 'blob', f'{sha}:{name}'])


def requires_release_files(version):
    return bool(CUSTOM_STABLE_RE.fullmatch(version)) and custom_version('v' + version) > LEGACY_CUSTOM_MAX


def verify_release_files(archive, version, sha):
    if not requires_release_files(version):
        return
    zipped = isinstance(archive, zipfile.ZipFile)
    entries = [(entry.filename, entry) for entry in archive.infolist()] if zipped else [
        (entry.name, entry) for entry in archive.getmembers()]
    for name in RELEASE_FILES:
        # A second entry such as ./deploy/... would overwrite the checked file on extraction.
        matches = [(path, entry) for path, entry in entries
                   if posixpath.normpath(path.replace('\\', '/')).casefold() == name.casefold()]
        if len(matches) != 1 or matches[0][0] != name:
            raise ValueError(f'missing or ambiguous release file: {name}')
        _, entry = matches[0]
        if zipped:
            regular = not entry.is_dir() and stat.S_IFMT(entry.external_attr >> 16) in (0, stat.S_IFREG)
            size = entry.file_size
        else:
            regular, size = entry.isfile(), entry.size
        if not regular or not 0 < size <= 256 * 1024:
            raise ValueError(f'invalid release file: {name}')
        with archive.open(entry) if zipped else archive.extractfile(entry) as source:
            if source.read().replace(b'\r\n', b'\n') != release_source(sha, name).replace(b'\r\n', b'\n'):
                raise ValueError(f'release file does not match source commit: {name}')


def verify_archive(path, target, version, sha, *, historical_baseline=False):
    if path.stat().st_size > MAX_UPDATE_DOWNLOAD_BYTES:
        raise ValueError(f'archive exceeds online updater download limit: {path.name}')
    windows = target['goos'] == 'windows'
    with zipfile.ZipFile(path) if windows else tarfile.open(path, 'r:gz') as archive:
        if target['goos'] == 'linux' and not historical_baseline:
            verify_workers(archive, version)
        if windows:
            members = [item for item in archive.infolist() if item.filename in ('sub2api.exe', './sub2api.exe')]
            if len(members) != 1 or members[0].is_dir() or stat.S_ISLNK(members[0].external_attr >> 16):
                raise ValueError(f'archive must contain one regular sub2api binary: {path.name}')
            size = members[0].file_size
        else:
            size = tar_executable(archive).size
        if not 0 < size <= MAX_UPDATE_BINARY_BYTES:
            raise ValueError(f'binary is empty or exceeds online updater binary limit: {path.name}')
        if not historical_baseline:
            verify_release_files(archive, version, sha)


def verify(args, *, require_rollback=False, rehearsal_baseline=None):
    if require_rollback and not requires_release_files(args.version):
        raise ValueError('candidate bundle requires a release with a verified rollback SQL file')
    directory = Path(args.input)
    expected = set()
    digests = {}
    for target in targets(args.simple):
        name = archive_name(args.version, target)
        manifest_name = f"manifest-{target['goos']}-{target['goarch']}.json"
        expected.update((name, manifest_name))
        manifest = json.loads((directory / manifest_name).read_text(encoding='utf-8'))
        if manifest != {'sha': args.sha, 'version': args.version, 'target': target,
                        'archive': name, 'sha256': sha256(directory / name)}:
            raise ValueError(f'build provenance or checksum mismatch: {name}')
        pinned = None
        if rehearsal_baseline is not None and not require_rollback and args.simple:
            pinned = PUBLISHED_PRE_WORKER_BASELINES.get((args.version, args.sha))
            if pinned and (manifest['sha256'] != pinned or target != {'goos': 'linux', 'goarch': 'amd64'}
                           or rehearsal_baseline.get('build_type') != 'release'
                           or rehearsal_baseline.get('targets') != [target]
                           or (directory.parent / 'checksums.txt').read_text(encoding='utf-8') != f'{pinned}  {name}\n'):
                raise ValueError(f'published baseline identity or checksum mismatch: {name}')
        verify_archive(directory / name, target, args.version, args.sha, historical_baseline=pinned is not None)
        digests[name] = manifest['sha256']
    if {p.name for p in directory.iterdir()} != expected:
        raise ValueError('missing or unexpected release artifacts')
    return digests


def contexts(args):
    verify(args)
    for target in targets(args.simple):
        if target['goos'] != 'linux':
            continue
        dest = Path(args.output) / target['goarch']
        dest.mkdir(parents=True, exist_ok=True)
        with tarfile.open(Path(args.input) / archive_name(args.version, target), 'r:gz') as archive:
            with archive.extractfile(tar_executable(archive)) as source, (dest / 'sub2api').open('wb') as output:
                shutil.copyfileobj(source, output)
            for name in IMAGE_NOTICES:
                path = dest / name
                path.parent.mkdir(exist_ok=True)
                if requires_release_files(args.version):
                    with archive.extractfile(name) as source:
                        path.write_bytes(source.read())
                else:
                    shutil.copy2(name, path)
        (dest / 'sub2api').chmod(0o755)
        shutil.copy2('Dockerfile.goreleaser', dest / 'Dockerfile')
        (dest / 'deploy').mkdir(exist_ok=True)
        shutil.copy2('deploy/docker-entrypoint.sh', dest / 'deploy/docker-entrypoint.sh')
        shutil.copytree('backend/resources', dest / 'backend/resources', dirs_exist_ok=True)


def local_build(args):
    """Build the same release artifacts locally without starting GitHub CI."""
    if subprocess.check_output(['git', 'status', '--porcelain', '--untracked-files=all', '--', '.', ':!backend/internal/service/data'], text=True, encoding='utf-8').strip():
        raise ValueError('commit the verified source before building a release')
    version = getattr(args, 'version', None) or VERSION_FILE.read_text(encoding='utf-8').strip()
    if not CUSTOM_STABLE_RE.fullmatch(version):
        raise ValueError('local custom releases require VERSION X.Y.Z-ransub.N')
    sha = subprocess.check_output(['git', 'rev-parse', 'HEAD'], text=True, encoding='utf-8').strip()
    output = Path(args.output).resolve()
    inputs = output / 'input'
    inputs.mkdir(parents=True, exist_ok=True)
    if any(inputs.iterdir()):
        raise ValueError('release input directory is not empty; preserve or remove the previous artifacts explicitly')
    pnpm = shutil.which('pnpm.cmd') or shutil.which('pnpm')
    if not pnpm:
        raise ValueError('pnpm is required to build the matching embedded frontend')
    # The package build alias may include test hooks; release runners only build.
    subprocess.run([pnpm, 'exec', 'vue-tsc', '-b'], cwd='frontend', check=True)
    date = datetime.now(timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ')
    files = subprocess.check_output(['git', 'ls-files', 'LICENSE*', 'README*', 'THIRD_PARTY_NOTICES.md', 'deploy', 'backend/resources'], text=True, encoding='utf-8').splitlines()
    # Never embed an accumulated development dist or depend on deleting its files.
    # Go's build-only overlay hides old assets and maps only this Vite invocation's output.
    with tempfile.TemporaryDirectory(prefix='frontend-', dir=output) as work:
        work = Path(work)
        frontend = work / 'dist'
        subprocess.run([pnpm, 'exec', 'vite', 'build', '--config', 'vite.config.ts',
                        '--outDir', str(frontend), '--emptyOutDir'], cwd='frontend', check=True)
        if not (frontend / 'index.html').is_file():
            raise ValueError('frontend build did not produce index.html')
        dist = Path('backend/internal/web/dist').resolve()
        replacement = {str(file.resolve()): '' for file in dist.rglob('*') if file.is_file()}
        for file in frontend.rglob('*'):
            if file.is_file():
                replacement[str(dist / file.relative_to(frontend))] = str(file.resolve())
        overlay = work / 'overlay.json'
        overlay.write_text(json.dumps({'Replace': replacement}), encoding='utf-8')
        for target in targets(args.simple):
            binary = work / ('sub2api.exe' if target['goos'] == 'windows' else 'sub2api')
            env = dict(os.environ, CGO_ENABLED='0', GOOS=target['goos'], GOARCH=target['goarch'])
            flags = f'-s -w -X main.Version={version} -X main.Commit={sha} -X main.Date={date} -X main.BuildType=release'
            subprocess.run(['go', 'build', '-overlay', str(overlay), '-tags', 'embed', '-trimpath', '-ldflags', flags, '-o', str(binary), './cmd/server'], cwd='backend', env=env, check=True)
            if not 0 < binary.stat().st_size <= MAX_UPDATE_BINARY_BYTES:
                raise ValueError('build exceeds online updater binary limit; inspect embedded inputs')
            name = archive_name(version, target)
            archive = inputs / name
            if target['goos'] == 'windows':
                with zipfile.ZipFile(archive, 'w', zipfile.ZIP_DEFLATED) as dest:
                    dest.write(binary, 'sub2api.exe')
                    for file in files:
                        dest.write(file, file)
            else:
                with tarfile.open(archive, 'w:gz') as dest:
                    info = dest.gettarinfo(binary, 'sub2api')
                    info.mode = 0o755
                    with binary.open('rb') as source:
                        dest.addfile(info, source)
                    for file in files:
                        dest.add(file, file, recursive=False)
            manifest = {'sha': sha, 'version': version, 'target': target, 'archive': name, 'sha256': sha256(archive)}
            (inputs / f"manifest-{target['goos']}-{target['goarch']}.json").write_text(json.dumps(manifest) + '\n', encoding='utf-8')
            binary.unlink()
    verify(argparse.Namespace(input=str(inputs), version=version, sha=sha, simple=args.simple))
    checksums = ''.join(f'{sha256(file)}  {file.name}\n' for file in sorted(inputs.glob('sub2api_*')))
    (output / 'checksums.txt').write_text(checksums, encoding='utf-8')
    provenance = {'repository': 'a5116107/ransub2api', 'version': version, 'sha': sha, 'built_at': date,
                  'simple': args.simple, 'targets': targets(args.simple), 'upstream': 'ranxi2001/sub2api',
                  'build_type': 'release'}
    (output / 'release-manifest.json').write_text(json.dumps(provenance, indent=2) + '\n', encoding='utf-8')
    print(json.dumps(provenance))


def local_publish(args):
    """Publish verified local archives; CI and deployment are not invoked."""
    output = Path(args.input).resolve()
    manifest = json.loads((output / 'release-manifest.json').read_text(encoding='utf-8'))
    if manifest['repository'] != 'a5116107/ransub2api' or not CUSTOM_STABLE_RE.fullmatch(manifest['version']):
        raise ValueError('unexpected release repository or version')
    tag = 'v' + manifest['version']
    tagged = subprocess.check_output(['git', 'rev-parse', '--verify', f'refs/tags/{tag}^{{commit}}'], text=True, encoding='utf-8').strip()
    if tagged != manifest['sha']:
        raise ValueError('release tag does not identify the built source')
    remote_refs = subprocess.check_output(['git', 'ls-remote', 'origin', f'refs/tags/{tag}', f'refs/tags/{tag}^{{}}'], text=True, encoding='utf-8')
    refs = {line.split()[1]: line.split()[0] for line in remote_refs.splitlines()}
    if refs.get(f'refs/tags/{tag}^{{}}', refs.get(f'refs/tags/{tag}')) != tagged:
        raise ValueError('remote release tag does not identify the built source')
    verify(argparse.Namespace(input=str(output / 'input'), version=manifest['version'], sha=tagged, simple=manifest['simple']))
    checksums = ''.join(f'{sha256(file)}  {file.name}\n' for file in sorted((output / 'input').glob('sub2api_*')))
    if (output / 'checksums.txt').read_text(encoding='utf-8') != checksums:
        raise ValueError('release checksums do not match the verified archives')
    assets = sorted((output / 'input').iterdir()) + [output / 'checksums.txt', output / 'release-manifest.json']
    repo = manifest['repository']
    releases = github('GET', f'repos/{repo}/releases?per_page=100')
    draft = next((release for release in releases if release['tag_name'] == tag), None)
    if draft is not None and not draft['draft']:
        raise ValueError('selected release is already published; its assets must remain immutable')
    if draft is None:
        draft = github('POST', f'repos/{repo}/releases', {'tag_name': tag, 'name': f'RanSub2API {manifest["version"]}',
                       'body': Path(args.notes).read_text(encoding='utf-8'), 'draft': True, 'prerelease': False})
    release_id = draft['id']
    existing = {asset['name']: asset for asset in draft.get('assets', [])}
    for asset in assets:
        if asset.name in existing:
            uploaded = existing[asset.name]
            if uploaded.get('size') != asset.stat().st_size or uploaded.get('digest') != 'sha256:' + sha256(asset):
                if not getattr(args, 'automatic', False):
                    raise ValueError('existing draft asset has different content; draft retained')
                # Only an unpublished draft of this exact source may be repaired.
                github('DELETE', f'repos/{repo}/releases/assets/{uploaded["id"]}')
            else:
                continue
        github('POST', f'https://uploads.github.com/repos/{repo}/releases/{release_id}/assets?name={quote(asset.name)}', upload=asset)
    remote = github('GET', f'repos/{repo}/releases/{release_id}')
    by_name = {asset['name']: asset for asset in remote['assets']}
    for asset in assets:
        uploaded = by_name.get(asset.name, {})
        if uploaded.get('size') != asset.stat().st_size or uploaded.get('digest') != 'sha256:' + sha256(asset):
            raise ValueError('uploaded release asset verification failed; draft retained')
    if getattr(args, 'automatic', False):
        current_sha, current = automatic_source()
        if not current or current_sha != tagged:
            raise ValueError('production advanced during upload; draft retained')
        latest = github('GET', f'repos/{repo}/releases/latest')
        if custom_version(tag) <= custom_version(latest['tag_name']):
            raise ValueError('a newer stable release exists; draft retained')
    github('PATCH', f'repos/{repo}/releases/{release_id}', {'draft': False, 'prerelease': False, 'make_latest': 'true'})
    print(json.dumps({'repository': repo, 'tag': tag, 'sha': tagged, 'published': True}))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest='command', required=True)
    p = commands.add_parser('plan')
    p.add_argument('--ref', required=True)
    p.add_argument('--simple', action='store_true')
    p.add_argument('--dry-run', action='store_true')
    p.add_argument('--allow-version-mismatch', action='store_true')
    p.set_defaults(run=plan)
    p = commands.add_parser('config')
    p.add_argument('mode', choices=['build', 'publish'])
    p.add_argument('--goos')
    p.add_argument('--goarch')
    p.add_argument('--simple', action='store_true')
    p.add_argument('--output', required=True)
    p.set_defaults(run=generate_config)
    p = commands.add_parser('collect')
    for arg in ('version', 'sha', 'goos', 'goarch', 'output'):
        p.add_argument('--' + arg, required=True)
    p.set_defaults(run=collect)
    for command, handler in [('verify', verify), ('contexts', contexts)]:
        p = commands.add_parser(command)
        for arg in ('version', 'sha', 'input'):
            p.add_argument('--' + arg, required=True)
        p.add_argument('--simple', action='store_true')
        if command == 'contexts':
            p.add_argument('--output', required=True)
        p.set_defaults(run=handler)
    p = commands.add_parser('local-build')
    p.add_argument('--output', required=True)
    p.add_argument('--version', help='custom stable version selected for automatic publication')
    p.add_argument('--simple', action='store_true', help='build the Linux amd64 archive only')
    p.set_defaults(run=local_build)
    p = commands.add_parser('local-publish')
    p.add_argument('--input', required=True)
    p.add_argument('--notes', required=True)
    p.set_defaults(run=local_publish)
    p = commands.add_parser('automatic-plan')
    p.set_defaults(run=automatic_plan)
    p = commands.add_parser('automatic-publish')
    p.add_argument('--input', required=True)
    p.set_defaults(run=automatic_publish)
    p = commands.add_parser('local-rehearse')
    p.add_argument('--candidate', required=True, help='Verified local-build directory, or a development binary')
    for arg in ('baseline', 'candidate-sha', 'scratch', 'output'):
        p.add_argument('--' + arg, required=True)
    p.add_argument('--overlap-config', action='store_true', help='Also verify concurrent old/new control-plane writes; does not authorize mixed traffic')
    p.add_argument('--overlap-requests', action='store_true', help='Also verify two-version Responses HTTP/native WebSocket shared-key capacity, cancellation, WS continuation and actual-turn settlement using an isolated upstream')
    p.add_argument('--runtime-image', default='python:3.11-slim')
    p.add_argument('--postgres-image', default='postgres:17-alpine')
    p.add_argument('--redis-image', default='redis:7-alpine')
    p.add_argument('--l1-peer', choices=('baseline', 'candidate'), default='baseline')
    p.add_argument('--announcement-rollback', action='store_true',
                   help='Check targeted header announcements and read state across migration 433 and rollback')
    p.add_argument('--admin-restart', action='store_true',
                   help='Verify standalone admin restart and state retention after re-upgrade')
    p.add_argument('--app-rollback', action='store_true',
                   help='With --overlap-requests, check application consent, revocation and binding retirement across rollback')
    p.add_argument('--video-recovery', action='store_true',
                   help='With --l1-peer candidate, verify an unsent video refund across worker restart without media calls')
    p.add_argument('--mixed-v2255-history', nargs='?', const=True, metavar='STANDARD_RESULT',
                   help='Reproduce the 524-entry .9 history; for a bundle, supply its standard rehearsal JSON')
    p.add_argument('--snapshot-until', metavar='YYYY-MM-DDTHH:MM:SSZ',
                   type=lambda value: datetime.strptime(value, '%Y-%m-%dT%H:%M:%SZ').replace(tzinfo=timezone.utc),
                   help='With --overlap-requests, check admin and personal usage windows on both candidate starts')
    p.set_defaults(run=lambda args: local_rehearse(args, verify, sha256))
    p = commands.add_parser('local-tool-smoke', help='Explicit paid two-turn tool check; reads api_key JSON from stdin')
    p.add_argument('--base-url', required=True)
    p.add_argument('--model', required=True)
    p.add_argument('--proxy')
    p.add_argument('--output', required=True)
    from openai_tool_roundtrip import local_tool_smoke
    p.set_defaults(run=local_tool_smoke)
    args = parser.parse_args()
    args.run(args)


if __name__ == '__main__':
    main()
