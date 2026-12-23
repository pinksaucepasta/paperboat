"""G-48 (Free plan and size limits): the pure checks, the burst parsing, the device scripts, and the row's shape, with no devices."""
import json
import pathlib
import re
import unittest

from e2e.core import meta, platforms as P
from e2e.fixtures import smoke_g48 as S

ROW = pathlib.Path(__file__).resolve().parents[1] / 'suites' / 'golden' / 'g48_plan_limits.py'


def burst_line(*results):
    return json.dumps({'check': 'signin-burst', 'results': [list(item) for item in results]})


class Row(unittest.TestCase):
    def test_registered_on_linux_with_one_device_and_sabotage_switches(self):
        test = meta.load('G-48')
        self.assertIn('G-48', meta.IDS)
        self.assertEqual(tuple(test.platforms), (P.LINUX,))
        self.assertEqual(tuple(test.needs), ('account', 'devices:1'))
        self.assertEqual(set(test.breaks), {'machine-offline', 'small-file-not-pushed', 'burst-skipped'})

    def test_the_sign_in_burst_is_the_last_step(self):
        steps = re.findall(r"t\.step\('([^']*)'", ROW.read_text())
        self.assertIn('sign-in', steps[-1])
        self.assertEqual(len(steps), len(set(steps)))

    def test_the_free_plan_check_is_wrapped_not_ported(self):
        source = ROW.read_text()
        self.assertIn("smokerun.stage(machine, 'free_plan')", source)
        self.assertIn("'free_plan', [machine.name], 'free-plan'", source)


class Refusals(unittest.TestCase):
    def test_accepted_is_a_problem(self):
        self.assertIn('accepted', S.refusal_problem(0, 'TCP and UDP tunnels need Pro'))

    def test_a_clean_refusal_is_not_a_problem(self):
        self.assertEqual(S.refusal_problem(1, 'TCP and UDP tunnels need Pro. Or run them on your own edge.'), '')

    def test_a_raw_go_error_is_a_problem_even_on_a_refusal(self):
        for leak in ('panic: runtime error', 'dial tcp 10.0.0.1:443', 'pq: duplicate key', 'goroutine 1 [running]'):
            self.assertIn('leaked', S.refusal_problem(1, leak), leak)


class Burst(unittest.TestCase):
    def test_the_first_limited_request_is_found_with_its_retry_after(self):
        output = 'noise\n' + burst_line([200, None, ''], [200, None, ''], [429, '2', '{"code":"rate_limited"}'])
        found = S.parse_burst(output)
        self.assertEqual(found, {'index': 2, 'retry_after': '2', 'rate_limited': True})

    def test_no_limited_request_is_none(self):
        self.assertIsNone(S.parse_burst(burst_line([200, None, ''], [503, None, 'busy'])))

    def test_a_429_that_is_not_rate_limited_is_reported_as_such(self):
        self.assertFalse(S.parse_burst(burst_line([429, '60', 'slow down']))['rate_limited'])

    def test_missing_result_line_is_an_error(self):
        with self.assertRaises(ValueError):
            S.parse_burst('python3: no module\n')

    def test_retry_after_is_whole_seconds_of_at_least_one(self):
        self.assertTrue(S.retry_after_ok('2'))
        self.assertTrue(S.retry_after_ok('1'))
        for bad in (None, '0', 'soon', '1.5', ''):
            self.assertFalse(S.retry_after_ok(bad), bad)

    def test_the_device_script_compiles_and_names_the_route_pieces(self):
        script = S.burst_script('https://example.test/v1/auth/workos/state')
        compile(script, 'burst', 'exec')
        self.assertIn('range(15)', script)
        self.assertIn('https://example.test/v1/auth/workos/state', script)


class Sizes(unittest.TestCase):
    def test_the_files_sit_either_side_of_the_five_mebibyte_limit(self):
        self.assertLess(S.OK_BYTES, 5 << 20)
        self.assertEqual(S.BIG_BYTES, (5 << 20) + 1)

    def test_the_env_name_is_129_bytes_and_the_value_is_one_over_256_kib(self):
        self.assertEqual(len(S.NAME_129.encode()), 129)
        self.assertEqual(len(S.VALUE_OVER.encode()), (256 << 10) + 1)

    def test_the_preview_ttl_is_over_the_24_hour_maximum(self):
        self.assertEqual(S.TTL_OVER, '25h')


class Scripts(unittest.TestCase):
    def test_the_repository_holds_the_big_file_and_the_small_one_only_when_asked(self):
        full = S.repo_script('/x/g48')
        self.assertIn('git add cfg/big.bin cfg/ok.bin;', full)
        without = S.repo_script('/x/g48', ok=False)
        self.assertIn('git add cfg/big.bin;', without)
        self.assertNotIn('git add cfg/big.bin cfg/ok.bin', without)

    def test_the_machine_file_pulls_both_files_into_out(self):
        data = json.loads(S.machine_file('repo-1', '/x/out'))
        self.assertEqual(data['pull'], {'repository_id': 'repo-1'})
        self.assertEqual(data['paths']['cfg/ok.bin']['local_path'], '/x/out/ok.bin')
        self.assertEqual(data['paths']['cfg/big.bin']['local_path'], '/x/out/big.bin')


if __name__ == '__main__':
    unittest.main()
