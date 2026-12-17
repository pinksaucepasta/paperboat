"""pool_jump_host.sh: the jump account can only open the pool's loopback listeners."""
import pathlib
import re
import subprocess
import tempfile
import unittest

HERE = pathlib.Path(__file__).resolve().parent
GITHUB = [*range(22201, 22231), *range(22301, 22331), *range(22401, 22481)]
SCRIPT = (HERE / 'circlepool.sh').read_text()
CIRCLE = [int(re.search(r'^PORT_BASE=(\d+)$', SCRIPT, re.M)[1]) + n
          for n in range(1, int(re.search(r'^MAX=(\d+)$', SCRIPT, re.M)[1]) + 1)]
PORTS = GITHUB + CIRCLE
KEY = 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAITESTONLYTESTONLYTESTONLYTESTONLYTESTONLY0 pool-tunnel\n'
CIRCLE_KEY = 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAICIRCLEONLYCIRCLEONLYCIRCLEONLYCIRCLEONLY0 circlepool-tunnel\n'


class JumpHostTest(unittest.TestCase):
    def render(self, key, circle=CIRCLE_KEY):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        root = pathlib.Path(tmp.name)
        (root / 'key.pub').write_text(key)
        (root / 'circle.pub').write_text(circle)
        done = subprocess.run(['bash', str(HERE / 'pool_jump_host.sh'), 'render', str(root / 'key.pub'), str(root / 'circle.pub'),
                               str(root / 'out')], capture_output=True, text=True, timeout=30)
        return done, root / 'out'

    def test_the_account_gets_remote_forwards_on_the_pool_ports_and_nothing_else(self):
        done, out = self.render(KEY)
        self.assertEqual(done.returncode, 0, done.stderr)
        lines = [line.strip() for line in (out / '61-pool-tunnel.conf').read_text().splitlines() if not line.startswith('#')]
        self.assertEqual(lines[0], 'Match User winpool')
        for setting in ('AllowTcpForwarding remote', 'PermitOpen none', 'GatewayPorts no', 'PermitTTY no', 'MaxSessions 0',
                        'ForceCommand /usr/sbin/nologin', 'AllowAgentForwarding no', 'X11Forwarding no', 'PermitTunnel no',
                        'AllowStreamLocalForwarding no', 'AuthenticationMethods publickey', 'PasswordAuthentication no'):
            self.assertIn(setting, lines)
        listen = next(line for line in lines if line.startswith('PermitListen ')).split()[1:]
        self.assertEqual(listen, [f'127.0.0.1:{p}' for p in PORTS])
        authorized = (out / 'authorized_keys').read_text().splitlines()
        self.assertEqual(len(authorized), 2)
        for line, key, ports in ((authorized[0], KEY, GITHUB), (authorized[1], CIRCLE_KEY, CIRCLE)):
            options, _, rest = line.partition(' ssh-ed25519 ')
            self.assertEqual(options.split(','), ['restrict', 'port-forwarding'] + [f'permitlisten="127.0.0.1:{p}"' for p in ports])
            self.assertEqual('ssh-ed25519 ' + rest + '\n', key)
            self.assertIsNone(re.search('permitopen', line))
        controller = (out / 'controller-permitopen').read_text().strip().split(',')
        self.assertEqual(controller, [f'permitopen="127.0.0.1:{p}"' for p in PORTS])

    def test_every_circlepool_slot_has_its_port(self):
        """golden-20261217: circlepool.sh had 30 slots, the jump host allowed 20, and ten hosts never came up."""
        self.assertEqual(len(CIRCLE), 30)
        listed = subprocess.run(['bash', str(HERE / 'pool_jump_host.sh'), 'ports'], capture_output=True, text=True, timeout=30)
        self.assertEqual(listed.returncode, 0, listed.stderr)
        self.assertEqual([int(p) for p in listed.stdout.split()], PORTS)

    def test_only_one_ed25519_public_key_is_accepted(self):
        for bad in (KEY + KEY, 'command="sh" ' + KEY, 'ssh-rsa AAAAB3Nza x\n', ''):
            for which in ('runner', 'circlepool'):
                with self.subTest(bad=bad[:20], which=which):
                    done, out = self.render(bad) if which == 'runner' else self.render(KEY, bad)
                    self.assertNotEqual(done.returncode, 0)
                    self.assertFalse((out / 'authorized_keys').exists())


if __name__ == '__main__':
    unittest.main()
