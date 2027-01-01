"""recordings_lifecycle.py's exec recording phase, against a fake pb: what it asserts and what it refuses."""
import json
import shlex
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest import mock

import recordings_lifecycle as rl

LISTED = {'id': 'rec_1', 'kind': 'exec', 'exit_code': 3, 'run_as': 'ubuntu', 'command_sealed': 'c2VhbGVk', 'state': 'ended'}


def cast(events):
    return '\n'.join([json.dumps({'version': 2}), *map(json.dumps, events)]) + '\n'


class Fake:
    """Replaces the pb calls: the exec's exit and --json events, the listing and the export text."""

    def __init__(self, tag, code=3, trigger='manual', item=None, events=None, played=None):
        self.out, self.err = 'PB_EXEC_OUT_' + tag, 'PB_EXEC_ERR_' + tag
        self.code, self.trigger = code, trigger
        self.item = {**LISTED, 'command': None, **(item or {})}
        self.events = events if events is not None else [[0.1, 'o', self.out + '\r\n'], [0.2, 'o', self.err + '\r\n'], [0.3, 'm', 'exited 3']]
        self.played = played if played is not None else self.out + '\n' + self.err + '\n'
        self.argv = None

    def run_exec(self, binary, *args, **kwargs):
        self.argv = args[args.index('--') + 1:]
        assert args.index('--record') < args.index('--json') < args.index('--')  # the flags are pb's, not the remote command's
        lines = [json.dumps({'event': 'started', 'recording': {'id': 'rec_1', 'trigger': self.trigger}}), json.dumps({'event': 'exited'})]
        return subprocess.CompletedProcess([], self.code, stdout='\n'.join(lines) + '\n', stderr='')

    def patches(self, directory, windows=False):
        item = dict(self.item, command=shlex.join(['sh', '-c', 'echo %s; echo %s >&2; exit 3' % (self.out, self.err)]) if not self.item.get('command') else self.item['command'])
        return (mock.patch.object(rl, 'command_result', self.run_exec), mock.patch.object(rl, 'target_is_windows', return_value=windows),
                mock.patch.object(rl, 'finished', return_value=item), mock.patch.object(rl, 'export_text', return_value=cast(self.events)),
                mock.patch.object(rl, 'played_text', return_value=self.played))


def run(fake, replay=True):
    with tempfile.TemporaryDirectory() as directory, mock.patch.object(rl.uuid, 'uuid4') as uid:
        uid.return_value.hex = fake.out.removeprefix('PB_EXEC_OUT_') + '0' * 32
        patches = fake.patches(directory)
        for p in patches:
            p.start()
        try:
            return rl.phase_exec('team', 'box', Path(directory), replay)
        finally:
            mock.patch.stopall()


class PhaseExec(unittest.TestCase):
    def test_a_recorded_run_passes(self):
        self.assertEqual(run(Fake('abcdef0123')), 'rec_1')

    def test_without_replay_the_listing_alone_is_checked(self):
        self.assertEqual(run(Fake('abcdef0123', events=[]), replay=False), 'rec_1')

    def test_the_command_exit_code_is_the_commands(self):
        with self.assertRaisesRegex(RuntimeError, 'exited 0, want'):
            run(Fake('abcdef0123', code=0))

    def test_a_run_the_rule_recorded_is_not_a_manual_one(self):
        with self.assertRaisesRegex(RuntimeError, 'manual recording'):
            run(Fake('abcdef0123', trigger='rule'))

    def test_the_list_item_needs_kind_exit_code_run_as_and_sealed_command(self):
        for bad in ({'kind': 'terminal'}, {'exit_code': None}, {'run_as': ''}, {'command_sealed': None}):
            with self.assertRaisesRegex(RuntimeError, 'lacks kind exec'):
                run(Fake('abcdef0123', item=bad))

    def test_an_error_event_is_refused(self):
        events = [[0.1, 'o', 'PB_EXEC_OUT_abcdef0123'], [0.2, 'e', 'PB_EXEC_ERR_abcdef0123'], [0.3, 'm', 'exited 3']]
        with self.assertRaisesRegex(RuntimeError, 'other than o, r and m'):
            run(Fake('abcdef0123', events=events))

    def test_stderr_must_be_recorded_as_output(self):
        with self.assertRaisesRegex(RuntimeError, 'lacks the stdout or the stderr'):
            run(Fake('abcdef0123', events=[[0.1, 'o', 'PB_EXEC_OUT_abcdef0123'], [0.3, 'm', 'exited 3']]))

    def test_the_final_marker_is_the_exit(self):
        events = [[0.1, 'o', 'PB_EXEC_OUT_abcdef0123 PB_EXEC_ERR_abcdef0123'], [0.3, 'm', 'exited 0']]
        with self.assertRaisesRegex(RuntimeError, 'exited 3'):
            run(Fake('abcdef0123', events=events))

    def test_play_shows_both_streams(self):
        with self.assertRaisesRegex(RuntimeError, 'play did not show'):
            run(Fake('abcdef0123', played='PB_EXEC_OUT_abcdef0123\n'))

    def test_the_unlocked_vault_shows_the_command(self):
        with self.assertRaisesRegex(RuntimeError, 'did not show the command'):
            run(Fake('abcdef0123', item={'command': 'something else'}))


class Argv(unittest.TestCase):
    def test_posix_and_windows_commands_print_both_markers_and_exit(self):
        with mock.patch.object(rl, 'target_is_windows', return_value=False):
            self.assertEqual(rl.exec_argv('t', 'O', 'E', 3), ['sh', '-c', 'echo O; echo E >&2; exit 3'])
        with mock.patch.object(rl, 'target_is_windows', return_value=True):
            self.assertEqual(rl.exec_argv('t', 'O', 'E', 3)[:3], ['cmd', '/d', '/c'])

    def test_exec_recorded_reads_the_recording_from_the_started_event_and_the_rest_is_ignored(self):
        done = subprocess.CompletedProcess([], 0, stdout='not json\n{"event":"output"}\n{"recording":{"id":"rec_9","trigger":"rule"}}\n', stderr='')
        with mock.patch.object(rl, 'command_result', return_value=done):
            self.assertEqual(rl.exec_recorded('team', 'box', ['true']), (0, {'id': 'rec_9', 'trigger': 'rule'}))


if __name__ == '__main__':
    unittest.main()
