"""Triage: a run's failures grouped by signature, from each cell's own evidence only. No devices, no
external service: the tracker lookup command in the output is recorded, never run."""
import contextlib
import gzip
import hashlib
import io
import json
import os
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest import mock

from e2e import __main__ as cli
from e2e.core import runner, triage
from e2e.platforms import base, pblogs

PRISTINE_SYSTEM_DIRECTORIES = pblogs.SYSTEM_DIRECTORIES  # NamedLogPulls patches it to () for its fake home
PRISTINE_LOOSE_LOGS = pblogs.LOOSE_LOGS

REF_A = 'support_11111111-2222-3333-4444-555555555555'
REF_B = 'support_99999999-8888-7777-6666-555555555555'
SECRET = 'pbat_abcdefgh12345678'


def admin_line(ref, machine, hostname):
    return (f'16:52:42Z step failed in cleanup: cleanup: pb uninstall leaves nothing behind: '
            f'{machine}: pb uninstall exited 1: {{"schema_version":"1.0","ok":false,'
            f'"error":{{"code":"operation_failed","category":"local_io",'
            f'"message":"This needs an administrator. Run: sudo -- /usr/local/bin/pb uninstall '
            f"--confirmation 'UNINSTALL PAPERBOAT' --hostname {hostname} --json --yes\","
            f'"support_reference":"{ref}"}}}}')


class NormaliseAndClassify(unittest.TestCase):
    def test_ids_times_paths_durations_ports_and_versions_are_stripped_but_stable_words_stay(self):
        line = ('2026-12-11T15:42:24Z machine-linuxpool-37-d8f8 pb config set '
                f'--hostname az-box-c894fd829cd {REF_A} /home/ubuntu/e2e-runs/run-99/G-01/linux/1 '
                '/tmp/pb-new-57fd13 C:\\Users\\alice\\x.tmp https://h.example.test:50331/x '
                'after 60.7s localhost:50331 2026.12.11.0 ' + 'a' * 40 +
                ' unknown service operation "browser-domain"')
        out = triage.normalise(line)
        for gone in (REF_A, 'linuxpool-37', 'az-box-c894', 'e2e-runs', '/tmp/pb-new', 'alice',
                     '60.7s', '50331', '2026.12.11', 'a' * 40, '2026-12-11'):
            self.assertNotIn(gone, out)
        self.assertIn('unknown service operation "browser-domain"', out)
        self.assertIn('<machine>', out)
        self.assertIn('after <dur>', out)

    def test_same_signature_for_cells_that_differ_only_by_ids(self):
        one = admin_line(REF_A, 'machine-linuxpool-37-d8f8', 'az-box-aaaa1111')
        two = admin_line(REF_B, 'machine-circlepool-3-b59d', 'az-box-bbbb2222')
        self.assertEqual(triage.signature_text(one), triage.signature_text(two))
        self.assertEqual(triage.signature_id(triage.signature_text(one)),
                         triage.signature_id(triage.signature_text(two)))
        self.assertNotEqual(triage.signature_text(one),
                            triage.signature_text('pb: cause: unknown service operation "browser-domain"'))
        self.assertEqual(triage.signature_id(triage.signature_text(one)),
                         'sig-' + hashlib.sha1(triage.signature_text(one).encode()).hexdigest()[:12])

    def test_class_guesses_for_the_stacked_runs_real_lines(self):
        cases = [
            (admin_line(REF_A, 'machine-linuxpool-37-d8f8', 'az-box-c894fd829cd'), 'FAIL', 'cleanup', 'harness'),
            ('pb: cause: unknown service operation "browser-domain"', 'FAIL', '', 'product'),
            ('e2e.core.verdict.CheckFailed: pb daemon start exited 1: '
             f'Support reference: {REF_A}.', 'FAIL', 'pb daemon start', 'product'),
            ('CheckFailed: after the clean stop (pb service stop), Offline must show within 10s: '
             'account: Offline only after 60.7s; cli_list: Offline only after 60.9s', 'FAIL', 'Offline', 'product'),
            ('CellTimeout: deadline reached (signal 14)', 'SETUP-FAIL',
             'setup: claim a fresh windows device for machine\nqueued for 1 Windows host(s)', 'infra'),
            ('setup: claim a linux runner\nqueued for 1 Linux host(s) at once, holding 0', 'SETUP-FAIL', '', 'infra'),
            ('linuxpool: only 0 of 80 machines are free (linuxpool.sh list)', 'SETUP-FAIL', '', 'infra'),
            ('ssh: connect to host winpool-11 port 22: Connection refused', 'SETUP-FAIL', '', 'infra'),
            ('SetupError: winpool-11 does not answer over ssh', 'SETUP-FAIL', '', 'infra'),
            ('SetupError: E2E_BUILD_BROKEN does not name the broken update candidate host-exits',
             'SETUP-FAIL', '', 'harness'),
            ('Traceback (most recent call last):\n  File "/home/ubuntu/x/e2e/core/foo.py", line 1\n'
             "KeyError: 'wording'", 'FAIL', '', 'harness'),
            ('CheckFailed: stale expected wording: console says "hello there friend"', 'FAIL', '', 'harness'),
            ('CheckFailed: the page title was blue', 'FAIL', '', 'unclassified'),
        ]
        for text, verdict, step, want in cases:
            with self.subTest(text=text[:40]):
                self.assertEqual(triage.classify(text, verdict, step)[0], want)


def put(path, body):
    path.parent.mkdir(parents=True, exist_ok=True)
    if isinstance(body, bytes):
        path.write_bytes(body)
    else:
        path.write_text(body)


def cell(run_dir, test_id, platform, copy, verdict, step='', reason='', failed=None, transcript='',
         evidence=None, attempt=1, refs=None):
    directory = Path(run_dir) / test_id / platform / str(copy)
    if attempt > 1:
        directory = directory / f'attempt-{attempt}'
    put(directory / 'result.json', json.dumps({
        'id': test_id, 'platform': platform, 'copy': copy, 'attempt': attempt, 'verdict': verdict,
        'step': step, 'reason': reason, 'failed_steps': failed or [], 'support_refs': refs or [],
        'devices': [], 'directory': str(directory)}) + '\n')
    if transcript:
        put(directory / 'transcript.log', transcript)
    for name, body in (evidence or {}).items():
        put(directory / 'evidence' / name, body)
    return directory


class SyntheticRun(unittest.TestCase):
    def setUp(self):
        self.run_dir = Path(tempfile.mkdtemp())
        self.addCleanup(lambda: shutil.rmtree(self.run_dir, ignore_errors=True))

    def test_groups_by_signature_skips_pass_reads_gz_and_plain_and_never_prints_secrets(self):
        one = admin_line(REF_A, 'machine-linuxpool-37-d8f8', 'az-box-aaaa1111')
        two = admin_line(REF_B, 'machine-circlepool-3-b59d', 'az-box-bbbb2222')
        cell(self.run_dir, 'G-01', 'linux', 1, 'FAIL', step='cleanup: pb uninstall leaves nothing behind',
             reason=one, failed=[{'step': 'cleanup: pb uninstall leaves nothing behind', 'reason': one}],
             transcript=f'step: cleanup\n{one}\n',
             evidence={'server.log': f'quiet\nserver line {REF_A} machine-linuxpool-37-d8f8 failed\n',
                       'tracker-events.json': json.dumps({'events': [{'ref': REF_A}]}) + '\n',
                       'machine-linuxpool-37-d8f8.diagnostics.log': f'error token {SECRET} exploded\n'},
             refs=[REF_A])
        cell(self.run_dir, 'G-02', 'windows', 1, 'FAIL', step='cleanup: pb uninstall leaves nothing behind',
             reason=two, failed=[{'step': 'cleanup: pb uninstall leaves nothing behind', 'reason': two}],
             transcript=f'{two}\n',
             evidence={'server.log.gz': gzip.compress(
                 f'janitor line\nedge line {REF_B} refused\n'.encode())},
             refs=[REF_B])
        cell(self.run_dir, 'G-03', 'linux', 1, 'PASS', transcript='CheckFailed: not really, it passed\n')
        cell(self.run_dir, 'G-04', 'linux', 1, 'SETUP-FAIL', step='setup: claim a fresh windows device for machine',
             reason='CellTimeout: deadline reached (signal 14)',
             transcript=('15:00:01Z setup: claim a fresh windows device for machine\n'
                         '15:00:02Z queued for 1 Windows host(s) at once, holding 0\n'
                         '15:00:03Z step "winpool.sh start 1 2": exit 1: only 0 of 30 machines are free\n'
                         'Traceback (most recent call last):\n'
                         '  File "/home/ubuntu/x/e2e/core/cell.py", line 54, in expire\n'
                         'e2e.core.cell.CellTimeout: deadline reached (signal 14)\n'))
        cell(self.run_dir, 'G-05', 'linux', 2, 'FAIL', step='first attempt',
             reason='CheckFailed: first attempt broke',
             transcript='e2e.core.verdict.CheckFailed: first attempt broke\n')
        cell(self.run_dir, 'G-05', 'linux', 2, 'FAIL', step='second attempt',
             reason='CheckFailed: second attempt broke differently',
             transcript='e2e.core.verdict.CheckFailed: second attempt broke differently\n', attempt=2)
        cell(self.run_dir, 'G-06', 'linux', 1, 'PROVISIONAL', step='setup',
             reason='SetupError: no build here',
             transcript='Traceback (most recent call last):\n'
                        'e2e.core.verdict.SetupError: no build here\n')
        out = Path(tempfile.mkdtemp())
        self.addCleanup(lambda: shutil.rmtree(out, ignore_errors=True))
        with contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(cli.main(['triage', str(self.run_dir), '--out', str(out)]), 0)
        document = json.loads((out / 'triage.json').read_text())
        markdown = (out / 'triage.md').read_text()
        self.assertEqual(document['non_pass_cells'], 6, 'the PASS cell is ignored, every attempt counts')
        self.assertNotIn('G-03', json.dumps(document))
        top = document['signatures'][0]
        self.assertEqual(len(top['cells']), 2, 'most cells first: the administrator signature groups two rows')
        self.assertEqual(top['class_guess'], 'harness')
        self.assertIn('This needs an administrator', top['normalised'])
        self.assertEqual(sorted(cell['label'] for cell in top['cells']),
                         ['G-01 linux #1', 'G-02 windows #1'])
        by_label = {cell['label']: cell for item in document['signatures'] for cell in item['cells']}
        self.assertIn('evidence/server.log', by_label['G-01 linux #1']['evidence_paths'][0] +
                      str(by_label['G-01 linux #1']['server_matches']))  # plain log, by support ref
        self.assertTrue(any(match['file'].endswith('server.log.gz')
                            for match in by_label['G-02 windows #1']['server_matches']),
                        'the gzipped server log is read too')
        self.assertIn('found in collected tracker-events.json', by_label['G-01 linux #1']['tracker']['status'])
        not_queried = by_label['G-02 windows #1']['tracker']
        self.assertEqual(not_queried['status'], 'not queried')
        self.assertIn('pb-glitchtip-ro', not_queried['lookup_command'])
        self.assertIn(REF_B, not_queried['lookup_command'])
        timeout_cell = by_label['G-04 linux #1']
        self.assertEqual(timeout_cell['class_guess'], 'infra')
        self.assertTrue(any('queued for' in item['text'] for item in timeout_cell['timeout_context']),
                        'a timeout shows what it was waiting on')
        self.assertIn('G-05 linux #2 attempt-2', by_label)
        self.assertEqual(by_label['G-06 linux #1']['verdict'], 'PROVISIONAL')
        for secret_text in (SECRET,):
            self.assertNotIn(secret_text, markdown + json.dumps(document))
        for item in document['signatures']:
            for one_cell in item['cells']:
                self.assertFalse(one_cell['decisive']['file'].startswith('/'), 'evidence paths are relative')
        self.assertLess(markdown.index('| Signature |'), markdown.index(f"## {top['signature']}"),
                        'the short table comes first')


class AutoTriage(unittest.TestCase):
    def test_a_triage_failure_never_raises_out_of_a_run(self):
        run_dir = Path(tempfile.mkdtemp())
        self.addCleanup(lambda: shutil.rmtree(run_dir, ignore_errors=True))
        (run_dir / 'report.md').write_text('report\n')
        records = [{'id': 'G-12', 'platform': 'linux', 'copy': 1, 'verdict': 'PASS'}]
        args = mock.Mock(jobs=1, azure='', preclaim=False)
        with mock.patch.object(runner, 'run', lambda *a, **k: records), \
                mock.patch('e2e.fixtures.azure.held', lambda *a, **k: contextlib.nullcontext([])), \
                mock.patch('e2e.core.triage.write_triage', side_effect=RuntimeError('boom')), \
                contextlib.redirect_stdout(io.StringIO()) as captured:
            code = cli.run_cells([], 'run', run_dir, run_dir / 'manifest.json', args, {})
        self.assertEqual(code, 0, 'the verdict and exit code stand')
        self.assertIn('triage failed: RuntimeError: boom', captured.getvalue())


class NamedLogPulls(unittest.TestCase):
    """The daemon's named failure files are in the collected set on every platform, before any removal."""

    def setUp(self):
        self.home = Path(tempfile.mkdtemp()) / 'home'
        self.addCleanup(lambda: shutil.rmtree(self.home.parent, ignore_errors=True))
        for directory in (self.home / 'Library/Logs/Paperboat',
                          self.home / '.local/state/paperboat/runtime/diagnostics',
                          self.home / '.local/state/paperboat/machineguard-control'):
            directory.mkdir(parents=True)
        (self.home / 'Library/Logs/Paperboat/paperboatd.log').write_text('daemon started\n')
        (self.home / '.local/state/paperboat/runtime/hostd-startup-error.log').write_text('hostd could not start\n')
        (self.home / '.local/state/paperboat/runtime/diagnostics/last-unexpected-failure.txt').write_text(
            'unexpected: config exploded\n')
        (self.home / '.local/state/paperboat/last-unexpected-failure.txt').write_text(
            'unexpected outside diagnostics\n')
        (self.home / '.local/state/paperboat/machineguard-control/start-failure.txt').write_text(
            'guard could not start: no socket\n')
        for name, value in (('HOMES', '"$HOME"'), ('SYSTEM_DIRECTORIES', ()), ('LOOSE_LOGS', ())):
            patcher = mock.patch.object(pblogs, name, value)
            patcher.start()
            self.addCleanup(patcher.stop)

    def run_read(self, script):
        done = subprocess.run(['sh', '-c', pblogs.posix_wrap(script)], capture_output=True, text=True,
                              timeout=60, env=dict(os.environ, HOME=str(self.home)))
        text, failed = pblogs.posix_result(base.Result(done.returncode, done.stdout, done.stderr))
        self.assertEqual(failed, '', done.stdout)
        return text

    def test_posix_logs_pull_paperboatd_hostd_and_the_named_failure_files(self):
        logs = self.run_read(pblogs.log_files_script())
        for wanted in ('daemon started', 'hostd could not start', 'guard could not start: no socket',
                       'unexpected outside diagnostics', 'start-failure.txt', 'paperboatd.log'):
            self.assertIn(wanted, logs)
        diagnostics = self.run_read(pblogs.diagnostics_script())
        self.assertIn('unexpected: config exploded', diagnostics)
        self.assertIn('last-unexpected-failure.txt', diagnostics)

    def test_windows_scripts_and_the_guard_directory_name_the_same_files(self):
        scripts = '\n'.join(pblogs.windows_scripts().values())
        for name in ('last-unexpected-failure.txt', 'last-daemon-failure.txt', 'last-diagnostics-failure.txt',
                     'last-setup-failure.json', 'start-failure.txt'):
            self.assertIn(name, scripts)
        self.assertIn('/run/paperboat-machineguard', PRISTINE_SYSTEM_DIRECTORIES)
        self.assertIn('/run/paperboat-machineguard/start-failure.txt', PRISTINE_LOOSE_LOGS)


if __name__ == '__main__':
    unittest.main()
