"""pool_jump_host.sh: the jump account can only open the pool's loopback listeners."""
import pathlib
import re
import subprocess
import tempfile
import unittest

HERE = pathlib.Path(__file__).resolve().parent
PORTS = [*range(22201, 22231), *range(22301, 22331), *range(22401, 22481)]
KEY = 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAITESTONLYTESTONLYTESTONLYTESTONLYTESTONLY0 pool-tunnel\n'


class JumpHostTest(unittest.TestCase):
    def render(self, key):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        root = pathlib.Path(tmp.name)
        (root / 'key.pub').write_text(key)
        done = subprocess.run(['bash', str(HERE / 'pool_jump_host.sh'), 'render', str(root / 'key.pub'), str(root / 'out')],
                              capture_output=True, text=True, timeout=30)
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
        authorized = (out / 'authorized_keys').read_text()
        self.assertEqual(len(authorized.splitlines()), 1)
        options = authorized.split(' ssh-ed25519 ')[0].split(',')
        self.assertEqual(options, ['restrict', 'port-forwarding'] + [f'permitlisten="127.0.0.1:{p}"' for p in PORTS])
        self.assertIsNone(re.search('permitopen', authorized))

    def test_only_one_ed25519_public_key_is_accepted(self):
        for bad in (KEY + KEY, 'command="sh" ' + KEY, 'ssh-rsa AAAAB3Nza x\n', ''):
            with self.subTest(bad=bad[:20]):
                done, out = self.render(bad)
                self.assertNotEqual(done.returncode, 0)
                self.assertFalse((out / 'authorized_keys').exists())


if __name__ == '__main__':
    unittest.main()
