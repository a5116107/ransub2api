import importlib.util
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location('sync_upstream', Path(__file__).with_name('sync_upstream.py'))
sync = importlib.util.module_from_spec(spec)
spec.loader.exec_module(sync)


class SyncUpstreamTest(unittest.TestCase):
    def test_command_failure_reports_sanitized_stderr(self):
        diagnostic = ('remote: refusing workflow update with token fixture-secret '
                      'https://user:password@github.com/repo ghp_example github_pat_example')
        with patch.dict(os.environ, {'GH_TOKEN': 'fixture-secret'}), patch.object(
                sync.subprocess, 'run', return_value=subprocess.CompletedProcess([], 1, '', diagnostic)):
            with self.assertRaises(RuntimeError) as error:
                sync.command('git', 'push', 'origin', 'fixture')
        message = str(error.exception)
        self.assertIn('refusing workflow update', message)
        for secret in ('fixture-secret', 'password', 'ghp_example', 'github_pat_example'):
            self.assertNotIn(secret, message)

    def test_expected_nonzero_command_remains_inspectable(self):
        with patch.object(sync.subprocess, 'run', return_value=subprocess.CompletedProcess([], 1, '', 'conflict')):
            self.assertEqual(sync.command('git', 'merge-tree', check=False).returncode, 1)

    def test_actions_checkout_remote_without_git_suffix_is_accepted(self):
        responses = [
            {'full_name': sync.REPOSITORY, 'default_branch': sync.BASE},
            {'tag_name': 'v2.21.0', 'draft': False, 'prerelease': False}
        ]
        results = [subprocess.CompletedProcess([], 0, 'https://github.com/a5116107/ransub2api\n'),
                   subprocess.CompletedProcess([], 0, ''), subprocess.CompletedProcess([], 0, 'a' * 40),
                   subprocess.CompletedProcess([], 0, ''), subprocess.CompletedProcess([], 0, 'b' * 40)]
        with patch.object(sync, 'github', side_effect=responses), patch.object(sync, 'git', side_effect=results), patch.object(sync, 'integration_status', return_value='conflicts'):
            result = sync.sync(dry_run=True)
        self.assertEqual(result['status'], 'conflicts')
        self.assertTrue(result['dry_run'])

    def test_real_merge_preview_retains_custom_head_and_files(self):
        with tempfile.TemporaryDirectory() as directory:
            previous = Path.cwd()
            try:
                os.chdir(directory)
                sync.git('init', '-b', 'production')
                sync.git('config', 'user.name', 'Release Test Fixture')
                sync.git('config', 'user.email', 'fixture@example.invalid')
                Path('shared').write_text('base\n')
                sync.git('add', 'shared')
                sync.git('commit', '-m', 'base')
                sync.git('checkout', '-b', 'upstream')
                Path('shared').write_text('upstream\n')
                sync.git('commit', '-am', 'upstream change')
                source = sync.git('rev-parse', 'HEAD').stdout.strip()
                sync.git('checkout', 'production')
                Path('custom').write_text('retained custom feature\n')
                sync.git('add', 'custom')
                sync.git('commit', '-m', 'custom feature')
                base = sync.git('rev-parse', 'HEAD').stdout.strip()
                self.assertEqual(sync.integration_status(base, source), 'ready_for_review')
                self.assertEqual(sync.git('rev-parse', 'HEAD').stdout.strip(), base)
                self.assertEqual(Path('shared').read_text(), 'base\n')
                Path('shared').write_text('custom behavior\n')
                sync.git('commit', '-am', 'custom behavior')
                base = sync.git('rev-parse', 'HEAD').stdout.strip()
                self.assertEqual(sync.integration_status(base, source), 'conflicts')
                self.assertEqual(Path('custom').read_text(), 'retained custom feature\n')
                self.assertEqual(Path('shared').read_text(), 'custom behavior\n')
                self.assertEqual(sync.git('status', '--porcelain').stdout, '')
            finally:
                os.chdir(previous)

    def test_local_sync_does_not_push_upstream_code_with_user_credentials(self):
        responses = [
            {'full_name': sync.REPOSITORY, 'default_branch': sync.BASE},
            {'tag_name': 'v2.21.0', 'draft': False, 'prerelease': False}
        ]
        results = [subprocess.CompletedProcess([], 0, 'https://github.com/a5116107/ransub2api\n'),
                   subprocess.CompletedProcess([], 0, ''), subprocess.CompletedProcess([], 0, 'a' * 40),
                   subprocess.CompletedProcess([], 0, ''), subprocess.CompletedProcess([], 0, 'b' * 40)]
        with patch.dict(os.environ, {}, clear=True), patch.object(sync, 'github', side_effect=responses), patch.object(sync, 'git', side_effect=results) as git, patch.object(sync, 'integration_status', return_value='conflicts'):
            with self.assertRaisesRegex(ValueError, 'workflow_dispatch'):
                sync.sync()
        self.assertFalse(any(call.args[0] == 'push' for call in git.call_args_list))

    def test_pending_candidate_does_not_advertise_unmerged_release(self):
        url = 'https://github.com/a5116107/ransub2api/pull/19'
        existing = {'number': 19, 'url': 'https://api.github.com/repos/a5116107/ransub2api/pulls/19',
                    'html_url': url, 'head': {'sha': 'd' * 40}, 'title': 'chore: integrate upstream v2.29.6 [skip ci]',
                    'body': 'Keep the custom billing checks.'}
        results = [subprocess.CompletedProcess([], 0, value) for value in (
            'https://github.com/a5116107/ransub2api\n', '', 'a' * 40, '', 'b' * 40, '')]
        responses = [{'full_name': sync.REPOSITORY, 'default_branch': sync.BASE}, {'tag_name': 'v2.29.6'},
                     [existing], {}]
        with patch.dict(os.environ, {'GITHUB_ACTIONS': 'true'}), \
                patch.object(sync, 'git', side_effect=results) as git, \
                patch.object(sync, 'integration_status', return_value='conflicts'), \
                patch.object(sync, 'tracking_candidate', return_value='c' * 40), \
                patch.object(sync, 'review_candidate', return_value=(sync.INTEGRATION, 'd' * 40, 'requires_integration', False)), \
                patch.object(sync, 'github', side_effect=responses) as github:
            result = sync.sync()
        self.assertEqual(result['pull_request'], url)
        self.assertEqual([c.args for c in git.call_args_list if c.args[0] == 'push'],
                         [('push', 'origin', 'c' * 40 + ':refs/heads/' + sync.TRACKING)])
        changes, = [c.args for c in github.call_args_list if c.args[0] != 'GET']
        self.assertEqual(changes[:2], ('PATCH', f'repos/{sync.REPOSITORY}/pulls/19'))
        self.assertNotIn('v2.29.6', changes[2]['title'])
        for text in ('requires_integration', 'v2.29.6', 'b' * 40, 'c' * 40, 'd' * 40, existing['body']):
            self.assertIn(text, changes[2]['body'])
        self.assertNotIn('application sources match', changes[2]['body'])

    def review_snapshot(self):
        return {'tag': 'v2.29.6', 'upstream_sha': 'b' * 40, 'tracking_sha': 'c' * 40, 'base_sha': 'a' * 40,
                'review_head': sync.INTEGRATION, 'candidate_sha': 'd' * 40,
                'upstream_in_candidate': False, 'status': 'requires_integration'}

    def test_legacy_review_migrates_once_and_keeps_manual_edits(self):
        result = self.review_snapshot()
        legacy = (f'Upstream: {sync.UPSTREAM} v2.29.5\n\nPinned upstream commit: `{"1" * 40}`\n\n'
                  f'Custom base at preview: `{"2" * 40}`\n\nMerge preview: **conflicts**.\n\n'
                  f'Review branch: `{sync.INTEGRATION}` at `{"3" * 40}`; pinned upstream included: `False`.\n\n'
                  'Owner workflow policy is retained; application sources match the pinned upstream. '
                  'An unmerged prepared candidate is never overwritten. An already merged candidate yields to the new tracking tip.')
        review = {'title': 'Reviewed billing changes', 'head': {'sha': result['candidate_sha']},
                  'body': 'Notes above\r\n' + legacy.replace('\n', '\r\n') + '\r\nNotes below'}
        changes = sync.review_changes(result, review)
        self.assertEqual(set(changes), {'body'})
        self.assertTrue(changes['body'].startswith('Notes above\r\n'))
        self.assertTrue(changes['body'].endswith('\r\nNotes below'))
        self.assertNotIn('v2.29.5', changes['body'])
        self.assertNotIn('application sources match', changes['body'])
        review.update(changes)
        self.assertEqual(sync.review_changes(result, review), {})
        result.update(tag='v2.29.7', tracking_sha='e' * 40)
        updated = sync.review_changes(result, review)
        self.assertNotIn('title', updated)
        self.assertNotIn('v2.29.6', updated['body'])
        self.assertEqual(updated['body'].count(sync.REVIEW_START), 1)
        self.assertIn('Notes below', updated['body'])

    def test_only_tracking_sources_are_described_as_mirrored(self):
        result = self.review_snapshot()
        review = dict(sync.review_changes(result), head={'sha': result['candidate_sha']})
        self.assertNotIn(result['tag'], review['title'])
        result.update(upstream_in_candidate=True, status='ready_for_review')
        changes = sync.review_changes(result, review)
        self.assertIn(result['tag'], changes['title'])
        self.assertNotIn('mirrors upstream', changes['body'])
        self.assertNotIn('requires_integration', changes['body'])
        result.update(review_head=sync.TRACKING, candidate_sha=result['tracking_sha'])
        self.assertIn('mirrors upstream', sync.review_changes(result)['body'])

    def test_changed_head_or_broken_markers_stop_review_edits(self):
        result = self.review_snapshot()
        with self.assertRaisesRegex(RuntimeError, 'review branch changed'):
            sync.review_changes(result, {'head': {'sha': 'e' * 40}})
        for body in (sync.REVIEW_START, sync.REVIEW_END + sync.REVIEW_START, sync.REVIEW_START * 2 + sync.REVIEW_END):
            with self.subTest(body=body), self.assertRaisesRegex(ValueError, 'ambiguous'):
                sync.review_changes(result, {'body': body, 'head': {'sha': result['candidate_sha']}})

    def test_failed_ancestry_check_stops_before_preview(self):
        with patch.object(sync, 'git', return_value=subprocess.CompletedProcess([], 128, '')) as git:
            with self.assertRaisesRegex(RuntimeError, 'ancestry'):
                sync.integration_status('base', 'source')
            self.assertEqual(git.call_count, 1)

    def test_integrated_release_does_not_preview_or_publish(self):
        with patch.object(sync, 'git', return_value=subprocess.CompletedProcess([], 0, '')) as git:
            self.assertEqual(sync.integration_status('custom', 'source'), 'integrated')
            self.assertEqual(git.call_count, 1)

    def test_clean_merge_and_conflicts_are_both_review_only(self):
        for code, status in ((0, 'ready_for_review'), (1, 'conflicts')):
            with self.subTest(status=status), patch.object(sync, 'git', side_effect=[
                subprocess.CompletedProcess([], 1, ''), subprocess.CompletedProcess([], code, '')]):
                self.assertEqual(sync.integration_status('custom', 'source'), status)

    def test_preview_error_is_not_confused_with_merge_conflicts(self):
        with patch.object(sync, 'git', side_effect=[
            subprocess.CompletedProcess([], 1, ''), subprocess.CompletedProcess([], 128, '')]):
            with self.assertRaises(RuntimeError):
                sync.integration_status('custom', 'source')

    def test_rejects_wrong_default_branch_before_mutation(self):
        with patch.object(sync, 'github', return_value={'full_name': sync.REPOSITORY, 'default_branch': 'wrong'}), patch.object(sync, 'git') as git:
            with self.assertRaises(ValueError):
                sync.sync()
            git.assert_not_called()

    def test_rejects_wrong_push_remote(self):
        with patch.object(sync, 'github', return_value={'full_name': sync.REPOSITORY, 'default_branch': sync.BASE}), patch.object(sync, 'git', return_value=subprocess.CompletedProcess([], 0, 'https://github.com/ranxi2001/sub2api.git')) as git:
            with self.assertRaises(ValueError):
                sync.sync()
            self.assertEqual(git.call_count, 1)

    def test_resolved_integration_is_reused_without_overwriting_tracking(self):
        sha = 'c' * 40
        calls = [subprocess.CompletedProcess([], 0, sha + '\trefs/heads/integration/upstream-stable\n'),
                 subprocess.CompletedProcess([], 0, ''), subprocess.CompletedProcess([], 0, sha),
                 subprocess.CompletedProcess([], 0, '')]
        with patch.object(sync, 'git', side_effect=calls) as git, patch.object(sync, 'integration_status', return_value='ready_for_review'):
            self.assertEqual(sync.review_candidate('base', 'source', 'conflicts'),
                             (sync.INTEGRATION, sha, 'ready_for_review', True))
        self.assertFalse(any(c.args[0] == 'push' for c in git.call_args_list))

    def test_new_release_marks_existing_candidate_pending_instead_of_replacing_it(self):
        sha = 'c' * 40
        calls = [subprocess.CompletedProcess([], 0, sha + '\trefs/heads/integration/upstream-stable\n'),
                 subprocess.CompletedProcess([], 0, ''), subprocess.CompletedProcess([], 0, sha),
                 subprocess.CompletedProcess([], 1, ''), subprocess.CompletedProcess([], 1, '')]
        with patch.object(sync, 'git', side_effect=calls), patch.object(sync, 'integration_status') as preview:
            self.assertEqual(sync.review_candidate('base', 'new-source', 'conflicts'),
                             (sync.INTEGRATION, sha, 'requires_integration', False))
            preview.assert_not_called()

    def test_already_merged_candidate_yields_to_new_tracking_tip(self):
        calls = [subprocess.CompletedProcess([], 0, 'old\trefs/heads/integration/upstream-stable\n'),
                 subprocess.CompletedProcess([], 0, ''), subprocess.CompletedProcess([], 0, 'old'),
                 subprocess.CompletedProcess([], 1, ''), subprocess.CompletedProcess([], 0, '')]
        with patch.object(sync, 'git', side_effect=calls):
            self.assertEqual(sync.review_candidate('base', 'new-source', 'conflicts'),
                             (sync.TRACKING, 'new-source', 'conflicts', True))

    def test_tracking_retains_workflows_and_upstream_ancestry_without_touching_checkout(self):
        with tempfile.TemporaryDirectory() as directory:
            previous = Path.cwd()
            try:
                os.chdir(directory)
                sync.git('init', '-b', 'production')
                sync.git('config', 'user.name', 'Release Test Fixture')
                sync.git('config', 'user.email', 'fixture@example.invalid')
                workflows = Path('.github/workflows')
                workflows.mkdir(parents=True)
                (workflows / 'ci.yml').write_text('on: push\n')
                Path('app').write_text('old\n')
                sync.git('add', '.')
                sync.git('commit', '-m', 'upstream old')
                old = sync.git('rev-parse', 'HEAD').stdout.strip()
                sync.git('branch', sync.TRACKING)
                sync.git('checkout', '-b', 'incoming')
                Path('app').write_text('new\n')
                (workflows / 'new.yml').write_text('on: push\n')
                sync.git('add', '.')
                sync.git('commit', '-m', 'upstream new')
                source = sync.git('rev-parse', 'HEAD').stdout.strip()
                sync.git('checkout', 'production')
                (workflows / 'ci.yml').write_text('on: workflow_dispatch\n')
                sync.git('commit', '-am', 'owner workflow policy')
                base = sync.git('rev-parse', 'HEAD').stdout.strip()
                sync.git('remote', 'add', 'origin', '.')
                with self.assertRaisesRegex(ValueError, 'bootstrap-tracking'):
                    sync.tracking_candidate(base, source, 'v1.0.1')
                candidate = sync.tracking_candidate(base, source, 'v1.0.1', bootstrap=True)
                self.assertEqual(sync.git('show', f'{candidate}:app').stdout, 'new\n')
                self.assertEqual(sync.git('diff', '--name-only', base, candidate, '--', '.github/workflows').stdout, '')
                self.assertEqual(sync.git('merge-base', '--is-ancestor', old, candidate).returncode, 0)
                self.assertEqual(sync.git('merge-base', '--is-ancestor', source, candidate).returncode, 0)
                self.assertEqual(sync.git('status', '--porcelain').stdout, '')
                self.assertEqual(Path('app').read_text(), 'old\n')
                sync.git('update-ref', f'refs/heads/{sync.TRACKING}', candidate)
                self.assertEqual(sync.tracking_candidate(base, source, 'v1.0.1'), candidate)
                sync.git('checkout', 'incoming')
                Path('app').write_text('newer\n')
                sync.git('commit', '-am', 'next upstream')
                newer = sync.git('rev-parse', 'HEAD').stdout.strip()
                sync.git('checkout', 'production')
                following = sync.tracking_candidate(base, newer, 'v1.0.2')
                self.assertEqual(sync.git('diff', '--name-only', candidate, following, '--', '.github/workflows').stdout, '')
                self.assertEqual(sync.git('diff', '--name-only', newer, following, '--', '.', ':!.github/workflows').stdout, '')
                self.assertEqual(sync.git('status', '--porcelain').stdout, '')
            finally:
                os.chdir(previous)

    def test_no_prepared_candidate_retains_pure_upstream_review(self):
        with patch.object(sync, 'git', return_value=subprocess.CompletedProcess([], 0, '')):
            self.assertEqual(sync.review_candidate('base', 'source', 'conflicts'),
                             (sync.TRACKING, 'source', 'conflicts', True))

    def test_workflow_has_no_build_release_or_merge_step(self):
        text = (Path(__file__).parents[1] / 'workflows/sync-upstream.yml').read_text(encoding='utf-8')
        self.assertIn('23 */6 * * *', text)
        self.assertIn('ref: production', text)
        self.assertIn('token: ${{ github.token }}', text)
        self.assertIn('GH_TOKEN: ${{ github.token }}', text)
        self.assertNotIn('pull_request_target', text)
        for executable in ('go test', 'pnpm', 'git merge ', 'gh pr merge', 'goreleaser'):
            self.assertNotIn(executable, text)


if __name__ == '__main__':
    unittest.main()
