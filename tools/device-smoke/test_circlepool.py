"""circlepool.sh against a stub ssh (the jump host) and a stub circleci CLI: a slot whose port the jump host refuses is
never dispatched, a job CircleCI still queues keeps its slot, and a start can return once it has dispatched."""
import os
import pathlib
import subprocess
import tempfile
import time
import unittest

HERE = pathlib.Path(__file__).resolve().parent
# the jump host: STUB_UP slots listen; a -R on a STUB_REFUSE port or a -W to a STUB_PROHIBIT port is refused
SSH = r"""#!/bin/bash
echo "ssh $*" >> "$STUB_LOG"
port=$(sed -nE 's/.*(-R 127\.0\.0\.1:|-W 127\.0\.0\.1:)([0-9]+).*/\2/p' <<<"$*")
case "$*" in
  *'ss -ltnH'*) for n in ${STUB_UP:-}; do echo "LISTEN 0 128 127.0.0.1:$((22500 + n)) 0.0.0.0:*"; done ;;
  *' -R '*) case " ${STUB_REFUSE:-} " in *" $port "*) echo "Error: remote port forwarding failed for listen port $port" >&2; exit 255 ;; esac
            exec sleep 30 ;;
  *' -W '*) case " ${STUB_PROHIBIT:-} " in *" $port "*) echo 'channel 0: open failed: administratively prohibited: open failed' >&2; exit 255 ;; esac
            echo 'channel 0: open failed: connect failed: Connection refused' >&2; exit 255 ;;
  *) exit 255 ;;  # a machine's own login: nothing answers
esac
"""
# a trigger prints its run id as the real CLI does (one per slot), and fails for slot STUB_TRIGGER_FAILS
CIRCLECI = r"""#!/bin/bash
echo "circleci $*" >> "$STUB_LOG"
slot=$(sed -nE 's/.*slot=([0-9]+).*/\1/p' <<<"$*")
case "$1 $2" in
  'run trigger') [ "$slot" != "${STUB_TRIGGER_FAILS:-}" ] || exit 1
                 printf 'Watch it with: circleci run watch %08d-0000-4000-8000-000000000000\n' "$slot" >&2 ;;
esac
"""


class CirclepoolTest(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        root = pathlib.Path(directory.name)
        self.home, binary, config = root / 'home', root / 'bin', root / 'config'
        self.claims = self.home / '.ssh' / 'circlepool-claims'
        self.claims.mkdir(parents=True)
        (self.home / '.ssh' / 'winpool_controller').write_text('k')
        (self.home / '.config' / 'circleci').mkdir(parents=True)
        (self.home / '.config' / 'circleci' / 'token').write_text('t')
        config.mkdir()
        for name, text in (('circlepool.project', 'p'), ('circlepool.definition', 'd'), ('circlepool_tunnel', 'k')):
            (config / name).write_text(text + '\n')
        binary.mkdir()
        for name, text in (('ssh', SSH), ('circleci', CIRCLECI)):
            (binary / name).write_text(text)
            (binary / name).chmod(0o755)
        self.log = root / 'log'
        self.env = dict(os.environ, HOME=str(self.home), PATH=f'{binary}:{os.environ["PATH"]}', WINPOOL_JUMP='jump',
                        CIRCLEPOOL_CONFIG_DIR=str(config), CIRCLEPOOL_OWNER='/work/a', POOL_REVOKE='0', STUB_LOG=str(self.log))

    def run_in(self, *argv, **extra):
        return subprocess.run(['bash', str(HERE / 'circlepool.sh'), *argv], env=dict(self.env, **extra), capture_output=True,
                              text=True, timeout=120, cwd=HERE)

    def dispatched(self):
        return [line.split('slot=')[1].split()[0] for line in self.log.read_text().splitlines()
                if line.startswith('circleci run trigger')] if self.log.exists() else []

    def test_check_names_every_port_the_jump_host_refuses(self):
        done = self.run_in('check', STUB_UP='1 2')
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertIn('28 free port(s) allowed both ways; 2 machine(s) up', done.stdout)
        done = self.run_in('check', STUB_REFUSE='22525', STUB_PROHIBIT='22526')
        self.assertNotEqual(done.returncode, 0)
        self.assertIn("refuses (or has in use) the runners' listener on port 22525", done.stderr)
        self.assertIn("refuses the controller's connections to port 22526 (permitopen)", done.stderr)
        self.assertIn('pool_jump_host.sh', done.stderr)

    def test_a_slot_whose_port_is_refused_is_never_dispatched(self):
        done = self.run_in('start', '2', '1', STUB_REFUSE='22502', CIRCLEPOOL_SSH_WAIT='0')
        self.assertNotEqual(done.returncode, 0)
        self.assertIn('not starting machines the jump host would leave unreachable', done.stderr)
        self.assertEqual(self.dispatched(), [])

    def test_a_start_without_ssh_wait_returns_once_dispatched_and_a_passed_port_is_not_asked_again(self):
        done = self.run_in('start', '2', '1', CIRCLEPOOL_SSH_WAIT='0')
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertIn('started machines 1 2 for 1 h', done.stderr)
        self.assertEqual(self.dispatched(), ['1', '2'])
        self.assertEqual((self.claims / '1').read_text(), '/work/a\n')
        self.assertTrue((self.claims / 'port-ok-1').exists())
        probes = self.log.read_text().count(' -R ')
        self.assertEqual(self.run_in('start', '1', '1', CIRCLEPOOL_SSH_WAIT='0').returncode, 0)
        self.assertEqual(self.log.read_text().count(' -R '), probes + 1)  # slot 3's port only

    def test_a_partial_dispatch_is_announced_and_a_queued_run_is_cancelled_when_ended(self):
        done = self.run_in('start', '3', '1', CIRCLEPOOL_SSH_WAIT='0', STUB_TRIGGER_FAILS='3')
        self.assertNotEqual(done.returncode, 0)
        self.assertIn('started machines 1 2 for 1 h', done.stderr)  # whoever asked can end these two
        self.assertEqual(self.dispatched(), ['1', '2', '3'])
        ended = self.run_in('stop', '2', POOL_END='1')  # its job never answered ssh: still queued
        self.assertEqual(ended.returncode, 0, ended.stderr)
        self.assertIn('circlepool-2 cancelled', ended.stdout)
        self.assertIn('circleci run cancel 00000002-0000-4000-8000-000000000000 --force --project p', self.log.read_text())
        self.assertFalse((self.claims / '2').exists())

    def test_a_job_circleci_still_queues_keeps_its_slot(self):
        """golden-20261217: CircleCI queued pool jobs 17 minutes (median) behind lane CI; the 15-minute window freed their
        slots for a second dispatch on the same port."""
        (self.claims / '1').write_text('/work/a\n')
        twenty_minutes_ago = time.time() - 20 * 60
        os.utime(self.claims / '1', (twenty_minutes_ago, twenty_minutes_ago))
        self.assertEqual(self.run_in('start', '1', '1', CIRCLEPOOL_SSH_WAIT='0').returncode, 0)
        self.assertEqual(self.dispatched(), ['2'])


if __name__ == '__main__':
    unittest.main()
