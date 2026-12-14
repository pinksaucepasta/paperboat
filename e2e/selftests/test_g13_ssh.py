"""G-13 reads the account for plain `ssh <user>@<alias>` from pb's managed OpenSSH config. No device is used."""
import unittest

from e2e.suites.golden.g13_ssh import PENDING, managed_login


def fragment(*targets):
    """As cli/internal/managedssh/openssh_owned_format.go renders it."""
    lines = ['# BEGIN PAPERBOAT MANAGED SSH']
    for host, users in targets:
        lines += [f'Host {host}', '    Port 22',
                  f'Match host {host} user "{users}" exec "/usr/local/bin/pb __ssh-certificate --host {host}"',
                  '    IdentityAgent "/run/agent.sock"']
    return '\n'.join(lines + ['Host *.example.test', '    ProxyCommand pb ssh-proxy %h %p', '# END']) + '\n'


class ManagedLogin(unittest.TestCase):
    config = fragment(('peer-1.example.test', 'runner'),
                      ('subject-2.example.test', 'runneradmin,RUNNERADMIN,Runneradmin'),
                      ('office.example.test', 'CORP\\ana'))

    def test_the_first_name_of_the_machines_own_line(self):
        self.assertEqual(managed_login(self.config, 'peer-1'), ('runner', 'peer-1.example.test'))
        self.assertEqual(managed_login(self.config.replace('\n', '\r\n'), 'subject-2'),
                         ('runneradmin', 'subject-2.example.test'))
        self.assertEqual(managed_login(self.config, 'subject-2.example.test')[0], 'runneradmin')
        self.assertEqual(managed_login(self.config, 'office')[0], 'CORP\\ana')

    def test_a_missing_or_unreadable_line_gives_nothing_never_a_bare_host(self):
        for name in ('peer', 'peer-10', 'example', '*'):
            self.assertIsNone(managed_login(self.config, name), name)
        for broken in ('Host peer-1.example.test\n    Port 22\nHost *.example.test\n',
                       'Match host peer-1.example.test user runner exec "x"\n',
                       'Match host peer-1.example.test user "" exec "x"\n',
                       'Match host peer-1.example.test user ",runner" exec "x"\n',
                       'Match host peer-1.example.test user "runner\n',
                       'Match host peer-1.example.test user "runner"\n',
                       '# Match host peer-1.example.test user "runner" exec "x"\n'):
            self.assertIsNone(managed_login(broken, 'peer-1'), broken)

    def test_the_unix_line_with_its_certificate_guard(self):
        line = ('Match host peer-1.example.test user "runner" !exec "printenv PAPERBOAT_SSH_CERTIFICATE_READY_peer_1" '
                'exec "\'/usr/local/bin/pb\' __ssh-certificate --host peer-1.example.test"\n')
        self.assertEqual(managed_login(line, 'peer-1'), ('runner', 'peer-1.example.test'))


class PendingHostIdentity(unittest.TestCase):
    def test_the_trust_command_as_each_platform_prints_it(self):
        for text in ("If you expected the change, trust it with `pb ssh trust-host peer-1 --fingerprint SHA256:abc+/9`.",
                     "trust it with `'C:\\Program Files\\Paperboat\\bin\\pb.exe' ssh trust-host peer-1 --fingerprint SHA256:abc+/9`."):
            found = PENDING.search(text)
            self.assertEqual((found[1], found[2]) if found else None, ('peer-1', 'SHA256:abc+/9'), text)
        self.assertIsNone(PENDING.search('ssh trust-host peer-1 --fingerprint SHA256:abc'))


if __name__ == '__main__':
    unittest.main()
