"""G-13 reads the account for plain `ssh <user>@<alias>` from pb's managed OpenSSH config. No device is used."""
import unittest

from e2e.suites.golden.g13_ssh import managed_login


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


if __name__ == '__main__':
    unittest.main()
