"""tools/testwrapper.py against a real, tiny Go module with failing and flaky tests. Needs Go."""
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

    def wrap(self, *go_args, listed=(), extra=()):
        flaky_list = Path(self.markers.name, 'flaky.txt')
        flaky_list.write_text('# comment\n' + ''.join(f'{name} WHITEBOARD: known\n' for name in listed))
        env = {key: value for key, value in os.environ.items() if not key.startswith('GITHUB_')}
        env.update(MARKERS=self.markers.name, GOWORK='off', GOFLAGS='', GOTOOLCHAIN='local')
        result = subprocess.run([sys.executable, str(WRAPPER), '--flaky-list', str(flaky_list), *extra, 'go', 'test', *go_args],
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

    def test_unlisted_flaky_test_still_fails_and_only_it_runs_again(self):
        code, output = self.wrap('-count', '1', './flaky', './good', '-run', 'TestFlaky$|TestSteady|TestGood')
        self.assertEqual(code, 1, output)
        self.assertIn('FLAKY: example.test/fake/flaky.TestFlaky (failed, passed on rerun; NOT in tools/flaky-tests.txt', output)
        self.assertIn('first-run failure', output)
        self.assertIn('testwrapper: FAIL', output)
        self.assertEqual((self.runs('TestFlaky'), self.runs('TestSteady'), self.runs('TestGood')), (2, 1, 1))

    def test_listed_flaky_tests_pass_and_are_still_reported(self):
        saved = Path(self.markers.name, 'events', 'main.jsonl')
        code, output = self.wrap('-race=false', './flaky', listed=['example.test/fake/flaky.TestFlaky',
                                 'example.test/fake/flaky.TestFlakySub'], extra=['--save', str(saved)])
        self.assertEqual(code, 0, output)
        self.assertIn('FLAKY: example.test/fake/flaky.TestFlaky (failed, passed on rerun; listed: WHITEBOARD: known)', output)
        self.assertIn('FLAKY: example.test/fake/flaky.TestFlakySub ', output)
        events = [json.loads(line) for line in saved.read_text().splitlines()]
        self.assertEqual([e['Action'] for e in events if e.get('Test') == 'TestFlaky' and e['Action'] in ('pass', 'fail')],
                         ['fail', 'pass'])

    def test_one_listed_flaky_test_does_not_excuse_another(self):
        code, output = self.wrap('./flaky', listed=['example.test/fake/flaky.TestFlaky'])
        self.assertEqual(code, 1, output)
        self.assertIn('TestFlakySub (failed, passed on rerun; NOT in', output)

    def test_a_test_that_fails_twice_fails_even_when_listed(self):
        code, output = self.wrap('./broken', './flaky', listed=['example.test/fake/broken.TestAlwaysFails',
                                 'example.test/fake/flaky.TestFlaky', 'example.test/fake/flaky.TestFlakySub'])
        self.assertEqual(code, 1, output)
        self.assertIn('FAILED TWICE: example.test/fake/broken.TestAlwaysFails', output)
        self.assertIn('FLAKY: example.test/fake/flaky.TestFlaky ', output)
        self.assertEqual(self.runs('TestAlwaysFails'), 2, 'rerun exactly once')

    def test_panic_is_not_retried_or_excused(self):
        code, output = self.wrap('./panics', listed=['example.test/fake/panics.TestPanics'])
        self.assertNotEqual(code, 0, output)
        self.assertIn('FAILED: example.test/fake/panics: panic (not retried)', output)
        self.assertIn('boom', output)
        self.assertNotIn('rerunning', output)

    def test_package_failure_without_a_failing_test_fails(self):
        code, output = self.wrap('./mainfails')
        self.assertNotEqual(code, 0, output)
        self.assertIn('failed without a failing test (not retried)', output)

    def test_build_failure_fails_even_beside_a_listed_flaky_test(self):
        code, output = self.wrap('./nobuild', './flaky', listed=['example.test/fake/flaky.TestFlaky',
                                 'example.test/fake/flaky.TestFlakySub'])
        self.assertNotEqual(code, 0, output)
        self.assertIn('did not build', output)
        self.assertIn('undefined', output)

    def test_bad_go_test_arguments_fail(self):
        code, output = self.wrap('-no-such-flag=1', './good')
        self.assertNotEqual(code, 0, output)

    def test_a_flaky_list_line_without_a_reason_is_refused(self):
        flaky_list = Path(self.markers.name, 'bad.txt')
        flaky_list.write_text('example.test/fake/flaky.TestFlaky\n')
        code, output = self.wrap('./good', extra=['--flaky-list', str(flaky_list)])
        self.assertNotEqual(code, 0, output)
        self.assertIn('issue or reason', output)
        self.assertEqual(self.runs('TestGood'), 0)


class CheckedInListTests(unittest.TestCase):
    def test_the_checked_in_list_parses(self):
        sys.dont_write_bytecode = True
        import importlib.util
        spec = importlib.util.spec_from_file_location('testwrapper', WRAPPER)
        wrapper = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(wrapper)
        wrapper.read_flaky_list(WRAPPER.with_name('flaky-tests.txt'))

    def test_rerun_keeps_build_flags_and_replaces_the_selection(self):
        sys.dont_write_bytecode = True
        import importlib.util
        spec = importlib.util.spec_from_file_location('testwrapper', WRAPPER)
        wrapper = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(wrapper)
        items, tail = wrapper.parse(['-race', '-count', '3', '-exec', 'x.exe -elevated', '-run=^TestA', '-skip', 'B',
                                     '-tags=topology', '-coverprofile', 'c.out', './...', '-timeout', '5m', '-args', '-run', 'z'])
        self.assertEqual(wrapper.rerun_command(['go', 'test'], items, tail, 'm/p', {'TestB', 'TestA'}),
                         ['go', 'test', '-json', '-race', '-exec', 'x.exe -elevated', '-skip', 'B', '-tags=topology',
                          '-timeout', '5m', '-count=1', '-run', '^(TestA|TestB)$', 'm/p', '-args', '-run', 'z'])


if __name__ == '__main__':
    unittest.main()
