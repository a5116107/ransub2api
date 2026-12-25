import argparse
import hashlib
import importlib.util
import io
import json
import os
from pathlib import Path
import shutil
import stat
import subprocess
import sys
import tarfile
import tempfile
import unittest
import zipfile
from unittest.mock import patch

import yaml

import release_rehearsal as rehearsal

ROOT = Path(__file__).resolve().parents[2]
CUSTOM_FILES = {'deploy/check-v2255-rollback.sql': b'SELECT 1;\n', 'THIRD_PARTY_NOTICES.md': b'Notice\n',
                'LICENSES/BEpusdt-GPL-3.0.txt': b'License\n'}
spec = importlib.util.spec_from_file_location('release_matrix', Path(__file__).with_name('release_matrix.py'))
release = importlib.util.module_from_spec(spec)
spec.loader.exec_module(release)


class ReleaseMatrixTest(unittest.TestCase):
    def run_bash(self, script, *args, check=True, **env):
        bash = 'bash'
        if os.name == 'nt':
            # The Windows system bash launches WSL, which has a separate filesystem and environment.
            git = shutil.which('git')
            self.assertIsNotNone(git, 'Git for Windows is required for the shell fixtures')
            bash = Path(git).resolve().parents[1] / 'bin' / 'bash.exe'
            self.assertTrue(bash.is_file(), f'Git Bash missing at {bash}')
        process_env = dict(os.environ, BASH_ENV='')
        process_env.pop('PUBLISH_LATEST', None)
        process_env.update(env)
        result = subprocess.run([bash, '--noprofile', '--norc', '-s', '--', *args],
                                input=script.encode('utf-8'), capture_output=True, env=process_env)
        if check:
            self.assertEqual(result.returncode, 0, result.stderr.decode('utf-8', errors='replace'))
        return result

    def image_commands(self, version, *, simple, repository='ExampleOwner/sub2api',
                       dry_run=False, hub='skip', **options):
        script = (ROOT / '.github/release-tools/release-images.sh').read_text(encoding='utf-8')
        result = self.run_bash('docker() { printf "%s\\n" "$*"; }\n' + script,
                               RUNNER_TEMP=self.temp.name, RELEASE_VERSION=version, RELEASE_SHA='a' * 40,
                               GITHUB_REPOSITORY=repository, DRY_RUN=str(dry_run).lower(),
                               SIMPLE_RELEASE=str(simple).lower(), DOCKERHUB_USERNAME=hub,
                               **options)
        return result.stdout.decode('utf-8')

    def test_custom_stable_image_publishes_revision_and_latest(self):
        log = self.image_commands('2.19.2-ransub.1', simple=True, repository=release.CUSTOM_REPOSITORY)
        self.assertIn('ghcr.io/a5116107/ransub2api:2.19.2-ransub.1', log)
        self.assertIn('ghcr.io/a5116107/ransub2api:latest', log)

    def test_automatic_image_is_not_latest_before_release_publication(self):
        log = self.image_commands('9.8.7-ransub.3', simple=True, repository=release.CUSTOM_REPOSITORY,
                                  PUBLISH_LATEST='false')
        self.assertIn('--push', log)
        self.assertIn(':9.8.7-ransub.3', log)
        self.assertNotIn(':latest', log)

    def test_production_release_is_automatic_and_prebuilt_mode_stays_manual(self):
        workflow = yaml.safe_load((ROOT / '.github/workflows/release.yml').read_text(encoding='utf-8'))
        trigger = workflow.get('on', workflow.get(True))
        self.assertEqual(set(trigger), {'workflow_dispatch', 'push', 'schedule'})
        self.assertEqual(trigger['push']['branches'], ['production'])
        self.assertNotIn('tags', trigger['push'])
        self.assertEqual(trigger['schedule'], [{'cron': '*/15 * * * *'}])
        self.assertFalse(workflow['concurrency']['cancel-in-progress'])
        automatic = workflow['jobs']['publish-production']
        self.assertIn("github.event_name != 'workflow_dispatch'", automatic['if'])
        self.assertIn("github.repository == 'a5116107/ransub2api'", automatic['if'])
        self.assertIn("github.event_name == 'workflow_dispatch'", workflow['jobs']['prepare']['if'])
        steps = automatic['steps']
        commands = '\n'.join(step.get('run', '') for step in steps)
        self.assertNotRegex(commands, r'go test|pytest|unittest|pnpm (test|lint)|ssh |systemctl|compose up')
        image = next(i for i, step in enumerate(steps) if step.get('name') == 'Publish verified production runtime image')
        archive = next(i for i, step in enumerate(steps) if step.get('name') == 'Publish checksummed archives as latest custom stable release')
        latest = next(i for i, step in enumerate(steps) if step.get('name') == 'Promote the published stable image')
        self.assertEqual(steps[image]['env']['PUBLISH_LATEST'], 'false')
        self.assertLess(image, archive)
        self.assertLess(archive, latest)
        identity = next(step for step in steps if step.get('name') == 'Verify packaged executable build identity')
        self.assertIn('-version 2>&1', identity['run'])
        self.assertIn('"$RELEASE_SHA"', identity['run'])
        self.assertIn('prebuilt_only', trigger['workflow_dispatch']['inputs'])
        self.assertIn('prebuilt_only != true', workflow['jobs']['prepare']['if'])
        steps = workflow['jobs']['publish-prebuilt-image']['steps']
        self.assertFalse(any('go build' in step.get('run', '') or 'pnpm' in step.get('run', '') for step in steps))

    def test_custom_stable_version_is_not_hidden_as_prerelease(self):
        self.assertTrue(release.CUSTOM_STABLE_RE.fullmatch('2.19.2-ransub.1'))
        self.assertFalse(release.CUSTOM_STABLE_RE.fullmatch('2.19.2-beta.1'))
        with patch.dict(os.environ, {'RELEASE_VERSION': '2.19.2-ransub.1'}):
            release.generate_config(argparse.Namespace(mode='publish', simple=False, output='publisher.yaml'))
        self.assertIs(yaml.safe_load(Path('publisher.yaml').read_text(encoding='utf-8'))['release']['prerelease'], False)

    def test_local_release_rejects_uncommitted_source_before_build(self):
        with patch.object(subprocess, 'check_output', return_value=' M source.go\n'), patch.object(subprocess, 'run') as run:
            with self.assertRaisesRegex(ValueError, 'commit the verified source'):
                release.local_build(argparse.Namespace(output='release', simple=True))
            run.assert_not_called()

    def test_local_build_uses_selected_version_and_bypasses_package_test_hooks(self):
        sources = self.fixture_release_sources()
        def build(command, **kwargs):
            if command[:4] == ['pnpm', 'exec', 'vite', 'build']:
                frontend = Path(command[command.index('--outDir') + 1])
                frontend.mkdir()
                (frontend / 'index.html').write_text('current frontend')
            if command[:2] == ['go', 'build']:
                Path(command[command.index('-o') + 1]).write_bytes(b'fixture binary')
            return subprocess.CompletedProcess(command, 0)

        with patch.object(subprocess, 'check_output', side_effect=['', 'a' * 40, sources]) as git, \
                patch.object(shutil, 'which', return_value='pnpm'), \
                patch.object(subprocess, 'run', side_effect=build) as command:
            release.local_build(argparse.Namespace(output='build', simple=True, version='9.8.7-ransub.3'))
        self.assertIn('THIRD_PARTY_NOTICES.md', git.call_args_list[-1].args[0])
        commands = [call.args[0] for call in command.call_args_list]
        self.assertEqual(commands[0], ['pnpm', 'exec', 'vue-tsc', '-b'])
        self.assertEqual(commands[1][:6], ['pnpm', 'exec', 'vite', 'build', '--config', 'vite.config.ts'])
        self.assertIn('--emptyOutDir', commands[1])
        self.assertIn('main.Version=9.8.7-ransub.3', commands[2][commands[2].index('-ldflags') + 1])
        release.verify(argparse.Namespace(input='build/input', version='9.8.7-ransub.3', sha='a' * 40, simple=True))

    def test_local_build_embeds_only_fresh_frontend_without_deleting_old_outputs(self):
        sources = self.fixture_release_sources()
        dist = Path('backend/internal/web/dist').resolve()
        dist.mkdir(parents=True)
        obsolete = dist / 'obsolete.js'
        obsolete.write_text('protected historical output')
        observed = {}

        def build(command, **kwargs):
            if command[:4] == ['pnpm', 'exec', 'vite', 'build']:
                fresh = Path(command[command.index('--outDir') + 1])
                fresh.mkdir()
                (fresh / 'index.html').write_text('new entry')
                (fresh / 'current.js').write_text('new code')
                observed['fresh'] = fresh
            if command[:2] == ['go', 'build']:
                overlay = Path(command[command.index('-overlay') + 1])
                replacement = json.loads(overlay.read_text())['Replace']
                self.assertEqual(replacement[str(obsolete)], '')
                self.assertEqual(Path(replacement[str(dist / 'current.js')]).read_text(), 'new code')
                self.assertEqual(Path(replacement[str(dist / 'index.html')]).read_text(), 'new entry')
                observed['overlay'] = overlay
                Path(command[command.index('-o') + 1]).write_bytes(b'fixture binary')
            return subprocess.CompletedProcess(command, 0)

        with patch.object(subprocess, 'check_output', side_effect=['', 'a' * 40, sources]), \
                patch.object(shutil, 'which', return_value='pnpm'), \
                patch.object(subprocess, 'run', side_effect=build):
            release.local_build(argparse.Namespace(output='build', simple=True, version='9.8.7-ransub.3'))
        self.assertEqual(obsolete.read_text(), 'protected historical output')
        self.assertFalse(observed['fresh'].exists())
        self.assertFalse(observed['overlay'].exists())

    def test_verify_enforces_online_updater_binary_limit_for_every_target(self):
        args = self.fixture_artifacts()
        with patch.object(release, 'MAX_UPDATE_BINARY_BYTES', 7, create=True):
            release.verify(args)
        for target in release.targets(False):
            selected_dir = Path(f"verify-{target['goos']}-{target['goarch']}")
            selected_dir.mkdir()
            for name in (release.archive_name(args.version, target), f"manifest-{target['goos']}-{target['goarch']}.json"):
                shutil.copy2(Path(args.input) / name, selected_dir / name)
            with self.subTest(target=target), \
                    patch.object(release, 'targets', return_value=[target]), \
                    patch.object(release, 'MAX_UPDATE_BINARY_BYTES', 6, create=True):
                with self.assertRaisesRegex(ValueError, 'online updater binary limit'):
                    release.verify(argparse.Namespace(**{**vars(args), 'input': str(selected_dir)}))

    def test_verify_rejects_archive_larger_than_online_download_limit(self):
        args = self.fixture_artifacts(True)
        with patch.object(release, 'MAX_UPDATE_DOWNLOAD_BYTES', 1, create=True):
            with self.assertRaisesRegex(ValueError, 'online updater download limit'):
                release.verify(args)

    def test_verify_rejects_empty_duplicate_linked_or_missing_executable(self):
        args = self.fixture_artifacts()
        for target in release.targets(False):
            for kind in ('empty', 'duplicate', 'linked', 'missing'):
                with self.subTest(target=target, kind=kind):
                    directory = Path(f"invalid-{target['goos']}-{target['goarch']}-{kind}")
                    directory.mkdir()
                    name = release.archive_name(args.version, target)
                    archive_path = directory / name
                    if target['goos'] == 'windows':
                        with zipfile.ZipFile(archive_path, 'w') as archive:
                            entry = zipfile.ZipInfo('sub2api.exe' if kind != 'missing' else 'other')
                            entry.create_system = 3
                            entry.external_attr = (stat.S_IFLNK | 0o777) << 16 if kind == 'linked' else (stat.S_IFREG | 0o755) << 16
                            archive.writestr(entry, b'' if kind == 'empty' else b'fixture')
                            if kind == 'duplicate':
                                archive.writestr('./sub2api.exe', b'fixture')
                    else:
                        with tarfile.open(archive_path, 'w:gz') as archive:
                            entry = tarfile.TarInfo('sub2api' if kind != 'missing' else 'other')
                            entry.size = 0 if kind == 'empty' else 7
                            if kind == 'linked':
                                entry.type, entry.linkname, entry.size = tarfile.SYMTYPE, 'other', 0
                            archive.addfile(entry, io.BytesIO(b'fixture'))
                            if kind == 'duplicate':
                                duplicate = tarfile.TarInfo('./sub2api')
                                duplicate.size = 7
                                archive.addfile(duplicate, io.BytesIO(b'fixture'))
                    manifest = {'sha': args.sha, 'version': args.version, 'target': target, 'archive': name, 'sha256': release.sha256(archive_path)}
                    (directory / f"manifest-{target['goos']}-{target['goarch']}.json").write_text(json.dumps(manifest))
                    with patch.object(release, 'targets', return_value=[target]), self.assertRaises(ValueError):
                        release.verify(argparse.Namespace(**{**vars(args), 'input': str(directory)}))

    def test_tar_verification_rejects_other_updater_executables(self):
        target = release.targets(True)[0]
        for extra in ('nested/sub2api', 'sub2api.exe', 'nested/sub2api.exe', './a/../sub2api'):
            with self.subTest(extra=extra):
                archive = Path('linux.tar.gz')
                with tarfile.open(archive, 'w:gz') as out:
                    for name in (extra, 'sub2api'):
                        entry = tarfile.TarInfo(name)
                        entry.size = 1
                        out.addfile(entry, io.BytesIO(b'x'))
                with self.assertRaisesRegex(ValueError, 'one regular sub2api'):
                    release.verify_archive(archive, target, '2.25.5-ransub.9', 'a' * 40)

    def test_tar_verification_ignores_an_unrelated_directory_named_like_the_binary(self):
        archive = Path('linux.tar.gz')
        with tarfile.open(archive, 'w:gz') as out:
            directory = tarfile.TarInfo('docs/sub2api/')
            directory.type = tarfile.DIRTYPE
            out.addfile(directory)
            entry = tarfile.TarInfo('sub2api')
            entry.size = 1
            out.addfile(entry, io.BytesIO(b'x'))
        release.verify_archive(archive, release.targets(True)[0], '2.25.5-ransub.9', 'a' * 40)

    def test_local_build_releases_fresh_frontend_after_compiler_failure(self):
        observed = {}

        def build(command, **kwargs):
            if command[:4] == ['pnpm', 'exec', 'vite', 'build']:
                fresh = Path(command[command.index('--outDir') + 1])
                fresh.mkdir()
                (fresh / 'index.html').write_text('new entry')
                observed['fresh'] = fresh
            if command[:2] == ['go', 'build']:
                raise subprocess.CalledProcessError(1, command)
            return subprocess.CompletedProcess(command, 0)

        with patch.object(subprocess, 'check_output', side_effect=['', 'a' * 40, '']), \
                patch.object(shutil, 'which', return_value='pnpm'), \
                patch.object(subprocess, 'run', side_effect=build):
            with self.assertRaises(subprocess.CalledProcessError):
                release.local_build(argparse.Namespace(output='build', simple=True, version='9.8.7-ransub.3'))
        self.assertFalse(observed['fresh'].exists())
        self.assertEqual(list(Path('build/input').iterdir()), [])

    def test_local_publication_rejects_wrong_repository_before_upload(self):
        Path('release').mkdir()
        Path('release/release-manifest.json').write_text(json.dumps({'repository': 'ranxi2001/sub2api', 'version': '2.19.2-ransub.1'}))
        with patch.object(subprocess, 'run') as run:
            with self.assertRaisesRegex(ValueError, 'unexpected release repository'):
                release.local_publish(argparse.Namespace(input='release', notes='notes.md'))
            run.assert_not_called()

    def setUp(self):
        self.previous = Path.cwd()
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        os.chdir(self.temp.name)
        self.addCleanup(os.chdir, self.previous)
        for name in ('.goreleaser.yaml', '.goreleaser.simple.yaml'):
            shutil.copyfile(ROOT / name, name)
        Path('backend/cmd/server').mkdir(parents=True)
        release.VERSION_FILE.write_text('9.8.7\n')

    def fixture_release_sources(self):
        self.enterContext(patch.object(release, 'release_source', side_effect=lambda sha, name: CUSTOM_FILES[name]))
        files = list(CUSTOM_FILES)
        for name, data in CUSTOM_FILES.items():
            Path(name).parent.mkdir(exist_ok=True)
            Path(name).write_bytes(data)
        for name in release.WORKER_FILES:
            path = Path('deploy/lb-controller') / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text('# fixture worker\n')
            files.append(path.as_posix())
        return '\n'.join(files)

    def fixture_artifacts(self, simple=False, version='9.8.7', worker_runtime=True):
        required = release.CUSTOM_STABLE_RE.fullmatch(version) and worker_runtime
        if required:
            self.enterContext(patch.object(release, 'release_source', side_effect=lambda sha, name: CUSTOM_FILES[name]))
        directory = Path('release-input')
        directory.mkdir()
        for target in release.targets(simple):
            name = release.archive_name(version, target)
            archive = directory / name
            if target['goos'] != 'windows':
                with tarfile.open(archive, 'w:gz') as out:
                    info = tarfile.TarInfo('sub2api')
                    info.size = 7
                    info.mode = 0o755
                    out.addfile(info, io.BytesIO(b'fixture'))
                    if required:
                        for filename, data in CUSTOM_FILES.items():
                            entry = tarfile.TarInfo(filename)
                            entry.size = len(data)
                            out.addfile(entry, io.BytesIO(data))
                    if target['goos'] == 'linux' and worker_runtime:
                        for worker in release.WORKER_FILES:
                            entry = tarfile.TarInfo('deploy/lb-controller/'+worker)
                            entry.size = 4
                            out.addfile(entry, io.BytesIO(b'pass'))
            else:
                with zipfile.ZipFile(archive, 'w') as out:
                    out.writestr('sub2api.exe', b'fixture')
                    if required:
                        for filename, data in CUSTOM_FILES.items():
                            out.writestr(filename, data)
            metadata = {'version': version, 'sha': 'a' * 40, 'target': target,
                        'archive': name, 'sha256': release.sha256(archive)}
            (directory / f"manifest-{target['goos']}-{target['goarch']}.json").write_text(json.dumps(metadata))
        return argparse.Namespace(input='release-input', version=version, sha='a' * 40, simple=simple, output='contexts')

    def production_history(self, changed=True):
        for command in (['init', '-q', '--initial-branch=production'],
                        ['config', 'user.name', 'Fixture'], ['config', 'user.email', 'fixture@example.invalid'],
                        ['add', '.'], ['commit', '-qm', 'Published source'],
                        ['tag', 'v9.8.7-ransub.2']):
            subprocess.run(['git', *command], check=True)
        Path('docs').mkdir()
        Path('docs/notes.md').write_text('Documentation change\n')
        if changed:
            Path('application.go').write_text('package fixture\n')
        subprocess.run(['git', 'add', '.'], check=True)
        subprocess.run(['git', 'commit', '-qm', 'Candidate source'], check=True)

    def automatic_plan(self):
        with patch.dict(os.environ, {'GITHUB_OUTPUT': 'outputs'}), \
                patch.object(release, 'automatic_source', return_value=('a' * 40, True)), \
                patch.object(release, 'github', return_value={'tag_name': 'v9.8.7-ransub.2'}):
            release.automatic_plan(argparse.Namespace())
        return dict(line.split('=', 1) for line in Path('outputs').read_text().splitlines())

    def test_automatic_plan_uses_real_source_diff_and_increments_revision(self):
        self.production_history()
        result = self.automatic_plan()
        self.assertEqual(result['publish'], 'true')
        self.assertEqual(result['tag'], 'v9.8.7-ransub.3')
        self.assertEqual(result['sha'], 'a' * 40)

    def test_automatic_plan_skips_documentation_only_changes(self):
        self.production_history(changed=False)
        result = self.automatic_plan()
        self.assertEqual(result['publish'], 'false')
        self.assertEqual(result['image_tag'], 'v9.8.7-ransub.2')

    def test_automatic_plan_skips_go_test_only_changes(self):
        self.production_history(changed=False)
        source = Path('backend/internal/handler/fixture_test.go')
        source.parent.mkdir(parents=True)
        source.write_text('package handler\n')
        subprocess.run(['git', 'add', '.'], check=True)
        subprocess.run(['git', 'commit', '-qm', 'Repair test lifecycle'], check=True)
        self.assertEqual(self.automatic_plan()['publish'], 'false')

    def test_automatic_plan_ignores_only_the_mixed_journal_fixture(self):
        self.production_history(changed=False)
        fixture = Path('backend/internal/repository/testdata/v2255_mixed_history.sql')
        fixture.parent.mkdir(parents=True)
        for source, publish in ((fixture, 'false'), (fixture.with_name('other.sql'), 'true')):
            source.write_text('SELECT 1;\n')
            subprocess.run(['git', 'add', source], check=True)
            subprocess.run(['git', 'commit', '-qm', 'Add SQL file'], check=True)
            self.assertEqual(self.automatic_plan()['publish'], publish)

    def test_automatic_plan_publishes_runtime_changes_alongside_go_tests(self):
        self.production_history(changed=False)
        source = Path('backend/internal/handler/fixture_test.go')
        source.parent.mkdir(parents=True)
        source.write_text('package handler\n')
        source.with_name('runtime.go').write_text('package handler\n')
        subprocess.run(['git', 'add', '.'], check=True)
        subprocess.run(['git', 'commit', '-qm', 'Change runtime and its tests'], check=True)
        self.assertEqual(self.automatic_plan()['publish'], 'true')

    def test_automatic_plan_keeps_embedded_and_dependency_changes(self):
        self.production_history(changed=False)
        for name in ('backend/internal/service/fixture_test.go.json', 'backend/migrations/999_fixture.sql',
                     'backend/go.sum', 'backend/resources/fixture.json'):
            with self.subTest(path=name):
                source = Path(name)
                source.parent.mkdir(parents=True, exist_ok=True)
                source.write_text('runtime input\n')
                subprocess.run(['git', 'add', '.'], check=True)
                subprocess.run(['git', 'commit', '-qm', 'Change application input'], check=True)
                self.assertEqual(self.automatic_plan()['publish'], 'true')
                Path('outputs').unlink()
                source.unlink()
                subprocess.run(['git', 'add', '.'], check=True)
                subprocess.run(['git', 'commit', '-qm', 'Restore application input'], check=True)

    def test_automatic_plan_reuses_unpublished_tag_at_exact_source(self):
        self.production_history()
        subprocess.run(['git', 'tag', 'v9.8.7-ransub.3'], check=True)
        self.assertEqual(self.automatic_plan()['tag'], 'v9.8.7-ransub.3')

    def test_automatic_plan_ignores_stale_revision_on_new_source(self):
        self.production_history()
        subprocess.run(['git', 'tag', 'v9.8.7-ransub.1'], check=True)
        self.assertEqual(self.automatic_plan()['tag'], 'v9.8.7-ransub.3')

    def test_automatic_plan_does_not_reuse_tag_at_other_source(self):
        self.production_history()
        subprocess.run(['git', 'tag', 'v9.8.7-ransub.3', 'HEAD^'], check=True)
        self.assertEqual(self.automatic_plan()['tag'], 'v9.8.7-ransub.4')

    def test_automatic_plan_preserves_new_upstream_version(self):
        self.production_history()
        release.VERSION_FILE.write_text('9.8.8\n')
        self.assertEqual(self.automatic_plan()['tag'], 'v9.8.8-ransub.1')

    def test_automatic_plan_rejects_downgrade_and_prerelease_source(self):
        self.production_history()
        for version in ('9.8.6', '9.8.8-rc.1'):
            with self.subTest(version=version):
                release.VERSION_FILE.write_text(version + '\n')
                with self.assertRaises(ValueError):
                    self.automatic_plan()

    def test_automatic_source_rejects_fork_and_feature_branch_before_git(self):
        for repo, ref in (('other/fork', 'refs/heads/production'),
                          (release.CUSTOM_REPOSITORY, 'refs/heads/feature'),
                          (release.CUSTOM_REPOSITORY, 'refs/tags/v9.8.7-ransub.3')):
            with self.subTest(repo=repo, ref=ref), \
                    patch.dict(os.environ, {'GITHUB_REPOSITORY': repo, 'GITHUB_REF': ref}), \
                    patch.object(subprocess, 'check_output') as command:
                with self.assertRaisesRegex(ValueError, 'owner production branch'):
                    release.automatic_source()
                command.assert_not_called()

    def test_automatic_source_detects_advanced_production(self):
        with patch.dict(os.environ, {'GITHUB_REPOSITORY': release.CUSTOM_REPOSITORY, 'GITHUB_REF': 'refs/heads/production'}), \
                patch.object(subprocess, 'check_output', side_effect=['a' * 40, 'b' * 40 + '\trefs/heads/production\n']):
            self.assertEqual(release.automatic_source(), ('a' * 40, False))

    def test_automatic_plan_skips_stale_job_without_reading_releases(self):
        with patch.dict(os.environ, {'GITHUB_OUTPUT': 'outputs'}), \
                patch.object(release, 'automatic_source', return_value=('a' * 40, False)), \
                patch.object(release, 'github') as api:
            release.automatic_plan(argparse.Namespace())
            api.assert_not_called()
        self.assertIn('publish=false', Path('outputs').read_text())

    def publication_fixture(self):
        built = self.fixture_artifacts(True, '9.8.7-ransub.3')
        output = Path('release')
        output.mkdir()
        shutil.move(built.input, output / 'input')
        manifest = {'repository': release.CUSTOM_REPOSITORY, 'version': built.version,
                    'sha': built.sha, 'simple': True}
        (output / 'release-manifest.json').write_text(json.dumps(manifest))
        checksums = ''.join(f'{release.sha256(file)}  {file.name}\n' for file in sorted((output / 'input').glob('sub2api_*')))
        (output / 'checksums.txt').write_text(checksums)
        Path('notes.md').write_text('Fixture release\n')
        return argparse.Namespace(input=str(output), notes='notes.md', automatic=True)

    def rehearsal_bundles(self, version='2.25.5-ransub.9', sha='6a1a140fa5955af33152b49bc23098a821eeae2d'):
        self.publication_fixture()
        manifest = Path('release/release-manifest.json')
        manifest.write_text(json.dumps({**json.loads(manifest.read_text()), 'targets': release.targets(True),
                                        'build_type': 'release'}))
        old = self.fixture_artifacts(True, version, worker_runtime=False)
        Path('old').mkdir()
        Path(old.input).rename('old/input')
        manifest = Path('old/input/manifest-linux-amd64.json')
        data = json.loads(manifest.read_text())
        data['sha'] = sha
        manifest.write_text(json.dumps(data))
        Path('old/release-manifest.json').write_text(json.dumps(dict(repository=release.CUSTOM_REPOSITORY,
            version=old.version, simple=True, sha=data['sha'])))
        self.enterContext(patch.object(rehearsal.Rehearsal, 'preflight'))
        self.enterContext(patch.object(rehearsal.Rehearsal, 'version', autospec=True,
            side_effect=lambda run, binary: f"Sub2API {old.version} (commit: {data['sha']}, built: now)"
            if binary == run.baseline else
            'Sub2API 9.8.7-ransub.3 (commit: ' + 'a' * 40 + ', built: now)'))
        return argparse.Namespace(candidate='release', candidate_sha='a' * 40, baseline='old', scratch='scratch',
                                  output='standard.json', mixed_v2255_history=False)

    def check_both_histories(self, args):
        def exercise(run):
            self.assertEqual(run.candidate.read_bytes(), b'fixture')
            with patch.object(run, 'sql', return_value='[]') as sql:
                run.require_drained()
                sql.assert_called_once_with('SELECT 1;\n')
            for stage in ('baseline', 'candidate', 'rollback', 'candidate_again'):
                origin = 'baseline' if stage in ('baseline', 'rollback') else 'candidate'
                run.result['stages'].append(dict(stage=stage, health=True, login=True, fixture_onboarding=True,
                                                 loaded_sha256=run.result[origin + '_binary_sha256']))
            run.result['cleanup'].append(dict(kind='network', removed=True))
            count = 524 if args.mixed_v2255_history else 520
            run.result.update(passed=True, before_migrations=count, after_migrations=count + 39,
                              old_checksums_preserved=True, rollback_read_write=True, reupgrade_idempotent=True)
        with patch.object(rehearsal.Rehearsal, 'exercise', exercise):
            release.local_rehearse(args, release.verify, release.sha256)
            standard = Path(args.output)
            result = json.loads(standard.read_text())
            self.assertEqual(result['candidate_archive_sha256'], release.sha256(next(Path('release/input').glob('*.tar.gz'))))
            self.assertEqual(result['candidate_binary_sha256'], hashlib.sha256(b'fixture').hexdigest())
            self.assertEqual(result['rollback_sql_sha256'], hashlib.sha256(b'SELECT 1;\n').hexdigest())
            args.mixed_v2255_history, args.output = str(standard), 'mixed.json'
            release.local_rehearse(args, release.verify, release.sha256)
            self.assertEqual(json.loads(Path(args.output).read_text())['standard_result_sha256'], release.sha256(standard))
        self.assertFalse(any(Path(args.scratch).iterdir()))
        return result

    def test_rehearsal_uses_verified_archive_and_sql_and_binds_both_histories(self):
        args = self.rehearsal_bundles()
        result = self.check_both_histories(args)
        cases = {key: {k: v for k, v in result.items() if k != key} for key in (
            'candidate_archive_sha256', 'candidate_binary_sha256', 'rollback_sql_sha256', 'baseline_archive_sha256',
            'baseline_binary_sha256', 'source', 'passed', 'before_migrations', 'old_checksums_preserved',
            'rollback_read_write', 'reupgrade_idempotent', 'stages', 'cleanup', 'after_migrations')}
        cases['not_clean'] = {**result, 'cleanup': [{'kind': 'network', 'removed': False}]}
        cases['no_cleanup'] = {**result, 'cleanup': []}
        cases['repacked'] = {**result, 'candidate_archive_sha256': 'c' * 64}
        cases['mixed'] = {**result, 'mixed_history_sha256': 'd' * 64}
        for idx, stage in enumerate(result['stages']):
            stages = result['stages'].copy()
            stages[idx] = {**stage, 'loaded_sha256': 'f' * 64}
            cases[stage['stage']] = {**result, 'stages': stages}
        for key, invalid in cases.items():
            with self.subTest(key=key), patch.object(rehearsal.Rehearsal, 'version') as version:
                args.output = 'reject-' + key + '.json'
                Path('different.json').write_text(json.dumps(invalid))
                args.mixed_v2255_history = 'different.json'
                with self.assertRaisesRegex(RuntimeError, 'standard|rehearsal failed'):
                    release.local_rehearse(args, release.verify, release.sha256)
                version.assert_not_called()
                self.assertIn('standard result', json.loads(Path(args.output).read_text())['error'])
                self.assertFalse(any(Path(args.scratch).iterdir()))

    def test_rehearsal_requires_each_funding_and_cache_check_from_both_histories(self):
        self.enterContext(patch.dict(CUSTOM_FILES, {rehearsal.ROLLBACK_SQL: (ROOT / rehearsal.ROLLBACK_SQL).read_bytes()}))
        args = self.rehearsal_bundles()
        cache = dict(patch_blocked=True, stale_delete_blocked=True, expired_delete_blocked=True, drained=True)
        funding = dict(legacy_blocked=True, active_blocked=True, review_blocked=True, bounded_zero_blocked=True,
                       bounded_positive_blocked=True, wallet_index_blocked=True, wallet_amount_blocked=True,
                       scope_index_blocked=True, scope_amount_blocked=True, transfer_blocked=True,
                       postgres_drained=True, redis_drained=True)
        evidence = {'gemini_cache_rollback': cache, 'funding_rollback': funding}

        def exercise(run):
            with patch.object(run, 'sql', return_value='[]'):
                run.require_drained()
            for stage in ('baseline', 'candidate', 'rollback', 'candidate_again'):
                role = 'baseline' if stage in ('baseline', 'rollback') else 'candidate'
                run.result['stages'].append(dict(stage=stage, health=True, login=True, fixture_onboarding=True,
                                                 loaded_sha256=run.result[role + '_binary_sha256']))
            run.result['cleanup'].append(dict(kind='network', removed=True))
            run.result.update(passed=True, before_migrations=520, after_migrations=559, old_checksums_preserved=True,
                              rollback_read_write=True, reupgrade_idempotent=True, **evidence)

        with patch.object(rehearsal.Rehearsal, 'exercise', exercise):
            release.local_rehearse(args, release.verify, release.sha256)
            standard = json.loads(Path(args.output).read_text())
            args.output = 'missing.json'
            evidence.clear()
            with self.assertRaisesRegex(RuntimeError, 'local rehearsal failed'):
                release.local_rehearse(args, release.verify, release.sha256)
            self.assertIn('candidate result', json.loads(Path(args.output).read_text())['error'])
        args.mixed_v2255_history = 'invalid.json'
        for section in ('gemini_cache_rollback', 'funding_rollback'):
            cases = [{k: v for k, v in standard.items() if k != section}]
            cases.extend({**standard, section: {**standard[section], key: 1}} for key in standard[section])
            for index, invalid in enumerate(cases):
                with self.subTest(section=section, index=index), patch.object(rehearsal.Rehearsal, 'version') as version:
                    args.output = f'reject-{section}-{index}.json'
                    Path(args.mixed_v2255_history).write_text(json.dumps(invalid))
                    with self.assertRaisesRegex(RuntimeError, 'local rehearsal failed'):
                        release.local_rehearse(args, release.verify, release.sha256)
                    version.assert_not_called()
                    self.assertIn('standard result', json.loads(Path(args.output).read_text())['error'])

    def test_rehearsal_preserves_replaced_scratch_binary_on_cleanup(self):
        args = self.rehearsal_bundles()
        def replace(run):
            run.candidate.rename('displaced')
            run.candidate.write_bytes(b'other owner')
            raise RuntimeError('interrupted')
        with patch.object(rehearsal.Rehearsal, 'exercise', replace), self.assertRaisesRegex(RuntimeError, 'failed'):
            release.local_rehearse(args, release.verify, release.sha256)
        self.assertEqual(Path('scratch/candidate-sub2api').read_bytes(), b'other owner')
        self.assertFalse(Path('scratch/baseline-sub2api').exists())
        self.assertIn('candidate', json.loads(Path(args.output).read_text())['cleanup_error'])

    def test_rehearsal_preserves_scratch_overwritten_in_place(self):
        args = self.rehearsal_bundles()
        def replace(run):
            run.baseline.write_bytes(b'changed')  # Same inode and length as the extracted fixture.
            raise RuntimeError('interrupted')
        with patch.object(rehearsal.Rehearsal, 'exercise', replace), self.assertRaisesRegex(RuntimeError, 'failed'):
            release.local_rehearse(args, release.verify, release.sha256)
        self.assertEqual(Path('scratch/baseline-sub2api').read_bytes(), b'changed')
        self.assertFalse(Path('scratch/candidate-sub2api').exists())
        self.assertIn('baseline', json.loads(Path(args.output).read_text())['cleanup_error'])

    def test_rehearsal_preserves_packages_scratch_and_rejects_wrong_build(self):
        args = self.rehearsal_bundles()
        for key, path in (('scratch', 'release/tmp'), ('output', 'release/new.json'), ('scratch', 'old/tmp')):
            with self.subTest(path=path), self.assertRaisesRegex(RuntimeError, 'location'):
                release.local_rehearse(argparse.Namespace(**{**vars(args), key: path}), release.verify, release.sha256)
            self.assertFalse(Path(path).exists())
        busy = Path('scratch/candidate-sub2api')
        busy.parent.mkdir()
        busy.write_bytes(b'other run')
        with patch.object(rehearsal.Rehearsal, 'exercise') as exercise:
            with self.assertRaisesRegex(RuntimeError, 'rehearsal failed'):
                release.local_rehearse(args, release.verify, release.sha256)
            self.assertEqual(busy.read_bytes(), b'other run')
            busy.unlink()
            baseline_sha = json.loads(Path('old/release-manifest.json').read_text())['sha']
            for role in ('baseline', 'candidate'):
                args.output = 'wrong-' + role + '-version.json'
                versions = ['2.25.5-ransub.9', '9.8.7-ransub.3']
                versions[0 if role == 'baseline' else 1] = 'dev'
                banners = [f'Sub2API {version} (commit: {sha}, built: now)'
                           for version, sha in zip(versions, (baseline_sha, args.candidate_sha))]
                with self.subTest(role=role), patch.object(rehearsal.Rehearsal, 'version', side_effect=banners):
                    with self.assertRaisesRegex(RuntimeError, 'rehearsal failed'):
                        release.local_rehearse(args, release.verify, release.sha256)
                    self.assertIn(role + ' binary version mismatch', json.loads(Path(args.output).read_text())['error'])
            self.assertFalse(any(busy.parent.iterdir()))
            exercise.assert_not_called()

    def publication_api(self, corrupt_upload=False):
        assets = {}
        for file in [*Path('release/input').iterdir(), Path('release/checksums.txt'), Path('release/release-manifest.json')]:
            assets[file.name] = {'id': len(assets) + 1, 'name': file.name, 'size': file.stat().st_size,
                                 'digest': 'sha256:' + release.sha256(file)}
        draft = {'id': 123, 'tag_name': 'v9.8.7-ransub.3', 'draft': True,
                 'assets': [{**asset, 'digest': 'sha256:stale'} for asset in assets.values()]}

        def api(method, path, data=None, *, upload=None):
            if method == 'GET' and path.endswith('releases?per_page=100'):
                return [draft]
            if method == 'GET' and path.endswith('releases/123'):
                return {'assets': draft['assets'] if corrupt_upload else list(assets.values())}
            if method == 'GET' and path.endswith('releases/latest'):
                return {'tag_name': 'v9.8.7-ransub.2'}
            if method in ('POST', 'DELETE', 'PATCH'):
                return {}
            raise AssertionError((method, path))
        return api

    def test_automatic_publication_repairs_only_unpublished_draft_assets(self):
        args = self.publication_fixture()
        refs = 'a' * 40 + '\trefs/tags/v9.8.7-ransub.3^{}\n'
        with patch.object(subprocess, 'check_output', side_effect=['a' * 40, refs]), \
                patch.object(release, 'automatic_source', return_value=('a' * 40, True)), \
                patch.object(release, 'github', side_effect=self.publication_api()) as api:
            release.local_publish(args)
        self.assertEqual(sum(call.args[0] == 'DELETE' for call in api.call_args_list), 4)
        self.assertEqual(api.call_args_list[-1].args[0], 'PATCH')

    def test_manual_publication_preserves_draft_on_mismatch(self):
        args = self.publication_fixture()
        args.automatic = False
        refs = 'a' * 40 + '\trefs/tags/v9.8.7-ransub.3^{}\n'
        with patch.object(subprocess, 'check_output', side_effect=['a' * 40, refs]), \
                patch.object(release, 'github', side_effect=self.publication_api()) as api:
            with self.assertRaisesRegex(ValueError, 'different content'):
                release.local_publish(args)
        self.assertFalse(any(call.args[0] == 'DELETE' for call in api.call_args_list))

    def test_automatic_publication_never_promotes_stale_or_corrupt_upload(self):
        args = self.publication_fixture()
        refs = 'a' * 40 + '\trefs/tags/v9.8.7-ransub.3^{}\n'
        for corrupt in (False, True):
            with self.subTest(corrupt=corrupt), \
                    patch.object(subprocess, 'check_output', side_effect=['a' * 40, refs]), \
                    patch.object(release, 'automatic_source', return_value=('a' * 40, False)), \
                    patch.object(release, 'github', side_effect=self.publication_api(corrupt)) as api:
                with self.assertRaises(ValueError):
                    release.local_publish(args)
                self.assertFalse(any(call.args[0] == 'PATCH' for call in api.call_args_list))

    def test_published_assets_are_never_replaced_by_automatic_recovery(self):
        args = self.publication_fixture()
        refs = 'a' * 40 + '\trefs/tags/v9.8.7-ransub.3^{}\n'
        with patch.object(subprocess, 'check_output', side_effect=['a' * 40, refs]), \
                patch.object(release, 'github', return_value=[{'tag_name': 'v9.8.7-ransub.3', 'draft': False}]) as api:
            with self.assertRaisesRegex(ValueError, 'already published'):
                release.local_publish(args)
        self.assertTrue(all(call.args[0] == 'GET' for call in api.call_args_list))

    def test_automatic_publish_rejects_mismatched_artifacts_before_tag_push(self):
        args = self.publication_fixture()
        Path('release/input/manifest-linux-amd64.json').write_text('{}')
        with patch.object(release, 'automatic_source', return_value=('a' * 40, True)), \
                patch.object(subprocess, 'run') as command:
            with self.assertRaisesRegex(ValueError, 'checksum mismatch'):
                release.automatic_publish(args)
            command.assert_not_called()

    def test_automatic_publish_pushes_only_matching_source_tag(self):
        args = self.publication_fixture()
        with patch.object(release, 'automatic_source', return_value=('a' * 40, True)), \
                patch.object(release, 'github', return_value={'tag_name': 'v9.8.7-ransub.2'}), \
                patch.object(subprocess, 'check_output', return_value='- Accepted change\n'), \
                patch.object(subprocess, 'run', return_value=subprocess.CompletedProcess([], 0, stdout='a' * 40)) as command, \
                patch.object(release, 'local_publish') as publish:
            release.automatic_publish(args)
        self.assertEqual(command.call_args_list[-1].args[0], ['git', 'push', 'origin', 'refs/tags/v9.8.7-ransub.3'])
        self.assertTrue(publish.call_args.args[0].automatic)

    def test_automatic_publish_rejects_existing_tag_at_different_source(self):
        args = self.publication_fixture()
        with patch.object(release, 'automatic_source', return_value=('a' * 40, True)), \
                patch.object(release, 'github', return_value={'tag_name': 'v9.8.7-ransub.2'}), \
                patch.object(subprocess, 'check_output', return_value='- Accepted change\n'), \
                patch.object(subprocess, 'run', return_value=subprocess.CompletedProcess([], 0, stdout='b' * 40)) as command, \
                patch.object(release, 'local_publish') as publish:
            with self.assertRaisesRegex(ValueError, 'different source'):
                release.automatic_publish(args)
        self.assertEqual(command.call_count, 1)
        publish.assert_not_called()

    def test_full_and_simple_matrix_match_existing_targets(self):
        full = release.targets()
        self.assertEqual(len(full), 5)
        self.assertNotIn({'goos': 'windows', 'goarch': 'arm64'}, full)
        self.assertEqual(release.targets(True), [{'goos': 'linux', 'goarch': 'amd64'}])

    def test_leaf_keeps_packaging_and_selects_only_one_target(self):
        original = release.config()
        release.generate_config(argparse.Namespace(mode='build', simple=False, goos='darwin', goarch='arm64', output='leaf.yaml'))
        leaf = yaml.safe_load(Path('leaf.yaml').read_text(encoding='utf-8'))
        self.assertEqual(leaf['builds'][0]['goos'], ['darwin'])
        self.assertEqual(leaf['builds'][0]['goarch'], ['arm64'])
        self.assertEqual(leaf['builds'][0]['ignore'], [])
        self.assertEqual(leaf['archives'], original['archives'])
        self.assertEqual(leaf['release'], original['release'])
        self.assertFalse(leaf['dockers'])
        self.assertIn('{{ .Env.RELEASE_DATE }}', '\n'.join(leaf['builds'][0]['ldflags']))

    def test_publication_config_has_no_compilation_or_docker_work(self):
        for simple in (False, True):
            with self.subTest(simple=simple):
                original = release.config(simple)
                release.generate_config(argparse.Namespace(mode='publish', simple=simple, output='publisher.yaml'))
                data = yaml.safe_load(Path('publisher.yaml').read_text(encoding='utf-8'))
                self.assertTrue(data['builds'][0]['skip'])
                self.assertFalse(data['archives'])
                self.assertFalse(data['dockers'])
                self.assertEqual(data['release']['header'], original['release']['header'])
                self.assertEqual(data['release']['footer'], original['release']['footer'])
                if simple:
                    self.assertTrue(data['checksum']['disable'])
                    self.assertTrue(data['release']['skip_upload'])
                else:
                    self.assertEqual(data['checksum']['extra_files'], data['release']['extra_files'])

    def test_collect_and_verify_hash_and_source_binding(self):
        args = self.fixture_artifacts()
        release.verify(args)
        file = next(Path(args.input).glob('*.tar.gz'))
        file.write_bytes(b'corrupted')
        with self.assertRaisesRegex(ValueError, 'checksum mismatch'):
            release.verify(args)

    def test_missing_extra_and_wrong_commit_artifacts_are_rejected(self):
        args = self.fixture_artifacts(True)
        args.sha = 'b' * 40
        with self.assertRaises(ValueError):
            release.verify(args)
        args.sha = 'a' * 40
        Path('release-input/unexpected').write_text('not an asset')
        with self.assertRaises(ValueError):
            release.verify(args)
        Path('release-input/unexpected').unlink()
        next(Path('release-input').glob('*.tar.gz')).unlink()
        with self.assertRaises(FileNotFoundError):
            release.verify(args)

    def test_linux_context_preserves_binary_executable_mode(self):
        self.check_linux_context(self.fixture_artifacts())

    def test_custom_context_uses_verified_notices_not_checkout(self):
        self.check_linux_context(self.fixture_artifacts(True, '2.25.5-ransub.10'), CUSTOM_FILES)

    def check_linux_context(self, args, pinned=None):
        Path('Dockerfile.goreleaser').write_text('FROM scratch\nCOPY sub2api /sub2api\n')
        Path('deploy').mkdir()
        Path('deploy/docker-entrypoint.sh').write_text('#!/bin/sh\nexec /app/sub2api\n')
        Path('backend/resources').mkdir()
        Path('backend/resources/data').write_text('fixture')
        Path('THIRD_PARTY_NOTICES.md').write_text('BEpusdt collection engine notices\n')
        Path('LICENSES').mkdir()
        Path('LICENSES/BEpusdt-GPL-3.0.txt').write_text('BEpusdt GPL-3.0 license fixture\n')
        with patch.object(Path, 'chmod', autospec=True, side_effect=Path.chmod) as chmod:
            release.contexts(args)
        for arch in (('amd64',) if args.simple else ('amd64', 'arm64')):
            binary = Path('contexts') / arch / 'sub2api'
            self.assertEqual(binary.read_bytes(), b'fixture')
            chmod.assert_any_call(binary, 0o755)
            if os.name != 'nt':
                self.assertEqual(binary.stat().st_mode & 0o777, 0o755)
            context = binary.parent
            for name in ('THIRD_PARTY_NOTICES.md', 'LICENSES/BEpusdt-GPL-3.0.txt'):
                expected = pinned[name] if pinned else Path(name).read_bytes()
                self.assertEqual((context / name).read_bytes(), expected)

    def test_plan_requires_a_tag_for_publication(self):
        args = argparse.Namespace(ref='main', dry_run=False, simple=False)
        with patch.object(subprocess, 'check_output', return_value='a' * 40 + '\n'):
            with self.assertRaisesRegex(ValueError, 'version tag'):
                release.plan(args)
        args.ref = 'v9.8.7'
        with patch.object(subprocess, 'check_output', side_effect=['a' * 40 + '\n', 'b' * 40 + '\n']):
            with self.assertRaisesRegex(ValueError, 'does not match'):
                release.plan(args)

    def test_tag_publication_requires_committed_version_before_any_write(self):
        release.VERSION_FILE.write_text('9.8.6\n')
        args = argparse.Namespace(ref='v9.8.7', dry_run=False, simple=False)
        with patch.object(subprocess, 'check_output', return_value='a' * 40 + '\n'):
            with self.assertRaisesRegex(ValueError, "is '9.8.6', expected '9.8.7'"):
                release.plan(args)
        self.assertEqual(release.VERSION_FILE.read_text(), '9.8.6\n')
        self.assertFalse(Path('outputs').exists())

    def test_manual_recovery_can_explicitly_embed_older_tag_version(self):
        release.VERSION_FILE.write_text('9.8.6\n')
        args = argparse.Namespace(ref='v9.8.7', dry_run=False, simple=False, allow_version_mismatch=True)
        with patch.dict(os.environ, {'GITHUB_OUTPUT': 'outputs'}), \
                patch.object(subprocess, 'check_output', return_value='a' * 40 + '\n'):
            release.plan(args)
        output = dict(line.split('=', 1) for line in Path('outputs').read_text().splitlines())
        self.assertEqual(output['version'], '9.8.7')
        self.assertEqual(release.VERSION_FILE.read_text(), '9.8.7\n')

    def test_archive_checks_keep_pre_worker_releases_valid_for_rollback(self):
        args = self.fixture_artifacts(True, '2.25.5-ransub.9', worker_runtime=False)
        release.verify(args)

    def test_next_custom_revision_requires_workers_even_on_retained_version_base(self):
        args = self.fixture_artifacts(True, '2.25.5-ransub.10', worker_runtime=False)
        with self.assertRaisesRegex(ValueError, 'worker runtime'):
            release.verify(args)

    def published_baseline(self, version, sha):
        args = self.rehearsal_bundles(version, sha)
        root = Path(args.baseline)
        archive = next((root / 'input').glob('*.tar.gz'))
        digest = release.sha256(archive)
        manifest = root / 'release-manifest.json'
        manifest.write_text(json.dumps({**json.loads(manifest.read_text()), 'build_type': 'release',
                                        'targets': release.targets(True)}))
        (root / 'checksums.txt').write_text(f'{digest}  {archive.name}\n')
        # Substitute only the archive digest. Both manifests and the tar are verified normally.
        self.enterContext(patch.dict(release.PUBLISHED_PRE_WORKER_BASELINES, {(version, sha): digest}))
        return args

    def test_observed_mixed_journal_requires_the_same_published_baseline(self):
        args = self.published_baseline('2.25.5-ransub.14', '191ee122b23bedb3cd1c1b60bef5ecc5298c1e02')
        result = self.check_both_histories(args)
        self.assertEqual(result['baseline_version'], '2.25.5-ransub.14')
        args.mixed_v2255_history = 'standard-from-9.json'
        args.output = 'wrong-baseline.json'
        # An otherwise successful standard run for a different release cannot qualify this one.
        result.update(baseline_version='2.25.5-ransub.9', baseline_source='6a1a140fa5955af33152b49bc23098a821eeae2d')
        Path(args.mixed_v2255_history).write_text(json.dumps(result))
        with patch.object(rehearsal.Rehearsal, 'version') as version, \
                self.assertRaisesRegex(RuntimeError, 'local rehearsal failed'):
            release.local_rehearse(args, release.verify, release.sha256)
        version.assert_not_called()
        self.assertIn('standard result did not pass with this baseline', json.loads(Path(args.output).read_text())['error'])
        args.candidate = 'standalone-binary'
        args.mixed_v2255_history = True
        with self.assertRaisesRegex(RuntimeError, 'mixed history requires'):
            release.local_rehearse(args, release.verify, release.sha256)

    def test_only_the_published_archive_can_be_a_pre_worker_bundle_baseline(self):
        version, sha = '2.25.5-ransub.16', 'd89860475e670b7116a48e3db6101f120637075e'
        args = self.published_baseline(version, sha)
        root = Path(args.baseline)
        directory = root / 'input'
        old = argparse.Namespace(input=str(directory), version=version, sha=sha, simple=True, output='contexts')
        archive = next(directory.glob('*.tar.gz'))
        digest = release.sha256(archive)
        manifest = root / 'release-manifest.json'
        info = json.loads(manifest.read_text())
        checksums = root / 'checksums.txt'
        with patch.object(rehearsal.Rehearsal, 'preflight', side_effect=RuntimeError('reached preflight')):
            with self.assertRaisesRegex(RuntimeError, 'local rehearsal failed'):
                release.local_rehearse(args, release.verify, release.sha256)
            self.assertEqual(json.loads(Path(args.output).read_text())['error'], 'reached preflight')
        for action in (release.verify, release.contexts, lambda a: release.verify(a, require_rollback=True)):
            with self.assertRaisesRegex(ValueError, 'worker runtime'):
                action(old)
        args.mixed_v2255_history = args.output
        with self.assertRaisesRegex(RuntimeError, 'mixed history requires'):
            release.local_rehearse(args, release.verify, release.sha256)
        args.mixed_v2255_history = False
        args.output = 'rejected.json'
        args.candidate = 'standalone-binary'
        with self.assertRaisesRegex(ValueError, 'worker runtime'):
            release.local_rehearse(args, release.verify, release.sha256)
        args.candidate = 'release'
        for change in (dict(build_type='snapshot'), dict(targets=[])):
            manifest.write_text(json.dumps({**info, **change}))
            with self.assertRaisesRegex(ValueError, 'published baseline'):
                release.local_rehearse(args, release.verify, release.sha256)
        manifest.write_text(json.dumps(info))
        checksums.write_text('wrong\n')
        with self.assertRaisesRegex(ValueError, 'published baseline'):
            release.local_rehearse(args, release.verify, release.sha256)
        target = directory / 'manifest-linux-amd64.json'
        original = json.loads(target.read_text())
        checksums.write_text(f'{digest}  {archive.name}\n')
        manifest.write_text(json.dumps({**info, 'sha': 'b' * 40}))
        target.write_text(json.dumps({**original, 'sha': 'b' * 40}))
        with self.assertRaisesRegex(ValueError, 'worker runtime'):
            release.local_rehearse(args, release.verify, release.sha256)
        manifest.write_text(json.dumps(info))
        archive.write_bytes(archive.read_bytes() + b'\0')
        rebuilt = release.sha256(archive)
        target.write_text(json.dumps({**original, 'sha256': rebuilt}))
        checksums.write_text(f'{rebuilt}  {archive.name}\n')
        with self.assertRaisesRegex(ValueError, 'published baseline'):
            release.local_rehearse(args, release.verify, release.sha256)
        self.assertFalse(Path(args.output).exists())

    def test_custom_archives_bind_rollback_and_notices_to_selected_commit(self):
        files = CUSTOM_FILES
        for name, data in files.items():
            Path(name).parent.mkdir(exist_ok=True)
            Path(name).write_bytes(data)
        self.production_history()
        sha = subprocess.check_output(['git', 'rev-parse', 'HEAD'], text=True).strip()
        version = '2.25.5-ransub.10'
        directory = Path('dist')
        directory.mkdir()
        for target in release.targets():
            name = release.archive_name(version, target)
            path = directory / name
            windows = target['goos'] == 'windows'
            manifest = f"manifest-{target['goos']}-{target['goarch']}.json"
            cases = [(None, 'valid')] + [(k, case) for k in files for case in
                                         ('missing', 'stale', 'linked', 'alias', 'empty')]
            cases.extend(('deploy/check-v2255-rollback.sql', kind) for kind in
                         ('duplicate', 'case', 'backslash', 'oversized'))
            for key, kind in cases:
                with self.subTest(target=target, file=key, kind=kind):
                    entries = {k: v.replace(b'\n', b'\r\n') for k, v in files.items()}
                    if kind == 'missing':
                        del entries[key]
                    elif kind == 'stale':
                        entries[key] = b'not the pinned source\n'
                        Path(key).write_bytes(entries[key])  # Matching checkout must not override the commit.
                    elif kind == 'empty':
                        entries[key] = b''
                    elif kind == 'alias':
                        entries['./' + key] = entries[key]
                    elif kind == 'case':
                        entries[key.upper()] = entries[key]
                    elif kind == 'backslash':
                        entries[key.replace('/', '\\')] = entries[key]
                    elif kind == 'oversized':
                        entries[key] = b'x' * (256 * 1024 + 1)
                    if windows:
                        with zipfile.ZipFile(path, 'w') as archive:
                            archive.writestr('sub2api.exe', b'fixture')
                            for filename, data in entries.items():
                                info = zipfile.ZipInfo(filename)
                                info.create_system = 3
                                if kind == 'linked' and filename == key:
                                    info.external_attr = (stat.S_IFLNK | 0o777) << 16
                                archive.writestr(info, data)
                                if kind == 'duplicate' and filename == key:
                                    with self.assertWarnsRegex(UserWarning, 'Duplicate name'):
                                        archive.writestr(filename, data)
                    else:
                        entries['sub2api'] = b'fixture'
                        entries.update({'deploy/lb-controller/' + worker: b'pass' for worker in release.WORKER_FILES})
                        with tarfile.open(path, 'w:gz') as archive:
                            for filename, data in entries.items():
                                member = tarfile.TarInfo(filename)
                                member.size = len(data)
                                if kind == 'linked' and filename == key:
                                    member.type, member.linkname, member.size = tarfile.SYMTYPE, 'other', 0
                                archive.addfile(member, io.BytesIO(data))
                                if kind == 'duplicate' and filename == key:
                                    archive.addfile(member, io.BytesIO(data))
                    digest = release.sha256(path)
                    (directory / 'checksums.txt').write_text(f'{digest}  {name}\n')
                    args = argparse.Namespace(version=version, sha=sha, output='collected', **target)
                    verify = argparse.Namespace(version=version, sha=sha, simple=False, input='collected')
                    with patch.object(release, 'targets', return_value=[target]):
                        if kind == 'valid':
                            release.collect(args)
                            release.verify(verify)
                        else:
                            with self.assertRaisesRegex(ValueError, 'release file'):
                                release.collect(args)
                            shutil.copy2(path, Path('collected') / name)
                            (Path('collected') / manifest).write_text(json.dumps(dict(
                                sha=sha, version=version, target=target, archive=name, sha256=digest)))
                            with self.assertRaisesRegex(ValueError, 'release file'):
                                release.verify(verify)
                    (Path('collected') / manifest).unlink()
                    (Path('collected') / name).unlink()

    def test_new_linux_release_requires_each_regular_nonempty_worker(self):
        args = self.fixture_artifacts(True, '2.29.5-ransub.1')
        original = Path(args.input) / release.archive_name(args.version, release.targets(True)[0])
        with tarfile.open(original, 'r:gz') as tar:
            entries = [(entry, tar.extractfile(entry).read()) for entry in tar.getmembers()]
        for worker in release.WORKER_FILES:
            for kind in ('missing', 'empty', 'duplicate', 'symlink', 'oversized'):
                with self.subTest(worker=worker, kind=kind):
                    directory = Path(worker+'-'+kind)
                    directory.mkdir()
                    archive = directory / original.name
                    with tarfile.open(archive, 'w:gz') as tar:
                        for entry, data in entries:
                            if entry.name == 'deploy/lb-controller/'+worker:
                                if kind == 'missing':
                                    continue
                                entry = tarfile.TarInfo(entry.name)
                                if kind == 'symlink':
                                    entry.type, entry.linkname = tarfile.SYMTYPE, 'other'
                                    data = b''
                                elif kind == 'empty':
                                    data = b''
                                elif kind == 'oversized':
                                    data = b'x' * (256*1024+1)
                                entry.size = len(data)
                                if kind == 'duplicate':
                                    tar.addfile(entry, io.BytesIO(data))
                            tar.addfile(entry, io.BytesIO(data))
                    manifest = json.loads((Path(args.input) / 'manifest-linux-amd64.json').read_text())
                    manifest['sha256'] = release.sha256(archive)
                    (directory / 'manifest-linux-amd64.json').write_text(json.dumps(manifest))
                    with self.assertRaisesRegex(ValueError, 'worker runtime'):
                        release.verify(argparse.Namespace(**{**vars(args), 'input': str(directory)}))
                    Path('dist').mkdir(exist_ok=True)
                    shutil.copy2(archive, Path('dist') / archive.name)
                    Path('dist/checksums.txt').write_text(manifest['sha256']+'  '+archive.name+'\n')
                    with self.assertRaisesRegex(ValueError, 'worker runtime'):
                        release.collect(argparse.Namespace(version=args.version, sha=args.sha, goos='linux', goarch='amd64', output='collected'))
                    self.assertFalse(Path('collected').exists())

    def installer_functions(self):
        source = (ROOT / 'deploy/install.sh').read_text(encoding='utf-8')
        definitions, boundary, _ = source.rpartition('\nmain "$@"')
        self.assertTrue(boundary, 'installer entrypoint changed')
        return definitions

    def test_installer_reads_custom_revision_from_real_stderr_version_output(self):
        binary = Path('installed/sub2api')
        binary.parent.mkdir()
        binary.write_bytes(b'#!/bin/sh\necho "2026/12/15 Sub2API 2.29.5-ransub.10 (commit: abc, built: now)" >&2\n')
        binary.chmod(0o755)
        source = self.installer_functions()
        script = source+'\nINSTALL_DIR="$1"\nget_current_version\n'
        result = self.run_bash(script, binary.parent.as_posix())
        self.assertEqual(result.stdout.strip(), b'2.29.5-ransub.10')

    def test_installer_enrolls_only_verified_bundle_and_preserves_old_binary_on_preflight_failure(self):
        source = self.installer_functions()
        for kind in ('valid', 'no_checksum', 'no_workers'):
            with self.subTest(kind=kind):
                folder = Path(kind)
                folder.mkdir()
                archive = folder/'release.tar.gz'
                with tarfile.open(archive, 'w:gz') as tar:
                    binary = tarfile.TarInfo('sub2api')
                    binary.size = 3
                    tar.addfile(binary, io.BytesIO(b'new'))
                    if kind != 'no_workers':
                        stub = b'import json,os,sys\nfrom pathlib import Path\nPath(os.environ["ENROLL_LOG"]).write_text(json.dumps(sys.argv[1:]))\n'
                        entry = tarfile.TarInfo('deploy/lb-controller/enroll.py')
                        entry.size = len(stub)
                        tar.addfile(entry, io.BytesIO(stub))
                checksum = folder/'checksums.txt'
                checksum.write_bytes((release.sha256(archive)+'  sub2api_2.29.5-ransub.10_linux_amd64.tar.gz\n').encode())
                installed = folder/'installed'
                installed.mkdir()
                (installed/'sub2api').write_bytes(b'preserved old')
                script = source + '''
INSTALL_DIR="$1"
LATEST_VERSION=v2.29.5-ransub.10
OS=linux
ARCH=amd64
SUB2API_LB_SITE=demo
python3() { "$TEST_PYTHON" "$@"; }
print_info() { :; }
print_success() { :; }
print_warning() { :; }
curl() {
    if [[ "$2" == *checksums.txt ]]; then
        if [[ "$FIXTURE_KIND" == no_checksum ]]; then return 1; fi
        cp "$FIXTURE_CHECKSUM" "${@: -1}"
    else
        cp "$FIXTURE_ARCHIVE" "${@: -1}"
    fi
}
download_and_extract
'''
                result = self.run_bash(script, installed.as_posix(), check=False, FIXTURE_KIND=kind,
                                       FIXTURE_ARCHIVE=archive.as_posix(), FIXTURE_CHECKSUM=checksum.as_posix(),
                                       TEST_PYTHON=Path(sys.executable).as_posix(),
                                       ENROLL_LOG=(folder / 'enrolled.json').as_posix())
                if kind == 'valid':
                    self.assertEqual(result.returncode, 0, result.stderr)
                    self.assertEqual((installed/'sub2api').read_bytes(), b'new')
                    args = json.loads((folder/'enrolled.json').read_text())
                    self.assertEqual(args[:2], ['--version', '2.29.5-ransub.10'])
                    self.assertEqual(args[-2:], ['--site', 'demo'])
                    self.assertFalse(Path(args[args.index('--archive')+1]).parent.exists())
                else:
                    self.assertNotEqual(result.returncode, 0)
                    self.assertEqual((installed/'sub2api').read_bytes(), b'preserved old')
                    self.assertFalse((folder/'enrolled.json').exists())

    def test_dry_run_plan_resolves_matrix_without_a_new_tag(self):
        with patch.dict(os.environ, {'GITHUB_OUTPUT': 'outputs', 'GITHUB_REPOSITORY_OWNER': 'ExampleOwner'}), patch.object(subprocess, 'check_output', return_value='a' * 40 + '\n'):
            release.plan(argparse.Namespace(ref='feature/matrix', dry_run=True, simple=False))
        output = dict(line.split('=', 1) for line in Path('outputs').read_text(encoding='utf-8').splitlines())
        self.assertEqual(output['dry_run'], 'true')
        self.assertEqual(output['owner_lower'], 'exampleowner')
        self.assertEqual(len(json.loads(output['matrix'])['include']), 5)

    def test_docker_commands_do_not_publish_during_dry_run(self):
        log = self.image_commands('9.8.7', simple=False, dry_run=True)
        self.assertEqual(log.count('buildx build'), 2)
        self.assertIn('linux/arm64', log)
        self.assertNotIn('--push', log)
        self.assertNotIn('imagetools', log)
        self.assertNotIn('skip/sub2api', log)
        self.assertIn('ghcr.io/exampleowner/sub2api', log)

    def test_published_full_and_simple_image_tags(self):
        for simple in (False, True):
            with self.subTest(simple=simple):
                log = self.image_commands('9.8.7', simple=simple, hub='fixturehub')
                self.assertIn('--push', log)
                self.assertEqual(log.count('buildx build'), 1 if simple else 2)
                if simple:
                    self.assertNotIn('fixturehub', log)
                    self.assertNotIn('imagetools', log)
                    self.assertIn('ghcr.io/exampleowner/sub2api:latest', log)
                else:
                    self.assertEqual(log.count('imagetools create'), 2)
                    self.assertIn('fixturehub/sub2api:9.8', log)
                    self.assertIn('ghcr.io/exampleowner/sub2api:9', log)

    def test_prerelease_plan_and_image_tags_are_isolated(self):
        release.VERSION_FILE.write_text('9.8.7-rc.1\n')
        with patch.dict(os.environ, {'GITHUB_OUTPUT': 'outputs'}), patch.object(subprocess, 'check_output', return_value='a' * 40 + '\n'):
            release.plan(argparse.Namespace(ref='feature/rc', dry_run=True, simple=False))
        output = dict(line.split('=', 1) for line in Path('outputs').read_text(encoding='utf-8').splitlines())
        self.assertEqual(output['prerelease'], 'true')
        for simple in (False, True):
            with self.subTest(simple=simple):
                log = self.image_commands('9.8.7-rc.1', simple=simple, hub='fixturehub')
                self.assertIn('--push', log)
                self.assertIn(':9.8.7-rc.1', log)
                self.assertNotIn(':latest', log)
                self.assertNotRegex(log, r':9(?:\.8)?(?:\s|$)')
        workflow = yaml.safe_load((ROOT / '.github/workflows/release.yml').read_text(encoding='utf-8'))
        self.assertNotIn('sync-version-file', workflow['jobs'])
        trigger = workflow.get('on', workflow.get(True))
        self.assertFalse(trigger['workflow_dispatch']['inputs']['allow_version_mismatch']['default'])
        notification = next(step for step in workflow['jobs']['release']['steps'] if step.get('name') == 'Send Telegram Notification')
        self.assertIn("prerelease != 'true'", notification['if'])

    def test_release_announcement_requires_explicit_opt_in(self):
        workflow = yaml.safe_load((ROOT / '.github/workflows/release.yml').read_text(encoding='utf-8'))
        trigger = workflow.get('on', workflow.get(True))
        self.assertIs(trigger['workflow_dispatch']['inputs']['notify_release']['default'], False)
        step = next(step for step in workflow['jobs']['release']['steps'] if step.get('name') == 'Send Telegram Notification')
        self.assertIn('inputs.notify_release == true', step['if'])


if __name__ == '__main__':
    unittest.main()
