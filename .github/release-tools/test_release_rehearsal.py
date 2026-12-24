import argparse
from datetime import datetime, timezone
import io
import json
import os
from pathlib import Path
import subprocess
import tarfile
import tempfile
import unittest
from unittest.mock import Mock, patch

import release_rehearsal as rehearsal


class ReleaseRehearsalTest(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        root = Path(self.temp.name)
        self.args = argparse.Namespace(candidate_sha='a' * 40, candidate=str(root / 'candidate'),
            baseline=str(root / 'release'), scratch=str(root / 'scratch'), output=str(root / 'result.json'),
            runtime_image='fixture-runtime', postgres_image='fixture-postgres', redis_image='fixture-redis',
            l1_peer='baseline')
        header = bytearray(20)
        header[:6], header[18:20] = b'\x7fELF\x02\x01', b'\x3e\x00'
        Path(self.args.candidate).write_bytes(header)
        baseline = Path(self.args.baseline)
        (baseline / 'input').mkdir(parents=True)
        (baseline / 'release-manifest.json').write_text(json.dumps({
            'repository': 'a5116107/ransub2api', 'sha': 'b' * 40, 'version': '2.19.2-ransub.2', 'simple': True}))
        with tarfile.open(baseline / 'input/sub2api_2.19.2-ransub.2_linux_amd64.tar.gz', 'w:gz') as archive:
            info = tarfile.TarInfo('sub2api')
            info.size = len(header)
            archive.addfile(info, io.BytesIO(header))

    def invoke(self):
        rehearsal.local_rehearse(self.args, lambda args: None, lambda path: 'fixture-digest')

    def test_existing_scratch_is_preserved_on_preflight_failure(self):
        root = Path(self.args.scratch)
        root.mkdir()
        baseline = root / 'baseline-sub2api'
        baseline.write_bytes(b'previous unfinished rehearsal')
        with patch.object(rehearsal.Rehearsal, 'preflight', side_effect=RuntimeError('existing scratch')):
            with self.assertRaisesRegex(RuntimeError, 'local rehearsal failed'):
                self.invoke()
        self.assertEqual(baseline.read_bytes(), b'previous unfinished rehearsal')

    def test_result_never_replaces_candidate_release_or_previous_evidence(self):
        prior = Path(self.args.output)
        prior.write_text('previous evidence')
        scratch = Path(self.args.scratch)
        scratch.mkdir()
        for path in (prior, Path(self.args.candidate), Path(self.args.baseline) / 'release-manifest.json',
                     Path(self.args.baseline) / 'new.json', scratch / 'baseline-sub2api', scratch / 'missing/result.json'):
            with self.subTest(name=path.name), patch.object(rehearsal.Rehearsal, 'preflight',
                    side_effect=RuntimeError('unexpected preflight')) as preflight:
                self.args.output = str(path)
                original = path.read_bytes() if path.exists() else None
                with self.assertRaisesRegex(RuntimeError, 'output'):
                    self.invoke()
                preflight.assert_not_called()
                self.assertEqual(path.read_bytes() if path.exists() else None, original)

    def test_version_requires_one_exact_commit_before_starting_fixture(self):
        for index, suffix in enumerate(('0', '-dirty', ', commit: ' + 'c' * 40)):
            self.args.output = str(Path(self.temp.name) / f'result-{index}.json')
            versions = ['Sub2API .9 (commit: ' + 'b' * 40 + ', built: now)',
                        'Sub2API dev (commit: ' + 'a' * 40 + suffix + ', built: now)']
            with self.subTest(suffix=suffix), patch.object(rehearsal.Rehearsal, 'preflight'), \
                    patch.object(rehearsal.Rehearsal, 'version', side_effect=versions), \
                    patch.object(rehearsal.Rehearsal, 'exercise') as exercise:
                with self.assertRaisesRegex(RuntimeError, 'local rehearsal failed'):
                    self.invoke()
                exercise.assert_not_called()
                self.assertEqual(json.loads(Path(self.args.output).read_text())['error'],
                                 'candidate binary source mismatch')

    def test_version_probe_is_owned_through_wait_failure_or_lost_receipt(self):
        for failure in ('create', 'timeout', 'nonzero', None):
            with self.subTest(failure=failure):
                run = rehearsal.Rehearsal(self.args)
                identity = 'e' * 64
                name = run.prefix + '-version-baseline'
                def docker(*args, **kwargs):
                    if args[0] == 'run':
                        self.assertIn('-d', args)
                        self.assertIn(rehearsal.LABEL + '.run=' + run.run_id, args)
                        self.assertIn(rehearsal.LABEL + '=' + run.owner, args)
                        self.assertEqual(args[args.index('--network') + 1], 'none')
                        self.assertEqual(args[args.index('--name') + 1], name)
                        if failure == 'create':
                            raise RuntimeError('lost receipt')
                        return Mock(stdout=identity)
                    if args == ('wait', identity):
                        if failure == 'timeout':
                            raise RuntimeError('Docker operation timed out: wait')
                        return Mock(stdout='1' if failure == 'nonzero' else '0')
                    if args == ('logs', identity):
                        self.assertIsNone(failure)
                        return Mock(stdout='', stderr='commit: ' + 'b' * 40)
                    if args[:2] == ('container', 'inspect'):
                        self.assertEqual(args[-1], name if failure == 'create' else identity)
                        return Mock(returncode=0, stdout=f'{identity} {run.owner} {run.run_id}')
                    self.assertEqual(args, ('rm', '-f', '-v', identity))
                with patch.object(run, 'docker', side_effect=docker) as calls:
                    if failure:
                        with self.assertRaises(RuntimeError):
                            run.version(run.baseline)
                    else:
                        self.assertEqual(run.version(run.baseline), 'commit: ' + 'b' * 40)
                    run.cleanup()
                self.assertEqual(calls.call_args.args, ('rm', '-f', '-v', identity))
                self.assertTrue(run.result['cleanup'][0]['removed'])

    def test_unlink_failure_leaves_failed_result_and_preserves_candidate(self):
        versions = ['commit: ' + letter * 40 for letter in ('b', 'a')]
        def success(run):
            run.result['passed'] = True
        with patch.object(rehearsal.Rehearsal, 'preflight'), \
                patch.object(rehearsal.Rehearsal, 'version', side_effect=versions), \
                patch.object(rehearsal.Rehearsal, 'exercise', success), \
                patch.object(Path, 'unlink', side_effect=PermissionError('busy')):
            with self.assertRaisesRegex(RuntimeError, 'local rehearsal failed'):
                self.invoke()
        result = json.loads(Path(self.args.output).read_text())
        self.assertFalse(result['passed'])
        self.assertIn('extracted baseline', result['cleanup_error'])
        self.assertTrue((Path(self.args.scratch) / 'baseline-sub2api').is_file())
        self.assertTrue(Path(self.args.candidate).is_file())

    def test_bad_architecture_stops_before_docker(self):
        Path(self.args.candidate).write_bytes(b'not an ELF')
        run = rehearsal.Rehearsal(self.args)
        with patch.object(run, 'docker') as docker:
            with self.assertRaisesRegex(RuntimeError, 'Linux amd64 ELF'):
                run.preflight()
        docker.assert_not_called()

    def test_remote_daemon_stops_before_resource_creation(self):
        run = rehearsal.Rehearsal(self.args)
        with patch.dict(os.environ, {'DOCKER_HOST': ''}), patch.object(run, 'docker',
                return_value=subprocess.CompletedProcess([], 0, 'ssh://remote', '')) as docker:
            with self.assertRaisesRegex(RuntimeError, 'local Docker'):
                run.preflight()
        self.assertEqual(docker.call_count, 1)

    def test_remote_host_override_stops_before_docker(self):
        run = rehearsal.Rehearsal(self.args)
        with patch.dict(os.environ, {'DOCKER_HOST': 'tcp://remote:2376', 'DOCKER_CONTEXT': ''}), patch.object(run, 'docker') as docker:
            with self.assertRaisesRegex(RuntimeError, 'local Docker'):
                run.preflight()
        docker.assert_not_called()

    def test_nonlocal_context_overrides_local_host_before_any_daemon_call(self):
        for endpoint in ('ssh://remote', 'npipe:////server/pipe/engine', 'unix://remote/socket'):
            run = rehearsal.Rehearsal(self.args)
            with self.subTest(endpoint=endpoint), patch.dict(os.environ, {
                    'DOCKER_HOST': 'unix:///local.sock', 'DOCKER_CONTEXT': 'other'}), \
                    patch.object(subprocess, 'run', return_value=Mock(stdout=endpoint, returncode=0)) as invoke:
                with self.assertRaisesRegex(RuntimeError, 'local Docker'):
                    run.preflight()
                self.assertEqual(invoke.call_count, 1)
                self.assertEqual(invoke.call_args.args[0][:3], ['docker', 'context', 'inspect'])

    def test_local_endpoint_stays_pinned_after_environment_changes(self):
        for endpoint in ('unix:///var/run/docker.sock', 'npipe:////./pipe/dockerDesktopLinuxEngine'):
            run = rehearsal.Rehearsal(self.args)
            def inspect(argv, **kwargs):
                if argv[1:3] == ['context', 'inspect']:
                    return Mock(stdout=endpoint, returncode=0)
                self.assertEqual(argv[:3], ['docker', '--host', endpoint])
                self.assertNotIn('DOCKER_CONTEXT', kwargs['env'])
                self.assertNotIn('DOCKER_HOST', kwargs['env'])
                return Mock(returncode=0 if argv[3] == 'image' else 1, stderr='No such object')
            with self.subTest(endpoint=endpoint), patch.dict(os.environ, {
                    'DOCKER_CONTEXT': 'local', 'DOCKER_HOST': 'ssh://ignored'}), \
                    patch.object(subprocess, 'run', side_effect=inspect):
                run.preflight()
                os.environ['DOCKER_CONTEXT'] = 'different'
                run.resources.append(('container', 'f' * 64))
                run.cleanup()
                self.assertTrue(run.result['cleanup'][0]['removed'])

    def test_existing_overlap_peer_is_preserved_before_creation(self):
        self.args.overlap_config = True
        run = rehearsal.Rehearsal(self.args)
        def inspect(*args, **kwargs):
            if args[:2] == ('context', 'inspect'):
                return subprocess.CompletedProcess([], 0, 'unix:///var/run/docker.sock', '')
            if args[:2] == ('image', 'inspect'):
                return subprocess.CompletedProcess([], 0, '', '')
            if args[-1] == run.prefix + '-peer':
                return subprocess.CompletedProcess([], 0, 'existing-peer', '')
            return subprocess.CompletedProcess([], 1, '', 'No such object')
        with patch.dict(os.environ, {'DOCKER_HOST': ''}), patch.object(run, 'docker', side_effect=inspect), \
                patch.object(run, 'create') as create:
            with self.assertRaisesRegex(RuntimeError, 'owner recovery.*peer'):
                run.preflight()
        create.assert_not_called()

    def test_request_overlap_preserves_existing_peer_and_upstream(self):
        self.args.overlap_requests = True
        run = rehearsal.Rehearsal(self.args)
        for suffix in ('peer', 'upstream'):
            with self.subTest(suffix=suffix):
                def inspect(*args, **kwargs):
                    if args[:2] == ('context', 'inspect'):
                        return subprocess.CompletedProcess([], 0, 'unix:///var/run/docker.sock', '')
                    if args[:2] == ('image', 'inspect'):
                        return subprocess.CompletedProcess([], 0, '', '')
                    return subprocess.CompletedProcess([], 0 if args[-1] == run.prefix + '-' + suffix else 1,
                                                       '', 'No such object')
                with patch.dict(os.environ, {'DOCKER_HOST': ''}), patch.object(run, 'docker', side_effect=inspect), \
                        patch.object(run, 'create') as create:
                    with self.assertRaisesRegex(RuntimeError, 'owner recovery.*' + suffix):
                        run.preflight()
                create.assert_not_called()

    def test_lost_create_receipt_recovers_only_this_run_by_full_id(self):
        for kind in ('network', 'container'):
            with self.subTest(kind=kind):
                run = rehearsal.Rehearsal(self.args)
                name = run.prefix if kind == 'network' else run.prefix + '-db'
                args = ('--internal', name) if kind == 'network' else ('--name', name, 'fixture')
                identity = 'e' * 64
                created = RuntimeError('timeout') if kind == 'network' else subprocess.CompletedProcess([], 0, '?', '')
                with patch.object(run, 'docker', side_effect=[created, subprocess.CompletedProcess(
                        [], 0, f'{identity} {run.owner} {run.run_id}', ''), None]) as docker:
                    with self.assertRaises(RuntimeError):
                        run.create(kind, *args)
                    run.cleanup()
                self.assertIn(rehearsal.LABEL + '.run=' + run.run_id, docker.call_args_list[0].args)
                self.assertEqual(docker.call_args_list[1].args[-1], name)
                self.assertEqual(docker.call_args_list[2].args[-1], identity)
                self.assertEqual(run.result['cleanup'], [{'kind': kind, 'name': name, 'id': identity, 'removed': True}])

    def test_pending_creation_preserves_unproven_or_late_resources(self):
        run = rehearsal.Rehearsal(self.args)
        other = rehearsal.Rehearsal(self.args)
        name = run.prefix + '-db'
        for output in (f'{"a" * 64} {run.owner} {other.run_id}', f'short {run.owner} {run.run_id}',
                       f'{"a" * 64} {"b" * 40} {run.run_id}', ''):
            with self.subTest(output=output):
                lookup = subprocess.CompletedProcess([], int(not output), output, 'No such container')
                with patch.object(run, 'docker', side_effect=[RuntimeError('timeout'), lookup]) as docker:
                    with self.assertRaises(RuntimeError):
                        run.create('container', '--name', name, 'fixture')
                    run.cleanup()
                self.assertEqual(docker.call_count, 2)
                self.assertEqual(run.result['cleanup'][-1], {'kind': 'container', 'name': name, 'removed': False})

    def test_cleanup_preserves_resource_with_different_owner(self):
        run = rehearsal.Rehearsal(self.args)
        run.resources = [('container', 'c' * 64)]
        with patch.object(run, 'docker', return_value=subprocess.CompletedProcess([], 0, 'other-owner', '')) as docker:
            run.cleanup()
        self.assertEqual(docker.call_count, 1)
        self.assertFalse(run.result['cleanup'][0]['removed'])

    def test_cleanup_engine_failure_is_not_claimed_as_removed(self):
        run = rehearsal.Rehearsal(self.args)
        run.resources = [('container', 'c' * 64)]
        with patch.object(run, 'docker', return_value=subprocess.CompletedProcess([], 1, '', 'engine disconnected')):
            run.cleanup()
        self.assertFalse(run.result['cleanup'][0]['removed'])

    def test_api_uses_container_loopback_with_credentials_only_on_stdin(self):
        run = rehearsal.Rehearsal(self.args)
        run.app = 'c' * 64
        reply = json.dumps({'status': 200, 'data': {'code': 0, 'data': {'saved': True}}})
        with patch.object(run, 'docker', return_value=subprocess.CompletedProcess([], 0, reply, '')) as docker:
            self.assertEqual(run.api('PUT', '/fixture', {'value': 47}, 'synthetic-token'), {'saved': True})
        call = docker.call_args
        self.assertNotIn('synthetic-token', repr(call.args))
        payload = json.loads(call.kwargs['input'])
        self.assertEqual(payload['headers']['Authorization'], 'Bearer synthetic-token')
        self.assertIn('http://127.0.0.1:8080', call.args[-1])

    def test_api_can_address_peer_without_changing_primary(self):
        run = rehearsal.Rehearsal(self.args)
        run.app = 'c' * 64
        reply = json.dumps({'status': 200, 'data': {'code': 0, 'data': {'saved': True}}})
        with patch.object(run, 'docker', return_value=subprocess.CompletedProcess([], 0, reply, '')) as docker:
            self.assertEqual(run.api('GET', '/fixture', app='d' * 64), {'saved': True})
        self.assertEqual(docker.call_args.args[:3], ('exec', '-i', 'd' * 64))
        self.assertEqual(run.app, 'c' * 64)

    def test_read_historical_bill_returns_the_unique_admin_usage_record(self):
        run = rehearsal.Rehearsal(self.args)
        request_id = 'r3-history-fixture'
        record = {'id': 17, 'request_id': request_id, 'model': 'r3-history-model',
                  'input_tokens': 123, 'output_tokens': 45, 'total_cost': 2.5, 'actual_cost': 1.25}
        with patch.object(run, 'api', return_value={'items': [record], 'total': 1}) as api:
            self.assertEqual(run.read_historical_bill('synthetic-token', request_id), record)
        api.assert_called_once_with('GET',
            '/api/v1/admin/usage?request_id=r3-history-fixture&exact_total=true', token='synthetic-token')

    def test_read_historical_bill_rejects_missing_or_duplicate_records(self):
        run = rehearsal.Rehearsal(self.args)
        request_id = 'r3-history-fixture'
        record = {'id': 17, 'request_id': request_id, 'model': 'r3-history-model',
                  'input_tokens': 123, 'output_tokens': 45, 'total_cost': 2.5, 'actual_cost': 1.25}
        for items in ([], [record, dict(record, id=18)]):
            with self.subTest(count=len(items)), patch.object(run, 'api', return_value={'items': items, 'total': len(items)}):
                with self.assertRaisesRegex(RuntimeError, 'not uniquely visible'):
                    run.read_historical_bill('synthetic-token', request_id)

    def test_mixed_history_rejects_other_archives_before_docker(self):
        self.args.mixed_v2255_history = True
        with patch.object(rehearsal.Rehearsal, 'docker') as docker:
            with self.assertRaisesRegex(RuntimeError, '2.25.5-ransub.9'):
                self.invoke()
            docker.assert_not_called()

    def test_mixed_history_checks_original_count_and_complete_digest(self):
        run = rehearsal.Rehearsal(self.args)
        original = {str(i): 'a' * 64 for i in range(520)}
        with patch.object(run, 'sql') as sql:
            with self.assertRaisesRegex(RuntimeError, '520'):
                run.seed_mixed_history({})
            sql.assert_not_called()
            changed = dict(original, **{str(i): 'b' * 64 for i in range(520, 524)})
            with patch.object(run, 'migrations', return_value=changed):
                with self.assertRaisesRegex(RuntimeError, 'journal digest'):
                    run.seed_mixed_history(original)
            sql.assert_called_once()
            self.assertNotIn('mixed_history_sha256', run.result)

    def test_snapshot_windows_need_separate_historical_and_live_fixtures(self):
        run = rehearsal.Rehearsal(self.args)
        run.snapshot_until = datetime(2026, 1, 1, tzinfo=timezone.utc)
        with patch.object(run, 'docker') as docker:
            with self.assertRaisesRegex(RuntimeError, 'overlap-requests'):
                run.preflight()
            self.args.overlap_requests = True
            run.snapshot_until = datetime.now(timezone.utc)
            with self.assertRaisesRegex(RuntimeError, '24 hours'):
                run.preflight()
            run.snapshot_until = datetime(1, 1, 2, 11, 59, 59, tzinfo=timezone.utc)
            with self.assertRaisesRegex(RuntimeError, 'historical'):
                run.preflight()
            docker.assert_not_called()

    def test_snapshot_requires_every_section_and_unreconciled_account_totals(self):
        run = rehearsal.Rehearsal(self.args)
        until = datetime(2026, 1, 1, tzinfo=timezone.utc)
        scope = {'from': '2025-12-31T00:00:00Z', 'until': '2026-01-01T00:00:00Z'}
        row = {'account_id': 3, 'requests': 1, 'input_tokens': 123, 'output_tokens': 45,
               'requested_model': 'public', 'upstream_model': 'wire', 'service_tier': None,
               'cache_creation_tokens': 7, 'cache_read_tokens': 12,
               'supplier_group_status': 'pending', 'supplier_group_id': None}
        snapshot = {key: {'status': 'ready', 'data': {}} for key in
                    ('quality', 'errors', 'raw_cache', 'attempts', 'model_tests', 'availability')}
        snapshot.update(scope=scope, usage={'summary': {'requests': 1}},
                        source_usage={'status': 'ready', 'data': {'total': 1, 'rows': [row]}})
        stored = [[3, 'public', ' wire ', '', 123, 45, 7, 12]]
        with patch.object(run, 'sql', return_value=json.dumps(stored)) as sql, patch.object(run, 'api') as api:
            changes = [{'attempts': None}, {'usage': None}, {'source_usage': {'status': 'ready', 'data': []}},
                       {'attempts': {'status': 'query_failed'}}, {'quality': {'status': 'ready', 'data': None}},
                       {'scope': dict(scope, until=scope['from'])}, {'usage': {'summary': {'requests': 0}}}]
            for edit in ({'supplier_group_status': 'verified'}, {'supplier_group_id': '1'},
                         {'supplier_site_ref': 'guessed'}, {'account_id': 4}, {'input_tokens': 124},
                         {'requested_model': 'other'}, {'upstream_model': None}, {'service_tier': 'priority'},
                         {'cache_read_tokens': 13}, {'cache_creation_tokens': True}):
                changes.append({'source_usage': {'status': 'ready', 'data': {'total': 1, 'rows': [dict(row, **edit)]}}})
            for change in changes:
                with self.subTest(change=change), self.assertRaises(RuntimeError):
                    api.return_value = dict(snapshot, **change)
                    run.verify_snapshot('candidate', 'fixed', until, 1, 'synthetic-token')
            api.return_value = snapshot
            run.verify_snapshot('candidate', 'fixed', until, 1, 'synthetic-token')
            self.assertEqual(len(run.result['workbench']), 1)
            self.assertNotIn('synthetic-token', json.dumps(run.result))
            self.assertEqual(api.call_args.kwargs['token'], 'synthetic-token')
            self.assertIn('/api/v1/admin/upstream-operations/snapshot?', api.call_args.args[1])

            # Two buckets on one account. Neither a swap nor a merged row changes account totals.
            sql.return_value = json.dumps(stored + [[3, 'public', 'wire', 'priority', 1, 2, 3, 4]])
            other = dict(row, service_tier='priority', input_tokens=1, output_tokens=2,
                         cache_creation_tokens=3, cache_read_tokens=4)
            snapshot['usage']['summary']['requests'] = 2
            data = snapshot['source_usage']['data']
            for invalid in ([dict(row, service_tier='priority'), dict(other, service_tier=None)],
                            [row, dict(other, service_tier=None)],
                            [dict(row, requests=2, input_tokens=124, output_tokens=47,
                                  cache_creation_tokens=10, cache_read_tokens=16)]):
                data.update(rows=invalid, total=len(invalid))
                with self.assertRaises(RuntimeError):
                    run.verify_snapshot('candidate', 'rolling', until, 2, 'synthetic-token')
            data.update(rows=[other, row], total=2)
            run.verify_snapshot('candidate', 'rolling', until, 2, 'synthetic-token')
            self.assertEqual(run.result['workbench'][-1]['buckets'], 2)
            self.assertNotIn('wire', json.dumps(run.result))

    def test_announcement_visibility_requires_explicit_switch_read_state_and_audience(self):
        run = rehearsal.Rehearsal(self.args)
        item = dict(id=1, title='edited', show_in_header=False, notify_mode='silent', read_at='2026-12-01')
        with patch.object(run, 'api', return_value=[item]) as api:
            run.verify_announcement('fixture', 1, 2, 'edited', enabled=False, read=True)
            for items in ([], [item, item], [item, dict(item, id=2)], [dict(item, title='old')],
                          [dict(item, read_at=None)], [dict(item, show_in_header=True)],
                          [dict(item, notify_mode='popup')], [{k: v for k, v in item.items() if k != 'show_in_header'}]):
                api.return_value = items
                with self.subTest(items=items), self.assertRaises(RuntimeError):
                    run.verify_announcement('fixture', 1, 2, 'edited', enabled=False, read=True)

    def test_workbench_windows_use_the_database_clock_and_settled_turns(self):
        run = rehearsal.Rehearsal(self.args)
        stage = 'candidate_reupgrade'
        run.result['billing_counts'] = {stage: {'usage': 47, 'claims': 46, 'quotes': 46}}
        with patch.object(run, 'sql', return_value='2026-01-03 15:44:55.123456') as sql, \
                patch.object(run, 'verify_personal_usage') as personal, \
                patch.object(run, 'verify_snapshot') as check:
            run.verify_workbench(stage, 'synthetic-token')
            sql.assert_not_called()
            check.assert_not_called()
            personal.assert_not_called()
            run.snapshot_until = datetime(2026, 1, 1, tzinfo=timezone.utc)
            run.verify_workbench(stage, 'synthetic-token')
            personal.assert_called_once_with(stage, 'synthetic-token')
            self.assertEqual([c.args[1:4] for c in check.call_args_list], [
                ('fixed', run.snapshot_until, 1),
                ('rolling', datetime(2026, 1, 3, 15, 44, 55, 123456, tzinfo=timezone.utc), 46)])

    def test_personal_usage_checks_both_sides_of_one_exact_boundary(self):
        run = rehearsal.Rehearsal(self.args)
        run.snapshot_until = datetime(2026, 3, 9, 4, 30, 12, tzinfo=timezone.utc)
        bill = dict(id=7, request_id='r3-history-test', model='history', input_tokens=123,
                    output_tokens=45, actual_cost=1.25, total_cost=2.5)
        run.result['historical_bill'] = {'snapshot': bill}
        boundary = '2026-03-08T16:30:12+00:00'
        tick = '2026-03-08T16:30:12.000001+00:00'
        windows = [('2026-03-07T16:30:12+00:00', boundary, 0),
                   (boundary, '2026-03-09T16:30:12+00:00', 1),
                   ('2026-03-08T16:30:11.999999+00:00', boundary, 0),
                   (boundary, tick, 1),
                   (tick, '2026-03-08T16:30:12.000002+00:00', 0)]
        product = dict(model='history', requests=1, total_tokens=168, user_cost=1.25)
        point = dict(date='2026-03-08 16:00', requests=1, input_tokens=123, output_tokens=45,
                     total_tokens=168, cost=2.5, actual_cost=1.25)
        replies = []
        for start, end, n in windows:
            replies.extend([dict(items=[bill] * n, total=n),
                            dict(items=[product] * n, total=n),
                            dict(total_requests=n, total_tokens=168 * n, total_actual_cost=1.25 * n),
                            dict(start_date=start, end_date=end, granularity='hour', trend=[point] * n)])
        replies[3]['trend'] = None  # No database rows may also be encoded as null.
        with patch.object(run, 'api', side_effect=replies) as api:
            run.verify_personal_usage('stage', 'fixture')
            for index, call in enumerate(api.call_args_list):
                start, end, _ = windows[index // 4]
                self.assertEqual((call.args[0], call.kwargs['token']), ('GET', 'fixture'))
                url = rehearsal.urlsplit(call.args[1])
                self.assertEqual(url.path, '/api/v1/usage' + ('', '/dashboard/product-models', '/stats',
                                                            '/dashboard/snapshot-v2')[index % 4])
                params = rehearsal.parse_qs(url.query)
                self.assertEqual(params['start_date'], [start])
                self.assertEqual(params['end_date'], [end])
                self.assertEqual(params['model'], ['history'])
                self.assertEqual(params['timezone'], ['America/New_York'])
        cases = [(0, dict(items=[bill], total=1)), (2, dict(total_actual_cost=1.25)),
                 (1, dict(total=1)), (3, dict(end_date='2026-03-08')),
                 (4, dict(items=[dict(bill, request_id='wrong')])), (6, dict(total_tokens=1)),
                 (5, dict(items=[dict(product, user_cost=0)])), (7, dict(trend=[])),
                 (8, dict(items=[bill], total=1)), (12, dict(items=[], total=0)),
                 (14, dict(total_requests=0)), (13, dict(items=[], total=0)),
                 (15, dict(trend=None)), (19, dict(trend=[point]))]
        for error in (dict(date='2026-03-08 12:00'), dict(actual_cost=0), dict(actual_cost=2.5),
                      dict(cost=1.25), dict(input_tokens=45, output_tokens=123), dict(requests=True)):
            cases.append((7, dict(trend=[dict(point, **error)])))
        for index, change in cases:
            broken = list(replies)
            broken[index] = dict(broken[index], **change)
            with self.subTest(index=index, change=change), patch.object(run, 'api', side_effect=broken), \
                    self.assertRaises(RuntimeError):
                run.verify_personal_usage('failed', 'fixture')
        self.assertEqual(api.call_count, len(windows) * 4)
        self.assertEqual(run.result['personal_usage'], [dict(stage='stage', before=0, after=1, microseconds=[0, 1, 0])])

    def test_peer_start_preserves_primary_and_checks_its_own_binary(self):
        run = rehearsal.Rehearsal(self.args)
        run.app = 'c' * 64
        run.result['baseline_binary_sha256'] = 'old-binary-digest'
        replies = [{'status': 'ok'}, {'access_token': 'synthetic-token'}, {'required': False}]
        with patch.object(run, 'create', return_value='d' * 64) as create, \
                patch.object(run, 'api', side_effect=replies) as api, \
                patch.object(run, 'docker', return_value=subprocess.CompletedProcess([], 0, 'old-binary-digest', '')):
            run.start_app(run.baseline, 'baseline_overlap', name='peer')
        self.assertEqual(run.app, 'c' * 64)
        self.assertIn(run.prefix + '-peer', create.call_args.args)
        self.assertTrue(all(call.kwargs['app'] == 'd' * 64 for call in api.call_args_list))
        self.assertEqual(run.result['stages'][-1]['loaded_sha256'], 'old-binary-digest')

    def test_postgres_data_uses_explicit_tmpfs_directory_across_image_versions(self):
        run = rehearsal.Rehearsal(self.args)
        with patch.object(run, 'create', return_value='c' * 64) as create, \
                patch.object(run, 'docker', return_value=subprocess.CompletedProcess([], 0, '', '')), \
                patch.object(run, 'start_app', side_effect=RuntimeError('stop after backing services')):
            with self.assertRaisesRegex(RuntimeError, 'stop after backing services'):
                run.exercise()
        database = create.call_args_list[1].args
        self.assertIn('/var/lib/postgresql:rw,size=1073741824', database)
        self.assertIn('PGDATA=/var/lib/postgresql/rehearsal', database)

    def test_admin_restart_requires_receipt_drain_and_clean_exit_before_removal(self):
        clean = 'Service restart requested, draining active requests\nShutting down server...\nServer exited'
        for state, logs, receipt, ok in [('exited 0', clean, {}, False), ('exited 1', clean, {'operation_id':'restart'}, False),
                ('exited 0', 'Server exited', {'operation_id':'restart'}, False),
                ('exited 0', clean + ' Active request drain deadline reached', {'operation_id':'restart'}, False),
                ('exited 0', clean, {'operation_id':'restart'}, True)]:
            run = rehearsal.Rehearsal(self.args)
            run.app = 'c' * 64
            run.resources = [('container', run.app)]
            def docker(*args):
                self.assertNotEqual(args[0], 'stop')
                return subprocess.CompletedProcess([], 0, state if args[0] == 'inspect' else logs, '')
            with self.subTest(state=state, logs=logs), patch.object(run, 'api', return_value=receipt), \
                    patch.object(run, 'docker', side_effect=docker):
                if ok:
                    run.stop_app(restart_token='fixture')
                    self.assertFalse(run.resources)
                else:
                    with self.assertRaises(RuntimeError):
                        run.stop_app(restart_token='fixture')
                    self.assertTrue(run.resources)

    def test_overlap_cleanup_stops_only_captured_peer(self):
        run = rehearsal.Rehearsal(self.args)
        run.app = 'c' * 64
        run.resources = [('container', run.app), ('container', 'd' * 64)]
        with patch.object(run, 'docker') as docker:
            run.stop_app('d' * 64)
        self.assertEqual(docker.call_args_list[0].args, ('stop', '--time', '20', 'd' * 64))
        self.assertEqual(run.resources, [('container', run.app)])
        self.assertEqual(run.app, 'c' * 64)

    def test_mixed_l1_stops_captured_legacy_before_restarting_candidate(self):
        run = rehearsal.Rehearsal(self.args)
        candidate, legacy = 'c' * 64, 'd' * 64
        run.app = candidate
        run.resources = [('container', candidate), ('container', legacy)]
        run.result['mixed_shared_state'] = {'candidate_container_id': candidate,
                                           'legacy_container_id': legacy}
        with patch.object(run, 'docker') as docker, \
                patch.object(run, 'start_app', side_effect=RuntimeError('reached candidate restart')):
            with self.assertRaisesRegex(RuntimeError, 'reached candidate restart'):
                run.exercise_l1_invalidation(1, 'synthetic-key', 1, 'original')
        self.assertEqual(docker.call_args_list[0].args, ('stop', '--time', '20', legacy))
        self.assertEqual(docker.call_args_list[2].args, ('stop', '--time', '20', candidate))
        self.assertEqual(run.resources, [])

    def test_mixed_l1_warms_captured_peer_without_replacing_candidate_selection(self):
        run = rehearsal.Rehearsal(self.args)
        candidate, legacy, restarted, peer = ('c' * 64, 'd' * 64, 'e' * 64, 'f' * 64)
        run.app = candidate
        run.resources = [('container', candidate), ('container', legacy)]
        run.result['mixed_shared_state'] = {'candidate_container_id': candidate,
                                           'legacy_container_id': legacy}

        def start(_binary, _stage, *, slot=None, l1_enabled=False):
            self.assertTrue(l1_enabled)
            identity = peer if slot == 'legacy' else restarted
            if slot is None:
                run.app = identity
            run.resources.append(('container', identity))
            run.result['stages'].append({'container_id': identity})
            return 'synthetic-token'

        with patch.object(run, 'docker'), patch.object(run, 'start_app', side_effect=start), \
                patch.object(run, 'migrations', return_value={}), \
                patch.object(run, 'api', side_effect=RuntimeError('reached L1 warmup')) as api:
            with self.assertRaisesRegex(RuntimeError, 'reached L1 warmup'):
                run.exercise_l1_invalidation(1, 'synthetic-key', 1, 'original')
        self.assertEqual(api.call_args.kwargs['app'], peer)
        self.assertEqual(run.app, restarted)

    def overlap_fixture(self, drop_candidate_field=False):
        run = rehearsal.Rehearsal(self.args)
        run.app, run.db, run.redis = 'c' * 64, 'e' * 64, 'f' * 64
        stored = {'enabled': False, 'preserve_session_affinity': True, 'cache_weight': 17,
                  'target_tps': 47, 'max_load_percent': 80}
        legacy_fields = set(stored) - ({'cache_weight'} if drop_candidate_field else set())
        def start(*args, **kwargs):
            run.resources.append(('container', 'd' * 64))
            run.result['stages'].append({'container_id': 'd' * 64})
            return 'synthetic-old-token'
        def api(method, path, body=None, token=None, *, app=None):
            if method == 'PUT' and 'priority-scheduling' in path:
                if drop_candidate_field and app == 'd' * 64:
                    stored.pop('cache_weight', None)
                stored.update(body)
                return dict(stored)
            if 'priority-scheduling' in path:
                return dict(stored)
            return {'status': 'ok'}
        def sql(query):
            return json.dumps(stored)
        return run, stored, legacy_fields, start, api, sql

    def test_overlap_detects_old_writer_erasing_new_fields_and_cleans_peer(self):
        run, stored, fields, start, api, sql = self.overlap_fixture(True)
        with patch.object(run, 'start_app', side_effect=start), patch.object(run, 'api', side_effect=api), \
                patch.object(run, 'sql', side_effect=sql), patch.object(run, 'snapshot', return_value='original'), \
                patch.object(run, 'docker', return_value=subprocess.CompletedProcess([], 0, 'true', '')):
            with self.assertRaisesRegex(RuntimeError, 'baseline_save.*cache_weight'):
                run.exercise_config_overlap('/api/v1/admin/priority-scheduling/config', 1, 'original', fields)
        overlap = run.result['config_overlap']
        self.assertEqual(overlap['status'], 'incompatible')
        self.assertEqual(overlap['changed_fields'], ['cache_weight'])
        self.assertFalse(run.result['mixed_version_isolation_verified'])
        self.assertTrue(run.result['cleanup'][-1]['removed'])

    def test_overlap_reports_only_verified_control_plane_scope(self):
        run, stored, fields, start, api, sql = self.overlap_fixture()
        with patch.object(run, 'start_app', side_effect=start), patch.object(run, 'api', side_effect=api), \
                patch.object(run, 'sql', side_effect=sql), patch.object(run, 'snapshot', return_value='original'), \
                patch.object(run, 'docker', return_value=subprocess.CompletedProcess([], 0, 'true', '')):
            run.exercise_config_overlap('/api/v1/admin/priority-scheduling/config', 1, 'original', fields)
        self.assertEqual(run.result['config_overlap']['status'], 'compatible')
        self.assertEqual(stored['cache_weight'], 29)
        self.assertEqual(stored['target_tps'], 53)
        self.assertFalse(run.result['mixed_version_isolation_verified'])
        self.assertEqual(run.result['config_overlap']['scope'], 'priority_configuration_and_account_fields')

    def test_api_errors_do_not_expose_response_or_credentials(self):
        run = rehearsal.Rehearsal(self.args)
        run.app = 'c' * 64
        reply = json.dumps({'status': 403, 'data': {'secret': 'synthetic-token'}})
        with patch.object(run, 'docker', return_value=subprocess.CompletedProcess([], 0, reply, '')):
            with self.assertRaisesRegex(RuntimeError, 'HTTP 403') as error:
                run.api('GET', '/fixture', token='synthetic-token')
        self.assertNotIn('synthetic-token', str(error.exception))

    def test_created_team_key_is_returned_only_to_the_fixture(self):
        run = rehearsal.Rehearsal(self.args)
        run.app = 'c' * 64
        reply = json.dumps({'status': 201, 'data': {'data': {'key': 'synthetic-issued'}}})
        with patch.object(run, 'docker', return_value=subprocess.CompletedProcess([], 0, reply, '')):
            created = run.api('POST', '/fixture', expected_status=201)
            self.assertEqual(created['key'], 'synthetic-issued')
            with self.assertRaisesRegex(RuntimeError, 'HTTP 201'):
                run.api('POST', '/fixture')
        self.assertNotIn('synthetic-issued', json.dumps(run.result))

    def test_cache_rollback_requires_each_interlock_and_a_drained_finish(self):
        blocked = ['gemini_cache_mutations']
        for index in range(5):
            checks = [[], blocked, blocked, blocked, []]
            checks[index] = [] if checks[index] else blocked
            run = rehearsal.Rehearsal(self.args)
            with self.subTest(index=index), patch.object(run, 'rollback_blockers', side_effect=checks), \
                    patch.object(run, 'sql', return_value='t'):
                with self.assertRaisesRegex(RuntimeError, 'rollback'):
                    run.exercise_cache_rollback(1, 2, 3, 4)
                self.assertNotIn('gemini_cache_rollback', run.result)

    def test_cache_rollback_rejects_lost_fixture_before_legacy_restart(self):
        for index in range(4):
            writes = ['t'] * 4
            writes[index] = ''
            run = rehearsal.Rehearsal(self.args)
            with self.subTest(index=index), patch.object(run, 'sql', side_effect=writes), \
                    patch.object(run, 'rollback_blockers', side_effect=[[]] + [['gemini_cache_mutations']] * 3):
                with self.assertRaisesRegex(RuntimeError, 'cache fixture'):
                    run.exercise_cache_rollback(1, 2, 3, 4)
                self.assertNotIn('gemini_cache_rollback', run.result)

    def test_personal_rollback_rejects_each_missed_blocker_and_lost_lease(self):
        for failure in ('missing', 'unexpected', 'insert', 'retire'):
            for index in range(5):
                run = rehearsal.Rehearsal(self.args)
                checks = [[], *([['personal_leases'], []] * 5)]
                writes = ['t'] * 10
                if failure in ('insert', 'retire'):
                    writes[2 * index + (failure == 'retire')] = ''
                else:
                    checks[2 * index + 1] = [] if failure == 'missing' else ['personal_leases', 'team_leases']
                with self.subTest(failure=failure, index=index), patch.object(run, 'sql', side_effect=writes), \
                        patch.object(run, 'rollback_blockers', side_effect=checks):
                    with self.assertRaisesRegex(RuntimeError, 'personal'):
                        run.exercise_funding_rollback(1, 2)
                    self.assertNotIn('funding_rollback', run.result)

    def test_redis_rollback_requires_isolated_blockers_and_both_stores_drained(self):
        # Start empty; create, detect, retire and prove absence for each independent Redis key.
        flags = [False, *([True, True, True, False] * 5)]
        for index in range(len(flags) + 1):
            run = rehearsal.Rehearsal(self.args)
            results = flags.copy()
            checks = [[], *([['personal_leases'], []] * 5), []]
            if index < len(flags):
                results[index] = not results[index]
            else:
                checks[-1] = ['personal_leases']
            with self.subTest(index=index), patch.object(run, 'sql', return_value='t'), \
                    patch.object(run, 'rollback_blockers', side_effect=checks), \
                    patch.object(run, 'redis_flag', side_effect=results):
                with self.assertRaisesRegex(RuntimeError, 'Redis|rollback'):
                    run.exercise_funding_rollback(1, 2)
                self.assertNotIn('funding_rollback', run.result)

    def test_redis_rollback_requires_a_single_successful_numeric_reply(self):
        run = rehearsal.Rehearsal(self.args)
        run.redis = 'isolated'
        for raw in ('', '0\n0\n', '0 error\n', '2\n', 'ERR execution failed\n', ' 0\n'):
            with self.subTest(raw=raw), patch.object(run, 'docker', return_value=Mock(stdout=raw)):
                with self.assertRaisesRegex(RuntimeError, 'Redis'):
                    run.redis_flag('EVAL_RO', 'return 0', '0')
        with patch.object(run, 'docker', side_effect=RuntimeError('Docker operation failed')):
            with self.assertRaisesRegex(RuntimeError, 'Docker operation failed'):
                run.redis_flag('EVAL_RO', 'return 0', '0')

    def test_video_history_needs_all_three_blockers_and_a_drained_finish(self):
        blocked = ['video_precharges']
        for missing in range(5):
            checks = [[], blocked, blocked, blocked, []]
            checks[missing] = [] if checks[missing] else blocked
            run = rehearsal.Rehearsal(self.args)
            with self.subTest(missing=missing), patch.object(run, 'rollback_blockers', side_effect=checks), \
                    patch.object(run, 'sql', return_value='t'):
                with self.assertRaisesRegex(RuntimeError, 'rollback'):
                    run.exercise_video_rollback(1, 2, 3, 4)
                self.assertNotIn('video_rollback', run.result)

    def test_video_recovery_requires_two_candidates_before_docker(self):
        self.args.video_recovery = True
        run = rehearsal.Rehearsal(self.args)
        with patch.object(run, 'docker') as docker:
            with self.assertRaisesRegex(RuntimeError, 'l1-peer candidate'):
                run.preflight()
            docker.assert_not_called()

    def test_video_recovery_rejects_missing_lease_or_wrong_window(self):
        for lease, terminal in [('', ''), ('t', '1|3|4'), ('t', '3|1|2'), ('t', '3|5|6'), ('t', '3|3.01|4')]:
            run = rehearsal.Rehearsal(self.args)
            run.redis = 'redis'
            with self.subTest(lease=lease, terminal=terminal), patch.object(run, 'sql', side_effect=[lease, terminal]), \
                    patch.object(run, 'docker', return_value=Mock(stdout='1')):
                with self.assertRaisesRegex(RuntimeError, 'lease|window'):
                    run.resume_video_refund('00000000-0000-0000-0000-000000000001', 1, 2, 3)
                self.assertFalse(run.result.get('video_recovery', {}).get('passed'))

    def test_video_recovery_rejects_stale_cache_after_ack(self):
        run = rehearsal.Rehearsal(self.args)
        run.redis = 'redis'
        with patch.object(run, 'sql', side_effect=['t', '3|3|4']), \
                patch.object(run, 'docker', return_value=Mock(stdout='1')):
            with self.assertRaisesRegex(RuntimeError, 'cache'):
                run.resume_video_refund('00000000-0000-0000-0000-000000000001', 1, 2, 3)
            self.assertFalse(run.result.get('video_recovery', {}).get('passed'))

    def test_application_rollback_needs_the_serving_group(self):
        self.args.app_rollback = True
        run = rehearsal.Rehearsal(self.args)
        with patch.object(run, 'docker') as docker:
            with self.assertRaisesRegex(RuntimeError, 'overlap-requests'):
                run.preflight()
            docker.assert_not_called()

    def test_app_rejection_requires_the_specific_reason(self):
        run = rehearsal.Rehearsal(self.args)
        run.app = 'c' * 64
        for reason in ('app_disabled', 'model_unavailable', None):
            data = {'status': 403}
            if reason:
                data['reason'] = reason
            reply = subprocess.CompletedProcess([], 0, json.dumps(data), '')
            with self.subTest(reason=reason), patch.object(run, 'docker', return_value=reply):
                kwargs = dict(expected_status=403, expected_reason='app_disabled')
                if reason == 'app_disabled':
                    self.assertIsNone(run.api('GET', '/api/v1/app-oauth/me', **kwargs))
                else:
                    with self.assertRaisesRegex(RuntimeError, 'unexpected rejection reason'):
                        run.api('GET', '/api/v1/app-oauth/me', **kwargs)

    def test_exchange_uses_form_on_stdin_and_never_saves_access(self):
        run = rehearsal.Rehearsal(self.args)
        run.app = 'c' * 64
        reply = json.dumps({'status': 200, 'data': {'access_token': 'synthetic-access'}})
        with patch.object(run, 'docker', return_value=subprocess.CompletedProcess([], 0, reply, '')) as docker:
            form = {'code': 'synthetic-code', 'redirect_uri': 'https://app.example.invalid/callback'}
            result = run.api('POST', '/api/v1/app-oauth/token', form, basic='synthetic-basic')
            self.assertEqual(result['access_token'], 'synthetic-access')
            wire = json.loads(docker.call_args.kwargs['input'])
            self.assertEqual(wire['headers']['Content-Type'], 'application/x-www-form-urlencoded')
            self.assertEqual(wire['headers']['Authorization'], 'Basic synthetic-basic')
            self.assertEqual(wire['body'], rehearsal.urlencode(form))
            self.assertNotIn('synthetic-', repr(docker.call_args.args) + json.dumps(run.result))
            with self.assertRaisesRegex(RuntimeError, 'unexpected application exchange'):
                run.api('POST', '/other', form, basic='synthetic-basic')
            docker.assert_called_once()

    def test_app_rollback_rejects_missing_changed_or_duplicate_history(self):
        run = rehearsal.Rehearsal(self.args)
        with patch.object(run, 'sql', return_value='t') as sql:
            run.verify_retired_app((1, 2, 3, 4, 5))
            self.assertIn('b.retired_at IS NOT NULL', sql.call_args.args[0])
            self.assertIn('k.deleted_at IS NOT NULL', sql.call_args.args[0])
            self.assertIn('g.revoked_at IS NOT NULL', sql.call_args.args[0])
        for outcome in ('', 'f', 't\nt'):
            with self.subTest(outcome=outcome), patch.object(run, 'sql', return_value=outcome):
                with self.assertRaisesRegex(RuntimeError, 'retired application binding'):
                    run.verify_retired_app((1, 2, 3, 4, 5))

    def test_rollback_check_cannot_change_between_probes(self):
        run = rehearsal.Rehearsal(self.args)
        with patch.object(run, 'sql', return_value='[]') as sql, \
                patch.object(Path, 'read_text', side_effect=['SELECT 1;', 'SELECT 2;']):
            run.require_drained()
            with self.assertRaisesRegex(RuntimeError, 'rollback SQL changed'):
                run.require_drained()
            sql.assert_called_once_with('SELECT 1;')

    def test_legacy_rollback_requires_an_empty_read_only_check(self):
        run = rehearsal.Rehearsal(self.args)
        with patch.object(run, 'sql', return_value='[]') as sql:
            run.require_drained()
            self.assertEqual(run.result['rollback_blockers'], [])
            self.assertIn('BEGIN READ ONLY', sql.call_args.args[0])
        for reason in ('app_keys', 'team_keys', 'billing_events', 'personal_leases', 'pending_balance',
                       'gemini_cache_mutations', 'account_restrictions', 'standby', 'video_precharges',
                       'batch_key_leases', 'unfinished_jobs', 'personal_frozen'):
            with self.subTest(reason=reason), patch.object(run, 'sql', return_value=json.dumps([reason])):
                with self.assertRaisesRegex(RuntimeError, reason):
                    run.require_drained()
                self.assertEqual(run.result['rollback_blockers'], [reason])
        for malformed in ('null', '{}', '[1]', '', '[]\n[]'):
            with self.subTest(malformed=malformed), patch.object(run, 'sql', return_value=malformed):
                with self.assertRaises((RuntimeError, ValueError)):
                    run.require_drained()

    def test_wallet_check_rejects_missing_or_changed_ledger(self):
        run = rehearsal.Rehearsal(self.args)
        for result in ('', 'f', 't\nt'):
            with self.subTest(result=result), patch.object(run, 'sql', return_value=result):
                with self.assertRaisesRegex(RuntimeError, 'team wallet'):
                    run.verify_team_wallet(1, 1200000001)

    def test_api_can_assert_revocation_without_exposing_an_error_body(self):
        run = rehearsal.Rehearsal(self.args)
        run.app = 'c' * 64
        reply = json.dumps({'status': 401, 'data': {'secret': 'synthetic-token'}})
        with patch.object(run, 'docker', return_value=subprocess.CompletedProcess([], 0, reply, '')):
            self.assertIsNone(run.api('GET', '/v1/usage', expected_status=401))
        reply = json.dumps({'status': 200, 'data': {}})
        with patch.object(run, 'docker', return_value=subprocess.CompletedProcess([], 0, reply, '')):
            with self.assertRaisesRegex(RuntimeError, 'HTTP 200'):
                run.api('GET', '/v1/usage', expected_status=401)

    def test_api_targets_original_node_without_changing_current_selection(self):
        run = rehearsal.Rehearsal(self.args)
        run.app = 'c' * 64
        reply = json.dumps({'status': 200, 'data': {'code': 0, 'data': {'saved': True}}})
        with patch.object(run, 'docker', return_value=subprocess.CompletedProcess([], 0, reply, '')) as docker:
            self.assertEqual(run.api('GET', '/fixture', app='d' * 64), {'saved': True})
        self.assertEqual(docker.call_args.args[2], 'd' * 64)
        self.assertEqual(run.app, 'c' * 64)

    def test_overlapping_node_uses_an_independent_container_name(self):
        run = rehearsal.Rehearsal(self.args)
        run.result['candidate_binary_sha256'] = 'fixture-digest'
        replies = [{'status': 'ok'}, {'access_token': 'synthetic-token'}, {'required': False}]
        with patch.object(run, 'create', return_value='c' * 64) as create, \
                patch.object(run, 'api', side_effect=replies), \
                patch.object(run, 'docker', return_value=subprocess.CompletedProcess([], 0, 'fixture-digest', '')):
            run.start_app(Path(self.args.candidate), 'mixed', slot='legacy')
        self.assertIn(run.prefix + '-legacy', create.call_args.args)

    def test_l1_fixture_settings_are_explicit_and_default_to_disabled(self):
        for enabled in (False, True):
            with self.subTest(l1_enabled=enabled):
                run = rehearsal.Rehearsal(self.args)
                run.result['candidate_binary_sha256'] = 'fixture-digest'
                replies = [{'status': 'ok'}, {'access_token': 'synthetic-token'}, {'required': False}]
                with patch.object(run, 'create', return_value='c' * 64) as create, \
                        patch.object(run, 'api', side_effect=replies), \
                        patch.object(run, 'docker', return_value=subprocess.CompletedProcess([], 0, 'fixture-digest', '')):
                    run.start_app(Path(self.args.candidate), 'l1-fixture', l1_enabled=enabled)
                self.assertIn('API_KEY_AUTH_CACHE_L1_SIZE=' + ('1024' if enabled else '0'), create.call_args.args)
                self.assertIn('API_KEY_AUTH_CACHE_L1_TTL_SECONDS=600', create.call_args.args)

    def test_missed_invalidation_checks_recovery_and_restores_fixture_permissions(self):
        scenarios = ((None, None), ('write', 'fixture write failed'), ('kill', 'fixture kill failed'),
                     ('disable', 'fixture subscription permissions were not changed'),
                     ('restore', 'fixture subscription permissions were not changed'),
                     ('missing', 'both fixture authentication subscribers must be ready'),
                     ('timeout', 'fixture authentication subscriptions did not recover'))
        for fault, message in scenarios:
            with self.subTest(fault=fault):
                run = rehearsal.Rehearsal(self.args)
                run.redis = 'fixture-redis'
                state = {'blocked': False, 'restorations': 0}

                def docker(*args, **kwargs):
                    output = 'OK'
                    if 'NUMSUB' in args:
                        count = 0 if state['blocked'] else 2
                        if fault == 'missing':
                            count = 1
                        if fault == 'timeout' and state['restorations']:
                            count = 0
                        output = 'auth:cache:invalidate\n' + str(count) + '\n'
                    elif 'SETUSER' in args:
                        state['blocked'] = '-subscribe' in args
                        if state['blocked'] and fault == 'disable':
                            output = 'ERR rejected fixture ACL change'
                        if not state['blocked']:
                            state['restorations'] += 1
                            if fault == 'restore':
                                output = 'ERR rejected fixture ACL change'
                    elif 'KILL' in args:
                        if fault == 'kill':
                            raise RuntimeError('fixture kill failed')
                        output = '2\n'
                    return subprocess.CompletedProcess([], 0, output, '')

                def api(method, path, body=None, *args, **kwargs):
                    if fault == 'write' and method == 'PUT':
                        raise RuntimeError('fixture write failed')
                    return {}

                observe = Mock(side_effect=lambda expected, stale: {'expected_status': expected})
                with patch.object(run, 'docker', side_effect=docker), \
                        patch.object(run, 'api', side_effect=api), \
                        patch.object(rehearsal.time, 'sleep'), \
                        patch.object(rehearsal.time, 'monotonic', side_effect=(0, 13) if fault == 'timeout' else None,
                                     return_value=0):
                    if fault is not None:
                        with self.assertRaisesRegex(RuntimeError, message):
                            run.exercise_missed_invalidation(1, 'synthetic-key', ('old', 'new'), ('t1', 't2'), observe)
                        self.assertFalse(run.result['mixed_l1_invalidation']['missed_invalidation']['passed'])
                    else:
                        result = run.exercise_missed_invalidation(1, 'synthetic-key', ('old', 'new'), ('t1', 't2'), observe)
                        self.assertTrue(result['passed'])
                        self.assertEqual([row['writer'] for row in result['rounds']], ['peer', 'candidate'])
                        self.assertEqual([call.args[0] for call in observe.call_args_list], [401, 200, 401, 200])
                self.assertFalse(state['blocked'])
                self.assertEqual(state['restorations'], 0 if fault == 'missing' else 2 if fault is None else 1)

    def test_invalid_node_slot_stops_before_creating_anything(self):
        run = rehearsal.Rehearsal(self.args)
        with patch.object(run, 'create') as create:
            with self.assertRaisesRegex(RuntimeError, 'invalid fixture application slot'):
                run.start_app(Path(self.args.candidate), 'mixed', slot='unowned')
        create.assert_not_called()

    def test_billing_counts_keep_history_separate_from_settled_turns(self):
        for overlap, settled in ((False, 0), (True, 38)):
            with self.subTest(overlap=overlap):
                self.args.overlap_requests = overlap
                run = rehearsal.Rehearsal(self.args)
                run.result['historical_bill'] = {'row_count': 1}
                expected = {'usage': 1 + settled, 'claims': settled, 'quotes': settled}
                with patch.object(run, 'sql', return_value=json.dumps(expected)) as sql:
                    run.verify_billing_counts('read_only')
                    for table in ('usage_logs', 'usage_billing_dedup', 'usage_billing_quotes'):
                        self.assertIn(table, sql.call_args.args[0])
                self.assertEqual(run.result['historical_bill'], {'row_count': 1})
                self.assertEqual(run.result['billing_counts']['read_only'], expected)

    def test_billing_counts_reject_missing_and_extra_rows_at_every_boundary(self):
        self.args.overlap_requests = True
        for stage, settled in (('before_http', 0), ('http', 8), ('ws', 26), ('ws_cancel', 38)):
            run = rehearsal.Rehearsal(self.args)
            run.result['historical_bill'] = {'row_count': 1}
            expected = {'usage': 1 + settled, 'claims': settled, 'quotes': settled}
            with patch.object(run, 'sql', return_value=json.dumps(expected)):
                run.verify_billing_counts(stage, settled)
            for name, count in expected.items():
                for delta in (-1, 1):
                    if count + delta < 0:
                        continue
                    counts = dict(expected, **{name: count + delta})
                    with self.subTest(stage=stage, field=name, delta=delta), \
                            patch.object(run, 'sql', return_value=json.dumps(counts)):
                        with self.assertRaisesRegex(RuntimeError, stage):
                            run.verify_billing_counts(stage, settled)

    def test_billing_counts_require_the_historical_fixture(self):
        run = rehearsal.Rehearsal(self.args)
        with self.assertRaisesRegex(RuntimeError, 'historical bill fixture'):
            run.verify_billing_counts('read_only')

    def test_mixed_state_uses_a_grouped_key_and_checks_both_snapshot_versions(self):
        scenarios = ((None, None), ('stale-context', 'candidate accepted a stale authentication policy'),
                     ('lost-limit', 'authentication lost the shared key limit'),
                     ('unstable-version', 'auth snapshot version is unstable'),
                     ('billable-usage', 'mixed_shared_state billing count mismatch'),
                     ('lost-key-save', 'mixed legacy key save was lost'),
                     ('lost-account-save', 'mixed legacy account save was lost'))
        for failure, message in scenarios:
            with self.subTest(failure=failure):
                run = rehearsal.Rehearsal(self.args)
                run.app, run.db, run.redis = 'candidate-node', 'shared-db', 'shared-redis'
                run.result['historical_bill'] = {'row_count': 0}
                ceiling = 0
                cache_reads = 0
                key_name = None

                def start(*args, **kwargs):
                    run.result['stages'].append({'container_id': 'legacy-node'})
                    return 'legacy-token'

                def api(method, path, body=None, token=None, *, app=None):
                    nonlocal ceiling, key_name
                    if (method, path) == ('POST', '/api/v1/admin/groups'):
                        self.assertEqual(app, 'candidate-node')
                        self.assertEqual(body['platform'], 'openai')
                        self.assertFalse(body['is_exclusive'])
                        self.assertEqual(body['subscription_type'], 'standard')
                        return {'id': 42}
                    if (method, path) == ('POST', '/api/v1/keys'):
                        self.assertEqual(body['group_id'], 42)
                        return {'id': 3, 'key': 'synthetic-key'}
                    if path == '/api/v1/admin/api-keys/3':
                        ceiling = body['context_token_limit']
                    if method == 'PUT' and path == '/api/v1/keys/3':
                        key_name = body['name']
                    if method == 'GET' and path == '/api/v1/keys/3':
                        return {'name': 'unchanged' if failure == 'lost-key-save' else key_name,
                                'context_token_limit': ceiling, 'allow_long_context': False, 'concurrency_limit': 3}
                    if path == '/api/v1/admin/accounts/1':
                        return {'name': 'unchanged' if failure == 'lost-account-save' else body['name']}
                    return {}

                def docker(*args, **kwargs):
                    nonlocal cache_reads
                    if args[0] == 'inspect':
                        output = 'true\ntrue\n'
                    else:
                        version = 1 if cache_reads % 2 == 0 else 2
                        cache_reads += 1
                        if failure == 'unstable-version' and cache_reads == 3:
                            version = 9
                        snapshot = {'version': version,
                                    'context_token_limit': 0 if failure == 'stale-context' else ceiling,
                                    'allow_long_context': False,
                                    'concurrency_limit': 4 if failure == 'lost-limit' else 3}
                        output = json.dumps({'snapshot': snapshot})
                    return subprocess.CompletedProcess([], 0, output, '')

                def sql(query):
                    if 'usage_logs' in query:
                        return json.dumps({'usage': int(failure == 'billable-usage'), 'claims': 0, 'quotes': 0})
                    return '2' if 'pg_stat_activity' in query else '0'

                with patch.object(run, 'start_app', side_effect=start), \
                        patch.object(run, 'api', side_effect=api) as calls, \
                        patch.object(run, 'docker', side_effect=docker), \
                        patch.object(run, 'sql', side_effect=sql), \
                        patch.object(run, 'migrations', return_value={}), \
                        patch.object(run, 'snapshot', return_value='original'):
                    if failure is None:
                        run.exercise_shared_state(1, 'original', 'candidate-token')
                    else:
                        with self.assertRaisesRegex(RuntimeError, message):
                            run.exercise_shared_state(1, 'original', 'candidate-token')
                probe = run.result['mixed_shared_state']
                if failure is not None:
                    self.assertFalse(probe['passed'])
                    continue
                self.assertFalse(run.result['mixed_version_isolation_verified'])
                self.assertEqual(probe['generation_requests'], 0)
                self.assertTrue(probe['passed'])
                self.assertEqual(len(probe['rounds']), 3)
                self.assertEqual(cache_reads, 12)
                self.assertTrue(all(row['old_snapshot_reloaded'] for row in probe['rounds']))
                usage_nodes = [call.kwargs['app'] for call in calls.call_args_list if call.args[1] == '/v1/usage']
                self.assertEqual(usage_nodes, ['legacy-node', 'candidate-node'] * 6)

    def test_mixed_state_stops_before_creating_a_key_if_group_is_invalid(self):
        for invalid_id in (None, 0, -1, True, '42'):
            with self.subTest(group_id=invalid_id):
                run = rehearsal.Rehearsal(self.args)
                run.app, run.db, run.redis = 'candidate-node', 'shared-db', 'shared-redis'

                def start(*args, **kwargs):
                    run.result['stages'].append({'container_id': 'legacy-node'})
                    return 'legacy-token'

                with patch.object(run, 'start_app', side_effect=start), \
                        patch.object(run, 'docker', return_value=subprocess.CompletedProcess([], 0, 'true\ntrue\n', '')), \
                        patch.object(run, 'sql', return_value='2'), \
                        patch.object(run, 'migrations', return_value={}), \
                        patch.object(run, 'api', return_value={'id': invalid_id}) as api:
                    with self.assertRaisesRegex(RuntimeError, 'fixture group creation'):
                        run.exercise_shared_state(1, 'original', 'candidate-token')
                self.assertEqual(api.call_count, 1)
                self.assertEqual(api.call_args.args[1], '/api/v1/admin/groups')

    def test_preflight_preserves_an_existing_legacy_node(self):
        run = rehearsal.Rehearsal(self.args)

        def inspect(*args, **kwargs):
            if args[:2] == ('image', 'inspect') or args[-1] == run.prefix + '-legacy':
                return subprocess.CompletedProcess([], 0, 'existing', '')
            return subprocess.CompletedProcess([], 1, '', 'No such object')

        with patch.dict(os.environ, {'DOCKER_HOST': 'npipe:////./pipe/fixture', 'DOCKER_CONTEXT': ''}), \
                patch.object(run, 'docker', side_effect=inspect), patch.object(run, 'create') as create:
            with self.assertRaisesRegex(RuntimeError, 'existing rehearsal resource requires owner recovery'):
                run.preflight()
        create.assert_not_called()
        self.assertEqual(run.resources, [])

    def test_fresh_fixture_completes_existing_onboarding_before_admin_calls(self):
        run = rehearsal.Rehearsal(self.args)
        run.result['candidate_binary_sha256'] = 'fixture-digest'
        replies = [{'status': 'ok'}, {'access_token': 'synthetic-token'},
                   {'required': True, 'ack_phrase_en': 'fixture-phrase'}, {'required': False}]
        with patch.object(run, 'create', return_value='c' * 64), patch.object(run, 'api', side_effect=replies) as api, \
                patch.object(run, 'docker', return_value=subprocess.CompletedProcess([], 0, 'fixture-digest', '')):
            self.assertEqual(run.start_app(Path(self.args.candidate), 'baseline'), 'synthetic-token')
        self.assertEqual(api.call_args_list[-1].args, ('POST', '/api/v1/admin/compliance/accept',
                         {'language': 'en', 'phrase': 'fixture-phrase'}, 'synthetic-token'))
        self.assertTrue(run.result['stages'][0]['fixture_onboarding'])

    def test_wrong_running_binary_stops_before_admin_mutations(self):
        run = rehearsal.Rehearsal(self.args)
        run.result['candidate_binary_sha256'] = 'expected-digest'
        with patch.object(run, 'create', return_value='c' * 64), patch.object(run, 'api', return_value={'status': 'ok'}) as api, \
                patch.object(run, 'docker', return_value=subprocess.CompletedProcess([], 0, 'wrong-digest', '')):
            with self.assertRaisesRegex(RuntimeError, 'running binary identity mismatch'):
                run.start_app(Path(self.args.candidate), 'candidate')
        self.assertEqual(api.call_count, 1)
        self.assertEqual(run.result['stages'], [])

    def test_peer_onboarding_acknowledges_peer_not_primary(self):
        run = rehearsal.Rehearsal(self.args)
        run.app = 'c' * 64
        run.result['baseline_binary_sha256'] = 'baseline-digest'
        replies = [{'status': 'ok'}, {'access_token': 'synthetic-token'},
                   {'required': True, 'ack_phrase_en': 'fixture-phrase'}, {'required': False}]
        with patch.object(run, 'create', return_value='d' * 64), \
                patch.object(run, 'api', side_effect=replies) as api, \
                patch.object(run, 'docker', return_value=subprocess.CompletedProcess([], 0, 'baseline-digest', '')):
            run.start_app(run.baseline, 'baseline_overlap', name='peer')
        self.assertTrue(all(call.kwargs.get('app') == 'd' * 64 for call in api.call_args_list))
        self.assertEqual(run.app, 'c' * 64)

    def test_peer_startup_failure_reads_peer_logs_and_retains_identity(self):
        run = rehearsal.Rehearsal(self.args)
        run.app = 'c' * 64
        run.request_keys = ['synthetic-downstream-key']
        run.app_secrets = ['generated-code']
        secrets = [run.password, run.jwt, rehearsal.MIXED_KEY, *run.request_keys, *run.app_secrets]

        def docker(*args, **kwargs):
            if args[0] == 'inspect':
                return subprocess.CompletedProcess([], 0, 'false', '')
            return subprocess.CompletedProcess([], 0, ' '.join(secrets) + ' peer-failure', '')
        with patch.object(run, 'create', return_value='d' * 64), \
                patch.object(run, 'api', side_effect=RuntimeError('not started')), \
                patch.object(run, 'docker', side_effect=docker) as calls:
            with self.assertRaisesRegex(RuntimeError, 'startup failed at baseline_overlap'):
                run.start_app(run.baseline, 'baseline_overlap', name='peer')
        logs = [call for call in calls.call_args_list if call.args[0] == 'logs']
        self.assertEqual(logs[0].args[-1], 'd' * 64)
        self.assertIn('peer-failure', run.result['startup_log'])
        for secret in secrets:
            self.assertNotIn(secret, run.result['startup_log'])
        self.assertEqual(run.app, 'c' * 64)

    def test_request_overlap_configures_same_ceiling_without_changing_default_start(self):
        self.args.overlap_requests = True
        run = rehearsal.Rehearsal(self.args)
        run.result['candidate_binary_sha256'] = 'fixture-digest'
        with patch.object(run, 'create', return_value='c' * 64) as create, \
                patch.object(run, 'api', side_effect=[{'status':'ok'}, {'access_token':'fixture'}, {'required':False}]), \
                patch.object(run, 'docker', return_value=subprocess.CompletedProcess([], 0, 'fixture-digest', '')):
            run.start_app(Path(self.args.candidate), 'candidate')
        args = create.call_args.args
        self.assertIn('CONFIG_FILE=/app/data/rehearsal.yaml', args)
        self.assertIn('upstream_key_concurrency', args[-1])
        self.assertNotIn(rehearsal.MIXED_KEY, args[-1])
        self.assertTrue(args[-1].endswith("os.execv('/rehearsal-bin',['/rehearsal-bin'])"))
        self.assertFalse(run.result['mixed_version_isolation_verified'])

    def test_mixed_request_policy_enables_native_ws_only_inside_the_fixture(self):
        self.args.overlap_requests = True
        run = rehearsal.Rehearsal(self.args)
        run.result['candidate_binary_sha256'] = 'fixture-digest'
        with patch.object(run, 'create', return_value='c' * 64) as create, \
                patch.object(run, 'api', side_effect=[{'status':'ok'}, {'access_token':'fixture'}, {'required':False}]), \
                patch.object(run, 'docker', return_value=subprocess.CompletedProcess([], 0, 'fixture-digest', '')):
            run.start_app(Path(self.args.candidate), 'candidate')
        self.assertIn('mode_router_v2_enabled', create.call_args.args[-1],
                      'the mixed fixture must exercise native WS rather than HTTP fallback')
        self.assertIn('apikey_enabled', create.call_args.args[-1])

    def test_stream_credentials_are_stdin_only_and_request_identity_is_distinct(self):
        run = rehearsal.Rehearsal(self.args)
        with patch.object(run, 'docker', return_value=subprocess.CompletedProcess([], 0, '{"status":503}', '')) as docker:
            self.assertEqual(run.stream_request('c' * 64, 'synthetic-key', 'case-id'), {'status':503})
        self.assertNotIn('synthetic-key', repr(docker.call_args.args))
        self.assertEqual(json.loads(docker.call_args.kwargs['input']),
                         {'key':'synthetic-key','case':'case-id','cancel':False})

    def test_websocket_credentials_are_stdin_only_with_explicit_turn_count(self):
        run = rehearsal.Rehearsal(self.args)
        with patch.object(run, 'docker', return_value=subprocess.CompletedProcess([], 0, '{"status":101}', '')) as docker:
            self.assertEqual(run.stream_request('node', 'sensitive-key', 'ws-case', websocket=True, turns=2), {'status':101})
        self.assertNotIn('sensitive-key', repr(docker.call_args.args))
        self.assertEqual(json.loads(docker.call_args.kwargs['input']),
                         {'key':'sensitive-key','case':'ws-case','cancel':False,'websocket':True,'turns':2})

    def test_websocket_codec_bounds_and_masking(self):
        namespace = {}
        exec(rehearsal.WEBSOCKET_IO, namespace)
        for masked in (False, True):
            for size in (0, 125, 126, 65535, 65536):
                with self.subTest(masked=masked, size=size):
                    from unittest.mock import Mock
                    sock = Mock()
                    data = b'x' * size
                    namespace['ws_send'](sock, 1, data, masked)
                    self.assertEqual(namespace['ws_read'](io.BytesIO(sock.sendall.call_args.args[0]), masked), (1, data))
        for raw in (b'\x01\x00', b'\xc1\x00', b'\x81\x80', b'\x81\x7f'+(1048577).to_bytes(8, 'big'), b'\x89\x7e\x00\x7e'):
            with self.subTest(raw=raw), self.assertRaises((EOFError, ValueError)):
                namespace['ws_read'](io.BytesIO(raw), False)
        self.assertEqual(namespace['ws_accept']('dGhlIHNhbXBsZSBub25jZQ=='), 's3pPLMBiTxaQ9kYGzzhZRbK+xOo=')

    def test_native_websocket_fixture_roundtrip_and_continuation_are_real(self):
        import socket
        import threading
        namespace = {}
        code = rehearsal.REQUEST_UPSTREAM.replace("ThreadingHTTPServer(('0.0.0.0',8787),Handler).serve_forever()",
                                                   "server=ThreadingHTTPServer(('127.0.0.1',0),Handler)")
        exec(code, namespace)
        server = namespace['server']
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        connect = socket.create_connection
        try:
            for turns in (1, 2):
                stdout = io.StringIO()
                payload = {'key':'private-fixture-key','case':'fixture-ws','websocket':True,'turns':turns}
                with patch('sys.stdin', io.StringIO(json.dumps(payload))), patch('sys.stdout', stdout), \
                        patch('socket.create_connection', side_effect=lambda addr, **kwargs: connect(server.server_address, **kwargs)):
                    with self.assertRaises(SystemExit) as done:
                        exec(rehearsal.STREAM_CLIENT, {})
                self.assertEqual(done.exception.code, 0)
                result = json.loads(stdout.getvalue())
                self.assertEqual(result['status'], 101)
                self.assertEqual(result['completed'], turns)
                self.assertEqual(len(set(result['response_ids'])), turns)
                self.assertEqual(result['errors'], 0)
                self.assertEqual(result['close_code'], 0)
                self.assertNotIn('private-fixture-key', stdout.getvalue())
            self.assertEqual(namespace['state']['ws_calls'], 3)
            self.assertEqual(namespace['state']['ws_continuations'], 1)
            self.assertEqual(namespace['state']['peak'], 1)
            self.assertEqual(namespace['state']['active'], 0)
        finally:
            server.shutdown()
            server.server_close()
            thread.join(timeout=5)
        self.assertFalse(thread.is_alive())

    def test_native_websocket_client_cancels_before_accepting_terminal(self):
        import socket
        import threading
        import time
        namespace = {}
        code = rehearsal.REQUEST_UPSTREAM.replace("ThreadingHTTPServer(('0.0.0.0',8787),Handler).serve_forever()",
                                                   "server=ThreadingHTTPServer(('127.0.0.1',0),Handler)")
        exec(code, namespace)
        server = namespace['server']
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        connect = socket.create_connection
        cancelled_count = 0
        try:
            for cancel, usage_reported in ((True, True), ('abort', True), (True, False), ('abort', False)):
                with self.subTest(cancel=cancel, usage_reported=usage_reported):
                    with namespace['lock']:
                        namespace['state']['hold_next']=True
                        namespace['state']['partial_usage_next']=usage_reported
                        namespace['gate'].clear()
                    stdout = io.StringIO()
                    payload = {'key':'private-fixture-key','case':'cancel-fixture','websocket':True,'cancel':cancel}
                    with patch('sys.stdin', io.StringIO(json.dumps(payload))), patch('sys.stdout', stdout), \
                            patch('socket.create_connection', side_effect=lambda addr, **kwargs: connect(server.server_address, **kwargs)):
                        with self.assertRaises(SystemExit) as done:
                            exec(rehearsal.STREAM_CLIENT, {})
                    self.assertEqual(done.exception.code, 0)
                    result = json.loads(stdout.getvalue())
                    self.assertTrue(result['cancelled'], 'WebSocket cancellation must stop before accepting a completed terminal')
                    self.assertEqual(result['completed'], 0)
                    self.assertGreater(result['deltas'], 0)
                    self.assertTrue(result['active_response_id'].startswith('resp_rehearsal_'))
                    self.assertEqual(result['response_ids'], [])
                    self.assertNotIn('private-fixture-key', stdout.getvalue())
                    deadline = time.monotonic() + 3
                    while namespace['state']['active']:
                        self.assertLess(time.monotonic(), deadline, 'physical upstream stayed active after cancellation')
                        time.sleep(.01)
                    cancelled_count += 1
                    self.assertEqual(namespace['state']['ws_cancelled'], cancelled_count)
        finally:
            namespace['gate'].set()
            server.shutdown()
            server.server_close()
            thread.join(timeout=5)
        self.assertFalse(thread.is_alive())

    def test_native_websocket_heartbeats_do_not_exhaust_the_turn(self):
        import socket
        import threading
        namespace = {}
        code = rehearsal.REQUEST_UPSTREAM.replace("ThreadingHTTPServer(('0.0.0.0',8787),Handler).serve_forever()",
                                                   "server=ThreadingHTTPServer(('127.0.0.1',0),Handler)")
        code = code.replace("emit({'type':'response.output_text.delta','delta':'fixture OK'})",
                            "\n            for _ in range(120):ws_send(self.connection,9,b'heartbeat',False)\n            emit({'type':'response.output_text.delta','delta':'fixture OK'})")
        exec(code, namespace)
        server = namespace['server']
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        connect = socket.create_connection
        try:
            stdout = io.StringIO()
            payload = {'key':'private-fixture-key','case':'heartbeat-fixture','websocket':True}
            with patch('sys.stdin', io.StringIO(json.dumps(payload))), patch('sys.stdout', stdout), \
                    patch('socket.create_connection', side_effect=lambda addr, **kwargs: connect(server.server_address, **kwargs)):
                with self.assertRaises(SystemExit) as done:
                    exec(rehearsal.STREAM_CLIENT, {})
            self.assertEqual(done.exception.code, 0)
            result = json.loads(stdout.getvalue())
            self.assertEqual(result['completed'], 1)
            self.assertEqual(result['deltas'], 1)
            self.assertFalse(result['cancelled'])
        finally:
            server.shutdown()
            server.server_close()
            thread.join(timeout=5)
        self.assertFalse(thread.is_alive())

    def test_websocket_settlement_uses_upstream_turn_id_not_connection_id(self):
        run = rehearsal.Rehearsal(self.args)
        observed = {'usage':1,'claims':1,'quotes':1,'account':3,'group':4,'rate':.12,'input_tokens':16,'output_tokens':4,
                    'canonical_matches':True,'debit_matches':True}
        with patch.object(run, 'sql', return_value=json.dumps(observed)) as sql:
            run.verify_request_settlement('resp_fixture_1', 3, 4, .12, websocket=True)
        self.assertIn("request_id='resp_fixture_1'", sql.call_args.args[0])
        self.assertNotIn('client:resp_fixture_1', sql.call_args.args[0])

    def test_websocket_overlap_failed_state_never_claims_compatibility(self):
        run = rehearsal.Rehearsal(self.args)
        run.app = 'candidate'
        with patch.object(run, 'sql', return_value='{}'), patch.object(run, 'wait_request_state', side_effect=RuntimeError('fixture unavailable')):
            with self.assertRaisesRegex(RuntimeError, 'fixture unavailable'):
                run.exercise_websocket_overlap('peer', [], [], [], [])
        self.assertEqual(run.result['websocket_overlap']['status'], 'failed')
        self.assertFalse(run.result['mixed_version_isolation_verified'])

    def test_cancelled_websocket_settlement_keeps_only_observed_turn_usage(self):
        run = rehearsal.Rehearsal(self.args)
        observed = {'usage':1,'claims':1,'quotes':1,'account':3,'group':4,'rate':.12,'input_tokens':3,'output_tokens':2,
                    'canonical_matches':True,'debit_matches':True}
        with patch.object(run, 'sql', return_value=json.dumps(observed)):
            self.assertEqual(run.verify_request_settlement('resp_partial', 3, 4, .12, websocket=True,
                                                           input_tokens=3, output_tokens=2), observed)
            with self.assertRaisesRegex(RuntimeError, 'actual current upstream turn'):
                run.verify_request_settlement('resp_partial', 3, 4, .12, websocket=True)

    def test_unknown_websocket_usage_does_not_invent_settlement(self):
        run = rehearsal.Rehearsal(self.args)
        observed = {'usage':0,'claims':0,'quotes':0,'account':None,'group':None,'rate':None,
                    'input_tokens':None,'output_tokens':None,'canonical_matches':None,'debit_matches':None}
        with patch.object(run, 'sql', return_value=json.dumps(observed)) as sql:
            self.assertEqual(run.verify_request_settlement('resp_unknown', 3, 4, .12, websocket=True,
                                                           usage_reported=False), observed)
        self.assertIn("request_id='resp_unknown'", sql.call_args.args[0])
        self.assertNotIn('client:resp_unknown', sql.call_args.args[0])

    def test_unknown_websocket_usage_rejects_any_fabricated_billing_row(self):
        run = rehearsal.Rehearsal(self.args)
        for field in ('usage', 'claims', 'quotes'):
            with self.subTest(field=field):
                observed = {'usage':0,'claims':0,'quotes':0}
                observed[field] = 1
                with patch.object(run, 'sql', return_value=json.dumps(observed)):
                    with self.assertRaisesRegex(RuntimeError, 'unreported.*usage/claim/quote'):
                        run.verify_request_settlement('resp_unknown', 3, 4, .12, websocket=True,
                                                      usage_reported=False)

    def test_stream_client_observes_terminal_and_cancellation_without_echoing_credentials(self):
        from unittest.mock import MagicMock
        events = [b'data: {"type":"response.output_text.delta","delta":"fixture OK"}\n',
                  b'data: {"type":"response.completed"}\n']
        for cancel in (False, True):
            with self.subTest(cancel=cancel):
                response = MagicMock()
                response.__enter__.return_value = response
                response.status, response.headers = 200, {'x-client-request-id':'fixture-id'}
                response.__iter__.return_value = iter(events)
                stdout = io.StringIO()
                with patch('sys.stdin', io.StringIO(json.dumps({'key':'synthetic-sensitive-key','case':'fixture','cancel':cancel}))), \
                        patch('sys.stdout', stdout), patch('urllib.request.build_opener') as opener:
                    opener.return_value.open.return_value = response
                    exec(rehearsal.STREAM_CLIENT, {})
                observed = json.loads(stdout.getvalue())
                self.assertEqual(observed['cancelled'], cancel)
                self.assertEqual(observed['completed'], 0 if cancel else 1)
                self.assertEqual(observed['deltas'], 1)
                self.assertNotIn('synthetic-sensitive-key', stdout.getvalue())
                self.assertEqual(opener.return_value.open.call_args.kwargs['timeout'], 15)
                response.__exit__.assert_called_once()

    def test_stream_client_retains_typed_admission_error_not_private_body(self):
        from urllib.error import HTTPError
        body = json.dumps({'error':{'code':'upstream_key_admission_unavailable','message':'sensitive-body'}}).encode()
        error = HTTPError('http://127.0.0.1:8080/v1/responses',503,'unavailable',
                          {'x-client-request-id':'fixture-id'},io.BytesIO(body))
        stdout = io.StringIO()
        with patch('sys.stdin', io.StringIO(json.dumps({'key':'synthetic-key','case':'fixture'}))), \
                patch('sys.stdout', stdout), patch('urllib.request.build_opener') as opener:
            opener.return_value.open.side_effect = error
            exec(rehearsal.STREAM_CLIENT, {})
        observed = json.loads(stdout.getvalue())
        self.assertEqual(observed['status'], 503)
        self.assertEqual(observed['error_code'], 'upstream_key_admission_unavailable')
        self.assertEqual(observed['client_request_id'], 'fixture-id')
        self.assertNotIn('sensitive-body', stdout.getvalue())

    def test_missing_slot_observation_fails_with_bounded_nonsecret_state(self):
        run = rehearsal.Rehearsal(self.args)
        run.redis = 'redis'
        with patch.object(run, 'fixture_api', return_value={'active':0,'calls':0}), \
                patch.object(run, 'docker', return_value=subprocess.CompletedProcess([],0,'0','')), \
                patch.object(rehearsal.time, 'monotonic', side_effect=[0,16]):
            with self.assertRaisesRegex(RuntimeError, 'state did not converge.*expected_slots'):
                run.wait_request_state(active=1,slots=1,calls=1)
        failure = run.result['request_state_failure']
        self.assertEqual(failure['expected_slots'], 1)
        self.assertEqual(failure['expected_calls'], 1)
        self.assertEqual(failure['samples'], [{'elapsed_ms':16000,'active':0,'slots':0,'calls':0,
                                             'hold_next':None,'ws_cancelled':None}])
        self.assertNotIn(rehearsal.MIXED_KEY, json.dumps(failure))

    def test_settlement_rejects_bad_stream_before_sql(self):
        run = rehearsal.Rehearsal(self.args)
        good = {'status':200,'completed':1,'deltas':1,'errors':0,'cancelled':False,'client_request_id':'valid-id'}
        for field, value in [('status',503),('completed',0),('completed',2),('deltas',0),('errors',1),('cancelled',True),
                             ('client_request_id',"invalid' SQL")]:
            with self.subTest(field=field,value=value), patch.object(run, 'sql') as sql:
                with self.assertRaises(RuntimeError):
                    run.verify_stream_settlement(dict(good, **{field:value}), 3, 4, .12)
                sql.assert_not_called()

    def test_settlement_checks_unique_rows_price_and_debit_owner(self):
        run = rehearsal.Rehearsal(self.args)
        response = {'status':200,'completed':1,'deltas':1,'errors':0,'cancelled':False,'client_request_id':'valid-id'}
        observed = {'usage':1,'claims':1,'quotes':1,'account':3,'group':4,'rate':.12,'input_tokens':16,'output_tokens':4,
                    'canonical_matches':True,'debit_matches':True}
        with patch.object(run, 'sql', return_value=json.dumps(observed)):
            self.assertEqual(run.verify_stream_settlement(response, 3, 4, .12), observed)
        for field,value in [('usage',2),('claims',2),('quotes',2),('account',9),('group',9),('rate',.15),
                            ('canonical_matches',False),('debit_matches',False),('input_tokens',3),('output_tokens',2)]:
            with self.subTest(field=field), patch.object(run, 'sql', return_value=json.dumps(dict(observed, **{field:value}))):
                with self.assertRaises(RuntimeError):
                    run.verify_stream_settlement(response, 3, 4, .12)

    def test_team_settlement_requires_specific_team_and_no_personal_debit(self):
        run = rehearsal.Rehearsal(self.args)
        observed = {'usage':1, 'claims':1, 'quotes':1, 'account':3, 'group':4, 'rate':.12,
                    'input_tokens':16, 'output_tokens':4, 'canonical_matches':True, 'debit_matches':True}
        with patch.object(run, 'sql', return_value=json.dumps(observed)) as sql:
            run.verify_request_settlement('held', 3, 4, .12, team_id=7)
            self.assertIn('q.debited_team_id=7', sql.call_args.args[0])
            self.assertIn('q.debited_user_id IS NULL', sql.call_args.args[0])
            self.assertIn('k.team_id=7', sql.call_args.args[0])
        for invalid in (True, -1, 0, '7'):
            with self.subTest(team=invalid), patch.object(run, 'sql') as sql:
                with self.assertRaisesRegex(RuntimeError, 'team ID'):
                    run.verify_request_settlement('held', 3, 4, .12, team_id=invalid)
                sql.assert_not_called()
        with patch.object(run, 'sql', return_value=json.dumps(dict(observed, debit_matches=False))):
            with self.assertRaisesRegex(RuntimeError, 'debit attribution'):
                run.verify_request_settlement('held', 3, 4, .12, team_id=7)

    def test_team_overlap_stops_candidate_and_rejects_a_retained_lease(self):
        run = rehearsal.Rehearsal(self.args)
        run.app = 'primary'
        run.request_keys = ['first', 'second']
        def start(binary, stage, name):
            self.assertEqual(binary, Path(self.args.candidate).resolve())
            self.assertEqual(name, 'peer')
            run.result['stages'].append({'container_id':'candidate-peer'})
        with patch.object(run, 'start_app', side_effect=start), patch.object(run, 'stop_app') as stop, \
                patch.object(run, 'exercise_http_capacity'), patch.object(run, 'sql', return_value='1'):
            with self.assertRaisesRegex(RuntimeError, 'leases not drained'):
                run.exercise_team_overlap(7, 'team-fixture-key', [(1, 3, .12), (2, 4, .15)])
        stop.assert_called_once_with('candidate-peer')
        self.assertEqual(run.result['team_overlap']['status'], 'failed')
        self.assertNotIn('team-fixture-key', json.dumps(run.result))

    def test_team_http_counts_survive_rollback_and_read_only_stages(self):
        self.args.overlap_requests = True
        run = rehearsal.Rehearsal(self.args)
        run.result['historical_bill'] = {'row_count':1}
        run.result['team_overlap'] = {'status':'passed'}
        for stage in ('rollback', 'candidate_reupgrade', 'mixed_shared_state', 'mixed_l1_invalidation'):
            with self.subTest(stage=stage), patch.object(run, 'sql', return_value=json.dumps(
                    {'usage':47, 'claims':46, 'quotes':46})):
                run.verify_billing_counts(stage)
            with patch.object(run, 'sql', return_value=json.dumps({'usage':39, 'claims':38, 'quotes':38})):
                with self.assertRaisesRegex(RuntimeError, 'billing count mismatch'):
                    run.verify_billing_counts(stage)

    def test_request_overlap_failure_never_claims_full_mixed_compatibility_and_stops_peer(self):
        run = rehearsal.Rehearsal(self.args)
        run.app = 'c' * 64
        run.db, run.redis, run.upstream = 'db', 'redis', 'upstream'
        def start(*args, **kwargs):
            run.result['stages'].append({'container_id':'d' * 64})
        with patch.object(run, 'start_app', side_effect=start), patch.object(run, 'docker',
                return_value=subprocess.CompletedProcess([], 0, 'false', '')), patch.object(run, 'stop_app') as stop:
            with self.assertRaisesRegex(RuntimeError, 'both mixed-request instances'):
                run.exercise_request_overlap('synthetic-token')
        stop.assert_called_once_with('d' * 64)
        self.assertEqual(run.result['request_overlap']['status'], 'failed')
        self.assertFalse(run.result['mixed_version_isolation_verified'])

    def test_docker_timeout_does_not_echo_command_credentials(self):
        run = rehearsal.Rehearsal(self.args)
        run.endpoint = 'unix:///fixture.sock'
        with patch.object(subprocess, 'run', side_effect=subprocess.TimeoutExpired(['docker', run.password], 180)):
            with self.assertRaisesRegex(RuntimeError, 'Docker operation timed out') as error:
                run.docker('run', '--env', 'SECRET=' + run.password)
        self.assertNotIn(run.password, str(error.exception))

    def test_docker_failure_redacts_all_fixture_credentials_in_evidence(self):
        run = rehearsal.Rehearsal(self.args)
        run.endpoint = 'unix:///fixture.sock'
        run.request_keys = ['synthetic-downstream-key']
        run.app_secrets = ['generated-code', 'generated-basic', 'generated-access']
        values = [run.password, run.jwt, rehearsal.MIXED_KEY, *run.request_keys, *run.app_secrets]
        reply = subprocess.CompletedProcess([], 1, '', 'ValueError: ' + ' '.join(values))
        with patch.object(subprocess, 'run', return_value=reply):
            with self.assertRaisesRegex(RuntimeError, 'Docker operation failed: exec'):
                run.docker('exec', 'fixture-node')
        detail = json.dumps(run.result['docker_failure'])
        self.assertIn('ValueError', detail)
        for secret in values:
            self.assertNotIn(secret, detail)

    def test_generated_api_credentials_are_redacted_without_changing_the_response(self):
        run = rehearsal.Rehearsal(self.args)
        run.app = 'fixture'
        payload = dict(key='synthetic-key', access_token='test-access', refresh_token='test-refresh',
                       client_secret='test-secret')
        reply = json.dumps({'status': 200, 'data': {'code': 0, 'data': payload}})
        with patch.object(run, 'docker', return_value=subprocess.CompletedProcess([], 0, reply, '')):
            self.assertEqual(run.api('POST', '/fixture'), payload)
        self.assertEqual(run.redacted_tail(' '.join(payload.values()), 2000), ' '.join(['[redacted]'] * 4))

    def test_docker_redaction_precedes_log_truncation(self):
        run = rehearsal.Rehearsal(self.args)
        run.endpoint = 'unix:///fixture.sock'
        reply = subprocess.CompletedProcess([], 1, '', run.password + 'x' * 1992)
        with patch.object(subprocess, 'run', return_value=reply), self.assertRaises(RuntimeError):
            run.docker('exec', 'fixture-node')
        self.assertNotIn(run.password[-8:], run.result['docker_failure']['stderr_tail'])

    def test_cleanup_keeps_checking_ownership_after_docker_process_error(self):
        run = rehearsal.Rehearsal(self.args)
        run.resources = [('network', 'b' * 64), ('container', 'c' * 64)]
        missing = subprocess.CompletedProcess([], 1, '', 'No such network')
        with patch.object(run, 'docker', side_effect=[OSError('docker unavailable'), missing]):
            run.cleanup()
        self.assertEqual([item['removed'] for item in run.result['cleanup']], [False, True])

    def test_cleanup_uses_captured_ids_in_reverse_dependency_order(self):
        run = rehearsal.Rehearsal(self.args)
        run.resources = [('network', 'b' * 64), ('container', 'c' * 64)]
        def inspect(*args, **kwargs):
            return subprocess.CompletedProcess([], 0, f'{args[-1]} {run.owner} {run.run_id}', '')
        with patch.object(run, 'docker', side_effect=inspect) as docker:
            run.cleanup()
        removals = [call.args for call in docker.call_args_list if 'rm' in call.args]
        self.assertEqual(removals, [('rm', '-f', '-v', 'c' * 64), ('network', 'rm', 'b' * 64)])
        self.assertTrue(all(item['removed'] for item in run.result['cleanup']))

    def test_candidate_identity_mismatch_cleans_only_extracted_binary(self):
        with patch.object(rehearsal.Rehearsal, 'preflight'), patch.object(rehearsal.Rehearsal, 'version',
                return_value='commit: ' + 'b' * 40), patch.object(rehearsal.Rehearsal, 'exercise') as exercise:
            with self.assertRaisesRegex(RuntimeError, 'local rehearsal failed'):
                self.invoke()
        exercise.assert_not_called()
        self.assertTrue(Path(self.args.candidate).exists())
        self.assertFalse((Path(self.args.scratch) / 'baseline-sub2api').exists())
        result = json.loads(Path(self.args.output).read_text())
        self.assertEqual(result['error'], 'candidate binary source mismatch')
        self.assertFalse(result['passed'])


if __name__ == '__main__':
    unittest.main()
