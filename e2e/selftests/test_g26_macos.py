"""G-26's macOS leg: the driver leftovers/purge reads (lo0 aliases, the PF anchor, the System keychain, the
system auto-proxy) on fakes, G-26's pure parsers, and its registration. No Mac, no ssh."""
import inspect
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest

from e2e.core import meta
from e2e.platforms import macos
from e2e.suites.golden import g26_uninstall as g26

PREFIXES = ('alias-lo0 ', 'pf-anchor ', 'keychain-root ', 'system-proxy ')

DIRTY_IFCONFIG = """lo0: flags=8049<UP,LOOPBACK,RUNNING,MULTICAST> mtu 16384
\tinet 127.0.0.1 netmask 0xff000000
\tinet 127.100.0.1 netmask 0xffffffff broadcast 127.100.0.1
\tinet 127.100.5.9 netmask 0xffffffff broadcast 127.100.5.9
\tinet 127.0.3.200 netmask 0xffffffff broadcast 127.0.3.200
\tinet 127.0.70.200 netmask 0xffffffff broadcast 127.0.70.200
\tinet6 ::1 prefixlen 128
\tinet 192.168.1.2 netmask 0xffffff00 broadcast 192.168.1.255
"""

FAKES = {
    'sudo': ('#!/bin/sh\nshift\necho "sudo $@" >> "$LOG"\n'
             'case "${1##*/}" in rm|pkill|launchctl) exit 0;; esac\nexec "$@"\n'),
    'ifconfig': ('#!/bin/sh\necho "ifconfig $@" >> "$LOG"\n'
                 'case " $* " in *" -alias "*) exit 0;; esac\ncat "$FAKE_IFCONFIG"\n'),
    'pfctl': ('#!/bin/sh\necho "pfctl $@" >> "$LOG"\n'
              'case " $* " in *" -s rules "*) cat "$FAKE_PF_RULES";; esac\n'),
    'security': ('#!/bin/sh\necho "security $@" >> "$LOG"\n'
                 'case "$1" in find-certificate) cat "$FAKE_CERTS";; esac\n'),
    'networksetup': ('#!/bin/sh\necho "networksetup $@" >> "$LOG"\n'
                     'case "$1" in\n'
                     '  -listallnetworkservices) cat "$FAKE_SVC_LIST";;\n'
                     '  -getautoproxyurl) case "$2" in Wi-Fi) cat "$FAKE_PROXY_WIFI";; *) cat "$FAKE_PROXY_LAN";; esac;;\n'
                     'esac\n'),
    'launchctl': '#!/bin/sh\necho "launchctl $@" >> "$LOG"\nexit 0\n',
    'pkill': '#!/bin/sh\necho "pkill $@" >> "$LOG"\nexit 0\n',
}


def script_run(case, script, ifconfig, pf_rules, certs, wifi_proxy, lan_proxy):
    """Run a MacDevice shell script against the fake tools: (stdout lines, call log)."""
    directory = Path(tempfile.mkdtemp())
    case.addCleanup(subprocess.run, ['rm', '-rf', str(directory)])
    fakes = directory / 'bin'
    fakes.mkdir()
    for name, body in FAKES.items():
        (fakes / name).write_text(body)
        (fakes / name).chmod(0o755)
    canned = {'FAKE_IFCONFIG': ifconfig, 'FAKE_PF_RULES': pf_rules, 'FAKE_CERTS': certs,
              'FAKE_SVC_LIST': ('An asterisk (*) denotes that a network service is disabled.\n'
                                'Wi-Fi\nUSB LAN\n'),
              'FAKE_PROXY_WIFI': wifi_proxy, 'FAKE_PROXY_LAN': lan_proxy}
    env = dict(os.environ, PATH=f'{fakes}:/usr/bin:/bin', HOME=str(directory), LOG=str(directory / 'calls'),
               **{key: str(directory / key) for key in canned})
    for key, text in canned.items():
        (directory / key).write_text(text)
    done = subprocess.run(['bash', '-c', script], capture_output=True, text=True, env=env, timeout=120)
    if done.returncode:
        raise AssertionError(f'script failed {done.returncode}: {done.stderr[-800:]}')
    log = (directory / 'calls').read_text() if (directory / 'calls').exists() else ''
    return done.stdout.splitlines(), log


def dirty(case, script):
    return script_run(case, script, DIRTY_IFCONFIG, 'block drop in quick all\n',
                      'SHA-1 hash: AA11\nSHA-1 hash: BB22\n',
                      'URL: http://127.0.0.1:17391/proxy.pac\nEnabled: Yes\n',
                      'URL: http://127.0.0.1:17391/proxy.pac\nEnabled: No\n')


def clean(case, script):
    return script_run(case, script,
                      'lo0: flags=8049<UP,LOOPBACK,RUNNING,MULTICAST> mtu 16384\n'
                      '\tinet 127.0.0.1 netmask 0xff000000\n'
                      '\tinet 127.0.70.200 netmask 0xffffffff broadcast 127.0.70.200\n',
                      '', '', 'URL: (null)\nEnabled: No\n', 'URL: (null)\nEnabled: No\n')


class DriverReads(unittest.TestCase):
    def test_leftovers_names_only_paperboat_leftovers(self):
        lines, _ = dirty(self, macos.MacDevice.LEFTOVERS)
        ours = [line for line in lines if line.startswith(PREFIXES)]
        self.assertEqual([line for line in ours if line.startswith('alias-lo0 ')],
                         ['alias-lo0 127.100.0.1', 'alias-lo0 127.100.5.9', 'alias-lo0 127.0.3.200'])
        self.assertEqual([line for line in ours if line.startswith('pf-anchor ')],
                         ['pf-anchor com.apple/000.paperboat-machineguard'])
        self.assertEqual([line for line in ours if line.startswith('keychain-root ')],
                         ['keychain-root AA11', 'keychain-root BB22'])
        self.assertEqual([line for line in ours if line.startswith('system-proxy ')],
                         ['system-proxy Wi-Fi'])

    def test_leftovers_clean_host_names_nothing(self):
        lines, _ = clean(self, macos.MacDevice.LEFTOVERS)
        self.assertEqual([line for line in lines if line.startswith(PREFIXES)], [])

    def test_purge_removes_exactly_what_leftovers_names(self):
        _, log = dirty(self, macos.MacDevice.PURGE)
        for address in ('127.100.0.1', '127.100.5.9', '127.0.3.200'):
            self.assertIn(f'ifconfig lo0 -alias {address}', log)
        for kept in ('-alias 127.0.70.200', '-alias 127.0.0.1', '-alias 192.168.1.2'):
            self.assertNotIn(kept, log)
        self.assertIn('pfctl -a com.apple/000.paperboat-machineguard -F all', log)
        self.assertIn('security delete-certificate -Z AA11 /Library/Keychains/System.keychain', log)
        self.assertIn('security delete-certificate -Z BB22 /Library/Keychains/System.keychain', log)
        self.assertIn('networksetup -setautoproxystate Wi-Fi off', log)
        self.assertNotIn('networksetup -setautoproxystate USB LAN off', log)

    def test_purge_on_a_clean_host_removes_no_alias_root_or_proxy(self):
        _, log = clean(self, macos.MacDevice.PURGE)
        self.assertNotIn('-alias', log)
        self.assertNotIn('delete-certificate', log)
        self.assertNotIn('-setautoproxystate', log)


class PureHelpers(unittest.TestCase):
    def test_seeds_exceed_one_retire_batch_in_the_guard_range(self):
        self.assertEqual(len(g26.MAC_SEEDS), 80)
        for address in g26.MAC_SEEDS:  # validOwnedLoopbackAddress: 127.100.0.0/16, last octet 1..254
            octets = [int(part) for part in address.split('.')]
            self.assertEqual(octets[:2], [127, 100])
            self.assertTrue(1 <= octets[3] <= 254, address)
        self.assertEqual(len(set(g26.MAC_SEEDS)), len(g26.MAC_SEEDS))

    def test_merge_alias_journal_keeps_existing_and_adds_seeds(self):
        merged = json.loads(g26.merge_alias_journal(
            '{"127.100.0.1": true, "127.0.3.200": true}', g26.MAC_SEEDS[:2]))
        self.assertEqual(merged, {'127.100.0.1': True, '127.0.3.200': True,
                                  g26.MAC_SEEDS[0]: True, g26.MAC_SEEDS[1]: True})
        self.assertEqual(json.loads(g26.merge_alias_journal('', ['127.100.240.1'])),
                         {'127.100.240.1': True})

    def test_merge_alias_journal_refuses_a_journal_it_cannot_read(self):
        for bad in ('[1, 2]', 'not json'):
            with self.assertRaises(ValueError):
                g26.merge_alias_journal(bad, g26.MAC_SEEDS[:1])

    def test_journal_addresses(self):
        self.assertEqual(g26.journal_addresses(''), set())
        self.assertEqual(g26.journal_addresses('{"127.100.0.1": true}'), {'127.100.0.1'})

    def test_lo0_inet_addresses_skips_ipv6(self):
        self.assertEqual(g26.lo0_inet_addresses(DIRTY_IFCONFIG),
                         ['127.0.0.1', '127.100.0.1', '127.100.5.9', '127.0.3.200',
                          '127.0.70.200', '192.168.1.2'])

    def test_pf_enabled(self):
        self.assertIs(g26.pf_enabled('Status: Enabled\n'), True)
        self.assertIs(g26.pf_enabled('Status: Disabled\n'), False)
        self.assertIsNone(g26.pf_enabled(''))

    def test_first_network_service_skips_the_note_and_disabled_services(self):
        listing = ('An asterisk (*) denotes that a network service is disabled.\n'
                   '*Disabled One\nWi-Fi\nUSB LAN\n')
        self.assertEqual(g26.first_network_service(listing), 'Wi-Fi')
        self.assertEqual(g26.first_network_service(''), '')


class Registration(unittest.TestCase):
    def test_the_row_declares_the_macos_assert_and_break(self):
        test = meta.collect()['G-26']
        self.assertTrue(any('second pb uninstall' in text for text in test.asserts), test.asserts)
        self.assertIn('macos-leftovers-left', test.breaks)

    def test_each_macos_function_is_called_once_from_run(self):
        body = inspect.getsource(g26.run)
        for call in ('macos_retire_drain(t, device)', 'macos_leave_leftovers(t, device)',
                     'macos_purge_aftermath(t, device, mac_guard)'):
            self.assertEqual(body.count(call), 1, call)


if __name__ == '__main__':
    unittest.main()
