"""tools/ci/testwrapper.py against a real, tiny Go module with failing and flaky tests. Needs Go."""
import json
import os
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

WRAPPER = Path(__file__).with_name('testwrapper.py')

# once(t, name) is true only the first time in a test's life: the marker file survives into the rerun.
HELPERS = '''package %s

import (
	"os"
	"path/filepath"
	"testing"
)

func once(t *testing.T, name string) bool {
	marker := filepath.Join(os.Getenv("MARKERS"), name)
	if _, err := os.Stat(marker); err == nil {
		return false
	}
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return true
}

// ran appends one line per execution, so the test can count what ran again.
func ran(t *testing.T, name string) {
	f, err := os.OpenFile(filepath.Join(os.Getenv("MARKERS"), "ran-"+name), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	f.WriteString("x\\n")
}
'''

PACKAGES = {
    'good': 'func TestGood(t *testing.T) { ran(t, "TestGood") }',
    'flaky': '''func TestFlaky(t *testing.T) {
	ran(t, "TestFlaky")
	if once(t, "flaky") {
		t.Fatal("first-run failure")
	}
}
func TestSteady(t *testing.T) { ran(t, "TestSteady") }
func TestFlakySub(t *testing.T) {
	t.Run("leaf", func(t *testing.T) {
		if once(t, "sub") {
			t.Fatal("first-run subtest failure")
		}
	})
}''',
    'broken': 'func TestAlwaysFails(t *testing.T) { ran(t, "TestAlwaysFails"); t.Fatal("always") }',
    'changing': '''func TestChangingFailure(t *testing.T) {
	ran(t, "TestChangingFailure")
	b, _ := os.ReadFile(os.Getenv("MARKERS") + "/ran-TestChangingFailure")
	t.Fatalf("failure %d", len(b))
}''',
    # The panic ends the binary: TestAfterPanic never runs the first time, so no rerun can clear the package.
    'panics': '''func TestPanics(t *testing.T) {
	if once(t, "panic") {
		panic("boom")
	}
}
func TestAfterPanic(t *testing.T) { ran(t, "TestAfterPanic") }''',
    'mainfails': '''func TestMain(m *testing.M) { m.Run(); os.Exit(3) }
func TestFine(t *testing.T) {}''',
    'nobuild': 'func TestNoBuild(t *testing.T) { undefined() }',
    # Fails every time through the race detector; ran() counts the executions.
    'racemix': '''func TestFlakyBeside(t *testing.T) {
	ran(t, "TestFlakyBeside")
	if once(t, "beside") {
		t.Fatal("first-run failure")
	}
}
func TestRacyBeside(t *testing.T) {
	x, done := 0, make(chan bool)
	go func() { x++; done <- true }()
	x++
	<-done
}''',
    'racy': '''func TestRacy(t *testing.T) {
	ran(t, "TestRacy")
	x, done := 0, make(chan bool)
	go func() { x++; done <- true }()
	x++
	<-done
}''',
}


@unittest.skipUnless(shutil.which('go'), 'needs go')
class WrapperTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.module = tempfile.TemporaryDirectory()
        root = Path(cls.module.name)
        (root / 'go.mod').write_text('module example.test/fake\n\ngo 1.22\n')
        for name, body in PACKAGES.items():
            (root / name).mkdir()
            (root / name / 'helpers_test.go').write_text(HELPERS % name)
            (root / name / 'a_test.go').write_text(f'package {name}\n\nimport (\n\t"os"\n\t"testing"\n)\n\nvar _ = os.Exit\n\n{body}\n')

    @classmethod
    def tearDownClass(cls):
        cls.module.cleanup()

    def setUp(self):
        self.markers = tempfile.TemporaryDirectory()
        self.addCleanup(self.markers.cleanup)

    def wrap(self, *go_args, extra=(), env_extra=None):
        env = {key: value for key, value in os.environ.items() if not key.startswith(('GITHUB_', 'CIRCLE_'))}
        env.update(MARKERS=self.markers.name, GOWORK='off', GOFLAGS='', GOTOOLCHAIN='local', PB_FLAKY_DIR=self.markers.name + '/flaky-out',
                   PB_TESTWRAPPER_MAX_RETRIES='3', PB_TESTWRAPPER_MIN_RETRIES='1')
        env.update(env_extra or {})
        result = subprocess.run([sys.executable, str(WRAPPER), *extra, 'go', 'test', *go_args],
                                cwd=self.module.name, env=env, capture_output=True, text=True, timeout=600)
        return result.returncode, result.stdout + result.stderr

    def runs(self, test):
        path = Path(self.markers.name, 'ran-' + test)
        return len(path.read_text().splitlines()) if path.exists() else 0

    def test_passing_run_passes_without_a_summary(self):
        code, output = self.wrap('-count=1', './good')
        self.assertEqual(code, 0, output)
        self.assertNotIn('testwrapper', output)
        self.assertEqual(self.runs('TestGood'), 1)

    def test_a_flaky_test_runs_again_alone_is_recorded_and_fails_the_run(self):
        saved = Path(self.markers.name, 'events', 'main.jsonl')
        code, output = self.wrap('-count', '1', './flaky', './good', '-run', 'TestFlaky|TestSteady|TestGood', extra=['--save', str(saved)])
        self.assertEqual(code, 1, output)
        self.assertIn('FLAKY: example.test/fake/flaky.TestFlaky (failed, passed on retry 1)', output)
        self.assertIn('FLAKY: example.test/fake/flaky.TestFlakySub ', output)
        self.assertIn('first-run failure', output)
        self.assertIn('testwrapper: FAIL', output)
        self.assertEqual((self.runs('TestFlaky'), self.runs('TestSteady'), self.runs('TestGood')), (2, 1, 1))
        events = [json.loads(line) for line in saved.read_text().splitlines()]
        self.assertEqual([e['Action'] for e in events if e.get('Test') == 'TestFlaky' and e['Action'] in ('pass', 'fail')], ['fail', 'pass'])
        records = [json.loads(line) for line in Path(self.markers.name, 'flaky-out', 'flaky.jsonl').read_text().splitlines()]
        self.assertEqual(sorted(r['test'] for r in records), ['example.test/fake/flaky.TestFlaky', 'example.test/fake/flaky.TestFlakySub'])
        self.assertIn('first-run failure', next(r for r in records if r['test'].endswith('.TestFlaky'))['output'])

    def test_a_test_that_never_passes_stops_after_three_equal_failures(self):
        code, output = self.wrap('./broken', './flaky')
        self.assertEqual(code, 1, output)
        self.assertIn('FAILED: example.test/fake/broken.TestAlwaysFails (failed, and failed or did not run on 2 retries)', output)
        self.assertIn('FLAKY: example.test/fake/flaky.TestFlaky ', output)
        self.assertEqual(self.runs('TestAlwaysFails'), 3, 'the first run and 2 equal retries')

    def test_failure_key_ignores_timestamps_and_durations(self):
        sys.dont_write_bytecode = True
        import importlib.util
        spec = importlib.util.spec_from_file_location('testwrapper', WRAPPER)
        wrapper = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(wrapper)
        # Different-length prefixes (as when OUTPUT_KEPT slices long goose output at a shifted offset) still match.
        a = 'truncated-prefix-a\n' + 'x\n' * 20 + '2026/12/28 06:00:59 OK   1215.sql (3.39ms)\n    a_test.go:10: boom\n--- FAIL: TestX (15.07s)\n'
        b = 'b\n' + 'x\n' * 20 + '2026/12/28 06:01:15 OK   1215.sql (14.02ms)\n    a_test.go:10: boom\n--- FAIL: TestX (14.84s)\n'
        self.assertEqual(wrapper.failure_key(a), wrapper.failure_key(b))

    def test_changing_failures_retry_up_to_max_retries(self):
        code, output = self.wrap('./changing')
        self.assertEqual(code, 1, output)
        self.assertIn('FAILED: example.test/fake/changing.TestChangingFailure (failed, and failed or did not run on 3 retries)', output)
        self.assertEqual(self.runs('TestChangingFailure'), 4, 'the first run and 3 retries')

    def test_zero_max_retries_fails_a_failing_test_without_running_it_again(self):  # the e2e job: a retry cannot fit CircleCI's 60 min
        code, output = self.wrap('./broken', env_extra={'PB_TESTWRAPPER_MAX_RETRIES': '0'})
        self.assertEqual(code, 1, output)
        self.assertIn('FAILED: example.test/fake/broken.TestAlwaysFails (failed, and failed or did not run on 0 retries)', output)
        self.assertEqual(self.runs('TestAlwaysFails'), 1)

    def test_a_data_race_is_never_retried(self):
        code, output = self.wrap('-race', './racy')
        self.assertEqual(code, 1, output)
        self.assertIn('data race (never retried)', output)
        self.assertEqual(self.runs('TestRacy'), 1)
        self.assertFalse(Path(self.markers.name, 'flaky-out').exists())

    def test_a_race_in_the_package_stops_the_retries_of_its_other_failed_tests(self):
        code, output = self.wrap('-race', './racemix')
        self.assertEqual(code, 1, output)
        self.assertIn('example.test/fake/racemix.TestFlakyBeside: data race (never retried)', output)
        self.assertEqual(self.runs('TestFlakyBeside'), 1)

    def test_panic_is_not_retried_or_excused(self):
        code, output = self.wrap('./panics')
        self.assertNotEqual(code, 0, output)
        self.assertIn('FAILED: example.test/fake/panics: panic (not retried)', output)
        self.assertIn('boom', output)
        self.assertNotIn('rerunning', output)

    def test_package_failure_without_a_failing_test_fails(self):
        code, output = self.wrap('./mainfails')
        self.assertNotEqual(code, 0, output)
        self.assertIn('failed without a failing test (not retried)', output)

    def test_build_failure_fails_even_beside_a_flaky_test(self):
        code, output = self.wrap('./nobuild', './flaky')
        self.assertNotEqual(code, 0, output)
        self.assertIn('did not build', output)
        self.assertIn('undefined', output)

    def test_bad_go_test_arguments_fail(self):
        code, output = self.wrap('-no-such-flag=1', './good')
        self.assertNotEqual(code, 0, output)


class CommandTests(unittest.TestCase):
    def test_a_package_killed_by_a_signal_is_not_excused_by_a_failing_test_that_passes_on_retry(self):
        sys.dont_write_bytecode = True
        import importlib.util
        spec = importlib.util.spec_from_file_location('testwrapper', WRAPPER)
        wrapper = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(wrapper)
        result = wrapper.Result()
        for event in ({'Action': 'run', 'Package': 'm/p', 'Test': 'TestA'}, {'Action': 'fail', 'Package': 'm/p', 'Test': 'TestA'},
                      {'Action': 'output', 'Package': 'm/p', 'Output': 'signal: killed\n'}, {'Action': 'fail', 'Package': 'm/p'}):
            result.add(event)
        result.finish()
        self.assertEqual(result.broken, {'m/p': 'panic'})

    def test_a_failing_tests_output_survives_a_later_pass_of_the_same_test_in_the_stream(self):
        sys.dont_write_bytecode = True
        import importlib.util
        spec = importlib.util.spec_from_file_location('testwrapper', WRAPPER)
        wrapper = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(wrapper)
        result = wrapper.Result()
        base = {'Package': 'm/p', 'Test': 'TestA'}
        for event in ({'Action': 'run'}, {'Action': 'output', 'Output': 'boom\n'}, {'Action': 'fail', 'Elapsed': 2},
                      {'Action': 'run'}, {'Action': 'output', 'Output': 'fine\n'}, {'Action': 'pass', 'Elapsed': 1}):
            result.add({**base, **event})
        self.assertEqual(result.failure, {('m/p', 'TestA'): 'boom\n'})
        self.assertEqual(result.output, {})

    def test_a_runtime_crash_banner_after_the_tests_is_not_excused(self):
        sys.dont_write_bytecode = True
        import importlib.util
        spec = importlib.util.spec_from_file_location('testwrapper', WRAPPER)
        wrapper = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(wrapper)
        result = wrapper.Result()
        for event in ({'Action': 'run', 'Package': 'm/p', 'Test': 'TestA'}, {'Action': 'fail', 'Package': 'm/p', 'Test': 'TestA'},
                      {'Action': 'output', 'Package': 'm/p', 'Output': 'SIGSEGV: segmentation violation\n'}, {'Action': 'fail', 'Package': 'm/p'}):
            result.add(event)
        result.finish()
        self.assertEqual(result.broken, {'m/p': 'panic'})

    def test_a_first_failure_longer_than_the_retry_budget_still_gets_a_cut_off_retry(self):
        sys.dont_write_bytecode = True
        import importlib.util
        import time
        spec = importlib.util.spec_from_file_location('testwrapper', WRAPPER)
        wrapper = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(wrapper)
        first = wrapper.Result()
        first.seconds[('m/p', 'TestA')] = 450  # 1.5 x 450 s does not fit the 600 s the whole run may spend retrying
        commands = []
        def fake_run(command, printer, saved):
            commands.append(command)
            again = wrapper.Result()
            again.passed.add(('m/p', 'TestA'))
            return again
        wrapper.run = fake_run
        attempts, passed = wrapper.retry(['go', 'test'], [], [], 'm/p', 'TestA', first, False, None, time.monotonic() + 600)
        self.assertEqual((attempts, passed), (1, True))
        timeout = next(t for t in commands[0] if t.startswith('-timeout='))
        self.assertLessEqual(int(timeout[len('-timeout='):-1]), 600)

    def test_rerun_keeps_build_flags_and_replaces_the_selection(self):
        sys.dont_write_bytecode = True
        import importlib.util
        spec = importlib.util.spec_from_file_location('testwrapper', WRAPPER)
        wrapper = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(wrapper)
        items, tail = wrapper.parse(['-race', '-count', '3', '-exec', 'x.exe -elevated', '-run=^TestA', '-skip', 'B',
                                     '-tags=topology', '-coverprofile', 'c.out', './...', '-timeout', '5m', '-args', '-run', 'z'])
        self.assertEqual(wrapper.rerun_command(['go', 'test'], items, tail, 'm/p', 'TestA', 45),
                         ['go', 'test', '-json', '-race', '-exec', 'x.exe -elevated', '-skip', 'B', '-tags=topology',
                          '-timeout=45s', '-count=1', '-run', '^TestA$', 'm/p', '-args', '-run', 'z'])
        self.assertEqual([wrapper.attempt_timeout(t) for t in (0, 40, 1000)], [30, 60, 1500])
        self.assertEqual([wrapper.attempt_timeout(t, 10) for t in (0, 40)], [10, 10])  # never longer than the caller's own -timeout
        self.assertEqual([wrapper.go_duration(t) for t in ('15m', '1h30m', '500ms', '0', 'x', '')], [900, 5400, 0.5, 0, None, None])
        items, tail = wrapper.parse(['-timeout', '10m', './...', '-args', '-test.timeout=5m', '-test.run', 'X'])
        self.assertEqual(wrapper.caller_timeout(items, tail), 300)
        self.assertEqual(wrapper.without_timeout(tail), ['-args', '-test.run', 'X'])
        self.assertIsNone(wrapper.caller_timeout(*wrapper.parse(['-timeout=0', './...'])))
        # A retry keeps the subtests the caller selected (an e2e shard's cells), only under the failed test.
        for selection, want in (
                ('TestE2ECore/update-matrix/(S5_|S9_)', '^TestE2ECore$/update-matrix/(S5_|S9_)'),
                ('^TestE2ECore$/update-matrix/[/|]x', '^TestE2ECore$/update-matrix/[/|]x'),
                ('TestE2ECore/a|TestOther/b|Core/c', '^TestE2ECore$/a|^TestE2ECore$/c'),
                ('TestE2ECore/a|TestE2ECore', '^TestE2ECore$'),
                ('TestOther/a', '^TestE2ECore$'),
                ('^TestE2ECore$', '^TestE2ECore$')):
            for flags in (['-run', selection], ['-run=' + selection], ['-test.run', selection]):
                self.assertEqual(wrapper.rerun_pattern(wrapper.parse(flags + ['./...'])[0], 'TestE2ECore'), want, flags)


if __name__ == '__main__':
    unittest.main()
