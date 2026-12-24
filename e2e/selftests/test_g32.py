"""G-32 and its network blocks, without a network: the host scripts run under `sh` against a fake nft and systemd; the
row's own body runs against a fake two-region product, whole, and once per sabotage switch, which must fail exactly
the part it breaks."""
import contextlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import textwrap
import time
import types
import unittest
from unittest import mock

from e2e.core import meta, platforms as P, runner, verdict as V
from e2e.core.context import T
from e2e.fixtures import devices, netblock, pool
from e2e.platforms import guard
from e2e.platforms.base import Result
from e2e.selftests import test_mac_last as fake
from e2e.suites.golden import common, g32_regions as g32, sshsetup

EU_IP, US_IP, API_IP = '93.184.216.10', '151.101.1.20', '104.18.30.40'
NODES = {'eu.node.example.test': [EU_IP], 'us.node.example.test': [US_IP]}

FAKE_NFT = r'''#!/usr/bin/env python3
import json, os, re, sys
state_path = os.environ['FAKE_STATE'] + '/nft.json'
try:
    state = json.load(open(state_path))
except FileNotFoundError:
    state = {}
a = sys.argv[1:]
if a[0] == 'list' and os.environ.get('FAKE_NFT_FAIL'):
    sys.exit(1)
if a == ['-f', '-']:
    if os.environ.get('FAKE_NFT_REFUSE'):
        sys.exit('Error: Could not process rule: Operation not supported')
    for block in re.split(r'(?m)^(?=table )', sys.stdin.read()):
        if block.strip():
            _, family, name = block.split()[:3]
            assert block.count('{') == block.count('}'), block
            state[family + ' ' + name] = block
elif a == ['list', 'tables']:
    for key in state:
        print('table ' + key)
elif a[:2] == ['list', 'table']:
    key = a[2] + ' ' + a[3]
    if key not in state:
        sys.exit('Error: No such file or directory')
    print(state[key].replace('counter drop', 'counter packets 0 bytes 0 drop'))
elif a[:2] == ['delete', 'table']:
    if os.environ.get('FAKE_NFT_STUCK'):
        sys.exit(0)
    if state.pop(a[2] + ' ' + a[3], None) is None:
        sys.exit('Error: No such file or directory')
json.dump(state, open(state_path, 'w'))
'''
FAKE_TOOLS = {
    'nft': FAKE_NFT,
    'ip': '#!/bin/sh\ncase "$*" in\n*"route show default"*) case "$*" in *-6*) ;; *) echo "default via 10.0.0.1 dev eth0";; '
          'esac;;\n*" route get 2001:"*) exit 2;;\n*" route get 198.51."*) echo "x dev wg0 src 10.0.0.2";;\n'
          '*" route get "*) echo "x via 10.0.0.1 dev eth0 src 10.0.0.2";;\nesac\n',
    'systemd-run': '#!/bin/sh\necho "$*" >> "$FAKE_STATE/armed.log"\n[ -f "$FAKE_STATE/nft.json" ] && '
                   'echo late >> "$FAKE_STATE/armed-late"\n: > "$FAKE_STATE/armed"\n',
    'systemctl': '#!/bin/sh\ncase "$1" in is-active) [ -f "$FAKE_STATE/armed" ];; stop) rm -f "$FAKE_STATE/armed";; '
                 'esac\n',
}


class Shell:
    """Runs a host script under sh with the fake tools first on PATH."""

    def __init__(self, case):
        directory = tempfile.TemporaryDirectory()
        case.addCleanup(directory.cleanup)
        self.directory = Path(directory.name)
        for name, text in FAKE_TOOLS.items():
            path = self.directory / name
            path.write_text(text)
            path.chmod(0o755)
        self.environment = dict(os.environ, PATH=f'{self.directory}:{os.environ["PATH"]}', FAKE_STATE=str(self.directory))
        # the scripts really run here: their removal script goes into the test's own directory, not this host's
        patcher = mock.patch.object(netblock, '_script_path', lambda tag: f'{self.directory}/pbe2e-block-{tag}.sh')
        patcher.start()
        case.addCleanup(patcher.stop)

    def __call__(self, script):
        done = subprocess.run(['sh', '-c', script], capture_output=True, text=True, env=self.environment, timeout=30)
        return Result(done.returncode, done.stdout, done.stderr)

    def tables(self):
        path = self.directory / 'nft.json'
        return json.loads(path.read_text()) if path.is_file() else {}

    def drops(self):
        """[(family, interface or '', side, address)] of every drop rule loaded."""
        found = []
        for key, block in self.tables().items():
            interface = ''
            for line in block.splitlines():
                words = line.split()
                if 'device' in words:
                    interface = words[words.index('device') + 1].strip('"')
                if words[-1:] == ['drop']:
                    found.append((key.split()[0], interface, words[1], words[2]))
        return sorted(found)


def entry_for(case, addresses=(EU_IP,), host='az-sec-1', cell='/tmp/cell'):
    device = types.SimpleNamespace(host=types.SimpleNamespace(claimed_as=host, alias=host))
    return netblock.make_entry(device, cell, list(addresses), 'the EU edge', netblock.TTL)


def own_state(case):
    directory = tempfile.TemporaryDirectory()
    case.addCleanup(directory.cleanup)
    patcher = mock.patch.dict('os.environ', {'E2E_NETBLOCK_STATE': directory.name})
    patcher.start()
    case.addCleanup(patcher.stop)
    return Path(directory.name)


class HostScripts(unittest.TestCase):
    def setUp(self):
        own_state(self)
        self.shell = Shell(self)

    def test_apply_arms_the_removal_timer_first_and_drops_each_address_both_ways(self):
        entry = entry_for(self, (EU_IP, '2606:4700::1111', '198.51.100.7'))
        done = self.shell(netblock.apply_script(entry))
        self.assertEqual(done.code, 0, done.stderr)
        self.assertEqual(done.stdout.split(), ['DEV', 'eth0', 'DEV', 'wg0', 'BLOCKED'])
        self.assertFalse((self.shell.directory / 'armed-late').exists(), 'a rule was loaded before the timer was armed')
        armed = (self.shell.directory / 'armed.log').read_text()
        self.assertIn(f'--on-active={netblock.TTL}s /bin/sh {netblock._script_path(entry["tag"])}', armed)
        addresses = [EU_IP, '2606:4700::1111', '198.51.100.7']
        self.assertEqual(self.shell.drops(), sorted(
            [('netdev', dev, 'daddr', address) for dev in ('eth0', 'wg0') for address in addresses]
            + [('inet', '', 'saddr', address) for address in addresses]))
        table = f'pbe2e_{entry["tag"]}'
        self.assertEqual(sorted(self.shell.tables()), [f'inet {table}', f'netdev {table}'])
        netdev = self.shell.tables()[f'netdev {table}']
        self.assertIn('type filter hook egress device "eth0" priority 0; policy accept;', netdev)
        self.assertIn('ip6 daddr 2606:4700::1111 counter drop', netdev)
        self.assertIn('type filter hook input priority -300; policy accept;', self.shell.tables()[f'inet {table}'])
        verified = self.shell(netblock.verify_script(entry))
        self.assertEqual((verified.code, verified.stdout.strip()), (1, 'LEFT'))

    def test_the_armed_script_alone_removes_everything(self):
        entry = entry_for(self)
        self.shell(netblock.apply_script(entry)).ok()
        self.shell(f'/bin/sh {netblock._script_path(entry["tag"])}').ok()
        self.assertEqual(self.shell.tables(), {})
        self.assertEqual(self.shell(netblock.verify_script(entry)).stdout.strip(), 'GONE')

    def test_a_kernel_that_refuses_the_rules_loads_nothing_and_says_so(self):
        self.shell.environment['FAKE_NFT_REFUSE'] = '1'
        done = self.shell(netblock.apply_script(entry_for(self)))
        self.assertNotEqual(done.code, 0)
        self.assertNotIn('BLOCKED', done.stdout)
        self.assertEqual(self.shell.tables(), {})

    def test_removing_one_block_leaves_another_in_place(self):
        first, second = entry_for(self), entry_for(self, (US_IP,))
        self.shell(netblock.apply_script(first)).ok()
        self.shell(netblock.apply_script(second)).ok()
        self.shell(netblock.removal_script(first)).ok()
        self.assertEqual({address for _, _, _, address in self.shell.drops()}, {US_IP})
        self.assertEqual(self.shell(netblock.verify_script(first)).stdout.strip(), 'GONE')
        self.assertEqual(self.shell(netblock.verify_script(second)).code, 1)

    def test_a_machine_that_cannot_be_read_is_unknown_never_gone(self):
        entry = entry_for(self)
        self.shell(netblock.apply_script(entry)).ok()
        self.shell.environment['FAKE_NFT_FAIL'] = '1'
        done = self.shell(netblock.verify_script(entry))
        self.assertEqual(done.code, 3)
        self.assertNotIn('GONE', done.stdout)

    def test_presence_is_every_rule_of_this_block_both_ways(self):
        entry = entry_for(self, (EU_IP, US_IP))
        self.shell(netblock.apply_script(entry)).ok()
        self.assertEqual(self.shell(netblock.present_script(entry)).stdout.strip(), 'PRESENT')
        self.assertEqual(self.shell(netblock.present_script(entry_for(self))).code, 1)
        state = self.shell.tables()
        key = f'inet pbe2e_{entry["tag"]}'
        state[key] = state[key].replace(f'ip saddr {US_IP} counter drop', '')
        (self.shell.directory / 'nft.json').write_text(json.dumps(state))
        done = self.shell(netblock.present_script(entry))
        self.assertEqual((done.code, done.stdout.strip()), (1, f'MISSING inet {US_IP}'))

    def test_lift_drops_the_record_and_the_timer_only_after_the_machine_shows_gone(self):
        entry = entry_for(self)
        netblock._record(entry)
        self.shell(netblock.apply_script(entry)).ok()
        netblock.lift(entry, self.shell, pause=lambda seconds: None)
        self.assertEqual(netblock.pending(), [])
        self.assertFalse((self.shell.directory / 'armed').exists())
        self.assertFalse(Path(netblock._script_path(entry['tag'])).exists())

    def test_a_removal_that_does_not_take_is_loud_and_keeps_record_timer_and_script(self):
        entry = entry_for(self)
        netblock._record(entry)
        self.shell(netblock.apply_script(entry)).ok()
        self.shell.environment['FAKE_NFT_STUCK'] = '1'
        with self.assertRaises(AssertionError) as caught:
            netblock.lift(entry, self.shell, pause=lambda seconds: None)
        for part in ('az-sec-1', EU_IP, netblock.manual_command(entry)):
            self.assertIn(part, str(caught.exception))
        self.assertEqual([found['tag'] for found in netblock.pending()], [entry['tag']])
        self.assertTrue((self.shell.directory / 'armed').exists())
        self.assertTrue(Path(netblock._script_path(entry['tag'])).exists())

    def test_a_host_that_stops_answering_is_not_verified(self):
        entry = entry_for(self)
        netblock._record(entry)

        def dead(script):
            raise V.CheckFailed('stopped answering')
        with self.assertRaises(AssertionError):
            netblock.lift(entry, dead, pause=lambda seconds: None)
        self.assertEqual(len(netblock.pending()), 1)


class FakeHost:
    """A claimed golden machine whose root commands go to the fake tools."""

    def __init__(self, shell, name='az-sec-1'):
        self.shell, self.claimed_as, self.alias, self.identity_confirmed = shell, name, name, True
        self.commands = []

    def run(self, command, timeout=60, input=None):
        self.commands.append(command)
        assert command.startswith('sudo -n sh -c '), command
        return self.shell('sh -c ' + command[len('sudo -n sh -c '):])


class Blocks(unittest.TestCase):
    def setUp(self):
        own_state(self)
        self.shell = Shell(self)
        self.host = FakeHost(self.shell)
        self.device = types.SimpleNamespace(host=self.host, label='eu-az-sec-1', sh=self.sh)
        self.recorded = []
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.t = T(meta.load('G-32'), P.LINUX, 'run', 1, Path(directory.name))
        for patcher in (mock.patch.object(guard, 'configured_hostname', lambda alias: 'machine.example.test'),
                        mock.patch.object(netblock.time, 'sleep')):
            patcher.start()
            self.addCleanup(patcher.stop)

    def sh(self, script, timeout=60, input=None, env=None):
        self.recorded.append([found['tag'] for found in netblock.pending()])
        return self.host.run(script)

    def block(self):
        return netblock.blocked(self.t, self.device, [EU_IP], 'the EU edge')

    def test_recorded_before_the_machine_is_touched_and_gone_after_the_with(self):
        with self.block() as block:
            self.assertEqual(len(self.shell.drops()), 2)
            block.require_present()
        self.assertEqual(len(self.recorded[0]), 1, 'the record did not exist at the first command')
        self.assertEqual(self.shell.drops(), [])
        self.assertEqual(netblock.pending(), [])
        self.assertFalse(Path(netblock._script_path(block.entry['tag'])).exists())

    def test_a_failing_body_or_a_timeout_still_removes_it(self):
        class CellTimeout(BaseException):
            pass
        for problem in (V.CheckFailed('the product failed'), CellTimeout()):
            with self.assertRaises(type(problem)):
                with self.block():
                    raise problem
            self.assertEqual(self.shell.drops(), [])
            self.assertEqual(netblock.pending(), [])

    def test_cleanup_removes_what_the_body_never_left(self):
        context = self.block()
        context.__enter__()
        self.assertEqual(len(self.shell.drops()), 2)
        self.t.run_cleanups()
        self.assertEqual(self.shell.drops(), [])
        self.assertEqual(netblock.pending(), [])
        self.assertEqual(self.t.leftovers, [])

    def test_a_stuck_removal_is_setup_fail_but_never_hides_the_products_own_failure(self):
        self.shell.environment['FAKE_NFT_STUCK'] = '1'
        with self.assertRaises(V.SetupError) as caught:
            with self.block():
                pass
        self.assertIn('az-sec-1', str(caught.exception))
        with self.assertRaises(V.CheckFailed):
            with self.block():
                raise V.CheckFailed('the product failed')
        self.t.run_cleanups()
        self.assertEqual(len(self.t.leftovers), 2)
        self.assertTrue(all('sudo -n sh ' in item and 'pbe2e-block-' in item for item in self.t.leftovers),
                        self.t.leftovers)

    def test_a_machine_that_cannot_load_the_rules_runs_no_body_and_leaves_nothing(self):
        self.shell.environment['FAKE_NFT_REFUSE'] = '1'
        with self.assertRaises(V.SetupError):
            with self.block():
                self.fail('the body ran without a block')
        self.assertEqual(netblock.pending(), [])

    def test_a_host_that_is_not_golden_is_never_touched(self):
        self.host.claimed_as = 'pbvm2'
        with self.assertRaises(V.SetupError):
            with self.block():
                pass
        self.assertEqual(self.host.commands, [])
        self.assertEqual(netblock.pending(), [])

    def test_a_later_cell_lifts_an_old_block_or_refuses_the_host(self):
        entry = entry_for(self)
        netblock._record(entry)
        self.shell(netblock.apply_script(entry)).ok()
        netblock.sweep(self.host, 'az-sec-2')  # another host's record is not this host's business
        self.assertEqual(self.host.commands, [])
        self.shell.environment['FAKE_NFT_STUCK'] = '1'
        with self.assertRaises(V.SetupError):
            netblock.sweep(self.host, 'az-sec-1')
        del self.shell.environment['FAKE_NFT_STUCK']
        netblock.sweep(self.host, 'az-sec-1')
        self.assertEqual(netblock.pending(), [])

    def test_an_unreadable_record_refuses_its_host(self):
        netblock.state_dir().mkdir(parents=True, exist_ok=True)
        (netblock.state_dir() / 'az-sec-1-bad.json').write_text('{')
        with self.assertRaises(V.SetupError):
            netblock.sweep(self.host, 'az-sec-1')
        netblock.sweep(self.host, 'az-sec-2')

    def test_the_run_process_lifts_what_a_dead_cell_left_and_says_what_it_could_not(self):
        mine, other = entry_for(self, cell='/runs/one'), entry_for(self, cell='/runs/two')
        for entry in (mine, other):
            netblock._record(entry)
            self.shell(netblock.apply_script(entry)).ok()
        with mock.patch.object(pool, 'golden_host', lambda name: self.host):
            self.shell.environment['FAKE_NFT_STUCK'] = '1'
            failed = netblock.recover('/runs/one')
            self.assertEqual(len(failed), 1)
            self.assertIn(netblock.manual_command(mine), failed[0])
            del self.shell.environment['FAKE_NFT_STUCK']
            self.assertEqual(netblock.recover('/runs/one'), [])
        self.assertEqual([found['tag'] for found in netblock.pending()], [other['tag']])

    def test_the_run_process_asks_after_every_cell_and_lists_what_is_left_as_left_behind(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        asked = []

        def recover(cell, announce):
            asked.append(cell)
            return ['A NETWORK BLOCK MAY STILL BE ON az-sec-1']
        process = mock.Mock(returncode=-9, pid=1)
        process.wait.return_value = -9
        with mock.patch.object(netblock, 'recover', recover), \
                mock.patch.object(runner.subprocess, 'Popen', return_value=process):
            record = runner.launch(directory.name, 'run', meta.load('G-32'), P.LINUX, 1, '', None, lambda text: None)
        cell = runner.cell_directory(directory.name, meta.load('G-32'), P.LINUX, 1)
        self.assertEqual(asked, [cell])
        self.assertNotEqual(record['verdict'], V.PASS)
        self.assertIn('A NETWORK BLOCK MAY STILL BE ON az-sec-1', record['leftovers'])
        self.assertIn('az-sec-1', (cell / 'result.json').read_text())


class Placed(unittest.TestCase):
    """A host asked for by place: only a listed one, before the browser host, and never handed back while blocked."""

    def setUp(self):
        own_state(self)
        self.world = fake.World(self)
        budget = mock.patch.dict('os.environ', {'E2E_HOST_BUDGET': str(self.world.directory / 'budget.json')})
        budget.start()
        self.addCleanup(budget.stop)
        self.t = self.world.cell(meta.load('G-32'), P.LINUX)

    def test_only_a_listed_host_is_claimed_and_the_reservation_comes_after(self):
        self.t.device('eu', among=['linuxpool-7'])
        self.t.device('us', among=['linuxpool-8'])
        self.assertEqual(self.world.takes(), ['linuxpool-7', 'linuxpool-8'])
        self.assertIsNone(self.t.linux_hosts)
        self.t.account()
        self.assertEqual(len(self.world.takes()), 3)
        self.t.run_cleanups()
        self.assertEqual([path.name for path in self.world.locks.glob('*') if (path / 'owner').exists()], [])

    def test_asking_by_place_after_the_reservation_is_refused(self):
        self.t.account()
        with self.assertRaises(V.SetupError):
            self.t.device('eu', among=['linuxpool-7'])
        self.t.run_cleanups()

    def test_a_host_whose_old_block_will_not_go_is_not_claimed(self):
        netblock._record(entry_for(self, host='linuxpool-7'))
        self.t.runner_wait.left = 0

        def stuck(entry, run, pause=None):
            raise AssertionError(netblock.loud(entry, 'still there'))
        with mock.patch.object(netblock, 'lift', stuck), mock.patch.object(guard, 'require_wipeable', lambda h: None):
            with self.assertRaises(V.SetupError) as caught:
                self.t.device('eu', among=['linuxpool-7'])
        self.assertIn('NETWORK BLOCK', str(caught.exception))
        self.t.run_cleanups()
        self.assertEqual([path.name for path in self.world.locks.glob('*') if (path / 'owner').exists()], [])

    def test_a_host_with_a_block_left_is_not_handed_back(self):
        device = self.t.device('eu', among=['linuxpool-7'])
        netblock._record(dict(entry_for(self, host='linuxpool-7'), cell=str(self.t.dir)))
        self.assertTrue(device)
        self.t.run_cleanups()
        self.assertTrue((self.world.locks / 'linuxpool-7' / 'owner').exists(), 'the blocked host was freed')
        self.assertTrue(any('not handed back' in item and 'linuxpool-7' in item for item in self.t.leftovers),
                        self.t.leftovers)


READ = '''name api.example.test 104.18.30.40
name console.example.test ::ffff:104.18.30.41
dns 168.63.129.16
dns 2606:4700::1111%eth0
dns 1.1.1.1#cloudflare-dns.com
gateway 10.0.0.1
ssh 203.0.113.7:51544
ssh [::ffff:198.51.100.9]:22
end
'''
NAMES = {'API': 'api.example.test', 'console': 'console.example.test'}


class WhatStaysReachable(unittest.TestCase):
    def read(self, text, code=0):
        device = mock.MagicMock(label='eu')
        device.sh.return_value = Result(code, text, '')
        return netblock.needed_by(device, NAMES)

    def test_services_dns_gateway_and_ssh_peers_are_all_kept(self):
        keep = self.read(READ)
        self.assertEqual(sorted(keep), sorted(['104.18.30.40', '104.18.30.41', '168.63.129.16', '2606:4700::1111',
                                               '1.1.1.1', '10.0.0.1', '203.0.113.7', '198.51.100.9']))
        self.assertIn('API', keep['104.18.30.40'])
        self.assertIn('ssh', keep['198.51.100.9'])

    def test_anything_unread_or_unknown_refuses_the_block(self):
        for text in ('', READ.replace('end\n', ''), READ + 'unresolved get.example.test\nend\n',
                     '\n'.join(line for line in READ.splitlines() if not line.startswith('ssh')) + '\n',
                     '\n'.join(line for line in READ.splitlines() if not line.startswith('dns')) + '\n',
                     READ.replace('203.0.113.7:51544', 'not-an-address:22')):
            with self.assertRaises(V.SetupError, msg=text):
                self.read(text)
        with self.assertRaises(V.SetupError):
            self.read(READ, code=1)

    def test_the_read_script_parses_real_shaped_tool_output(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        tools = {'getent': '#!/bin/sh\n[ "$2" = gone.example.test ] && exit 2\necho "104.18.30.40 STREAM $2"\n',
                 'awk': None, 'resolvectl': '#!/bin/sh\necho "Global: 1.1.1.1"\necho "Link 2 (eth0): 168.63.129.16"\n',
                 'ip': '#!/bin/sh\n[ "$2" = -6 ] || echo "default via 10.0.0.1 dev eth0 proto dhcp"\n',
                 'sudo': '#!/bin/sh\necho \'0 0 10.0.0.2:22 203.0.113.7:51544 users:(("sshd",pid=7,fd=4))\'\n'
                         'echo \'0 0 10.0.0.2:44000 140.82.112.3:443 users:(("Runner.Listener",pid=8,fd=9))\'\n'}
        for name, text in tools.items():
            if text:
                (Path(directory.name) / name).write_text(text)
                (Path(directory.name) / name).chmod(0o755)
        environment = dict(os.environ, PATH=f'{directory.name}:{os.environ["PATH"]}')
        done = subprocess.run(['sh', '-c', netblock._read_script(['api.example.test', 'gone.example.test'])],
                              capture_output=True, text=True, env=environment, timeout=30)
        lines = done.stdout.splitlines()
        for wanted in ('name api.example.test 104.18.30.40', 'unresolved gone.example.test', 'dns 1.1.1.1',
                       'dns 168.63.129.16', 'gateway 10.0.0.1', 'ssh 203.0.113.7:51544', 'end'):
            self.assertIn(wanted, lines)
        self.assertNotIn('ssh 140.82.112.3:443', lines)

    def test_shared_and_non_public_addresses_may_not_be_blocked(self):
        keep = {API_IP: 'the API host'}
        self.assertEqual(netblock.clashes([EU_IP, US_IP], keep), [])
        self.assertIn('also the API host', netblock.clashes([API_IP], keep)[0])
        for address in ('10.1.2.3', '127.0.0.1', '169.254.169.254', 'fe80::1'):
            self.assertTrue(netblock.clashes([address], keep), address)

    def test_the_controllers_addresses_are_kept_too_and_an_unresolved_one_refuses(self):
        device = mock.MagicMock(label='eu')
        answers = {'api.example.test': [API_IP], 'console.example.test': [API_IP], 'jump.example.test': [EU_IP]}

        def resolve(host, *a, **k):
            if host not in answers:
                raise OSError('no such host')
            return [(2, 1, 6, '', (address, 0)) for address in answers[host]]
        with mock.patch.object(netblock, 'needed_by', return_value={}), \
                mock.patch.object(netblock.socket, 'getaddrinfo', resolve), \
                mock.patch.object(guard, 'configured_hostname', lambda alias: 'jump.example.test'):
            keep = netblock.needed([device], NAMES)
            self.assertIn("controller's way", keep[EU_IP])
            self.assertIn('API', keep[API_IP])
            with self.assertRaises(V.SetupError):
                netblock.needed([device], dict(NAMES, download='gone.example.test'))


class RequestLoop(unittest.TestCase):
    def test_the_loop_logs_every_request_and_ends_when_told(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        folder = Path(directory.name)
        # the temporary tunnel answers; the tunnel fails the way curl does when nothing answers
        (folder / 'curl').write_text(textwrap.dedent('''\
            #!/bin/sh
            out=; while [ $# -gt 0 ]; do [ "$1" = -o ] && out=$2; [ "$1" = --resolve ] && echo "$2" >> pins; shift; done
            if [ "$out" = body-temporary ]; then printf BODY > "$out"; printf 200; else printf 000; exit 28; fi
            '''))
        (folder / 'curl').chmod(0o755)
        (folder / 'probe.sh').write_text(g32.probe_script({'tunnel': 't.example.test', 'temporary': 'p.example.test'},
                                                          US_IP, 'BODY'))
        process = subprocess.Popen(['sh', str(folder / 'probe.sh')],
                                   env=dict(os.environ, PATH=f'{folder}:{os.environ["PATH"]}'))
        self.addCleanup(process.kill)
        deadline = time.monotonic() + 20
        while not (folder / 'log').is_file() or len((folder / 'log').read_text().splitlines()) < 4:
            self.assertLess(time.monotonic(), deadline)
            time.sleep(0.2)
        (folder / 'stop').touch()
        process.wait(30)
        found = g32.samples((folder / 'log').read_text())
        self.assertEqual({(kind, code, matched) for _, kind, code, matched in found},
                         {('tunnel', '000-curl-failed', False), ('temporary', '200', True)})
        self.assertEqual(set((folder / 'pins').read_text().split()),
                         {f't.example.test:443:{US_IP}', f'p.example.test:443:{US_IP}'})

    def test_one_failed_request_fails_and_too_few_prove_nothing(self):
        t = types.SimpleNamespace(check=lambda condition, message: T.check(None, condition, message))
        hosts = {'tunnel': 'a', 'temporary': 'b'}
        good = [(100 + i, kind, '200', True) for i in range(g32.MIN_SAMPLES) for kind in hosts]
        g32.judge(t, good, 100, hosts)
        for bad in ((90, 'tunnel', '502', False), (101, 'temporary', '200', False),
                    (101, 'temporary', '000-curl-failed', False)):
            with self.assertRaises(V.CheckFailed):
                g32.judge(t, good + [bad], 100, hosts)
        with self.assertRaises(V.SetupError):
            g32.judge(t, good, 103, hosts)
        for text in ('1 tunnel 200 1\n', 'nonsense\nend\n', ''):
            with self.assertRaises(V.SetupError):
                g32.samples(text)


class Product:
    """Two regions as the product reports them, from the state of two fake machines."""

    def __init__(self):
        self.machines = {label: Machine(self, label, region) for label, region in (('EU', 'eu'), ('US', 'us'))}
        self.wrong_home = None
        self.carrier = {'selected_path': 'direct'}  # what pb status says of a peer while a connection to it is open
        self.consumer = None                        # a path some local client reported, if one did
        self.forced_home = None                     # what every machine names as its home, whatever is blocked
        self.unreachable = set()                    # addresses no machine reaches, blocked or not
        self.cut_takes_both = False                 # a cut of one node loses the other too
        self.third = ()                             # hosted regions beyond the two, nearer than the other one

    def home(self, machine):
        if self.forced_home is not None:
            return self.forced_home
        order = [machine.region, *self.third, 'us' if machine.region == 'eu' else 'eu']
        if self.wrong_home == machine.label:
            order.reverse()
        node = {'eu': EU_IP, 'us': US_IP}
        return next((region for region in order if node.get(region) not in machine.blocked), '')

    def pb_json(self, t, device, *args, **how):
        if device.offline:
            raise V.CheckFailed(f'pb {" ".join(args)}: the daemon is not running')
        if args[0] == 'status':
            # as the product: a home and a path exist only while this machine has a connection it dialed, and the
            # daemon counts no consumer for it
            other = next(item for item in self.machines.values() if item is not device)
            peer = {'id': other.machine_id, 'alias': other.name, 'selected_path': 'none', 'active_consumers': 0}
            value = {'machines': [peer]}
            if device.dialed:
                value['home_relay'] = {'region': self.home(device)}
                peer.update(self.carrier)
                if self.consumer:
                    peer.update(active_consumers=1, selected_path=self.consumer['path'],
                                transport_consumers=[dict(self.consumer, active_consumers=1)])
            return value
        if args[:2] == ('relay', 'list'):
            return {'relays': [{'region': r, 'name': r.upper() + ' region', 'source': 'paperboat',
                                'status': 'reported_ready'} for r in ('eu', 'us', *self.third)]}
        if args[:2] == ('edge', 'list'):
            return {'regions': [{'id': r, 'name': r.upper() + ' edge region', 'source': 'paperboat', 'status': 'ready'}
                                for r in ('eu', 'us')]}
        if args[1:3] == ('key', 'create'):
            return {'secret': 'pbk_fixture'}
        if args[:2] == ('tunnel', 'create'):
            return {'tunnel': {'id': 'tun_1', 'stable_endpoint': 'https://t.example.test'}}
        if args[0] == 'tunnel' and '://' in args[1]:
            return {'id': 'tunnel_1', 'stable_endpoint': 'https://p.example.test'}
        return {}


class Machine:
    def __init__(self, product, label, region):
        self.product, self.label, self.region = product, label, region
        self.platform, self.is_windows = P.LINUX, False
        self.name, self.machine_id, self.workdir = f'{label.lower()}-machine', f'mch_{label}', '/work'
        self.blocked, self.offline = set(), False
        self.dialed, self.holds, self.killed = [], [], []  # open connections of this machine; what it was told to kill
        self.host = types.SimpleNamespace(claimed_as=f'az-{label.lower()}', alias=f'az-{label.lower()}')

    def go_offline(self):
        self.offline = True

    def come_online(self):
        self.offline = False

    def serve_http(self, body):
        return 8000

    def pb(self, *args, **how):
        if args[0] in ('exec', 'ssh'):
            target = next(item for item in self.product.machines.values() if item.name == args[1])
            if self.offline or target.offline:
                return Result(255, '', 'the machine is offline')
            marker = args[-1].replace('echo ', '').split(';')[0]
            return Result(7 if args[0] == 'exec' else 0, marker + '\n', '')
        if args[0] == 'doctor':
            if self.offline or not self.dialed:
                return Result(1, '{}', '')
            return Result(1, json.dumps({'home_relay': {'region': self.product.home(self)}}), '')
        return Result(0, 'eu EU region\nus US region\n', '')

    def spawn_pb(self, *args, **how):
        assert args[0] == 'exec', args
        connection = list(args)
        if not self.offline:
            self.dialed.append(connection)
        self.holds.append(connection)

        def end(timeout=None):
            if connection in self.dialed:
                self.dialed.remove(connection)
            return Result(0, '', '')
        return types.SimpleNamespace(wait=end, kill=end)

    def sh(self, script, **how):
        assert script.startswith('pkill -f -- '), f'unexpected command in the fake: {script}'
        self.killed.append(script)
        return Result(0, '', '')


class WholeRow(unittest.TestCase):
    def setUp(self):
        own_state(self)
        self.product = Product()
        self.blocks_seen = []
        self.keep = {}
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.directory = directory.name

    def run_row(self, broken='', eu_region=''):
        product = self.product
        t = T(meta.load('G-32'), P.LINUX, 'run', 1, Path(self.directory) / (broken or 'whole'), broken=broken)

        @contextlib.contextmanager
        def blocked(t, device, addresses, why, ttl=netblock.TTL):
            added = set(addresses) - device.blocked
            device.blocked |= added
            self.blocks_seen.append((device.label, tuple(addresses)))
            try:
                yield types.SimpleNamespace(require_present=lambda: None)
            finally:
                device.blocked -= added

        class Visitor:
            def __init__(self, t, device, hosts, address, body):
                self.device, self.hosts, self.address = device, hosts, address

            def now(self):
                return 100

            def stop(self):
                lost = self.address in self.device.blocked
                return [(100 + i, kind, '000-curl-failed' if lost else '200', not lost)
                        for i in range(g32.MIN_SAMPLES) for kind in self.hosts]

        def pinned(device, host, address, body):
            def probe():
                assert address not in device.blocked, f'{address} is cut off'
                return True
            return probe

        def wait_until(self, probe, timeout, what, interval=1.0, error=V.CheckFailed):
            try:
                return probe()
            except AssertionError as problem:
                raise error(f'not within {timeout:.0f}s: {what}; last: {problem}') from None

        def browser_run(name, args=None, timeout=0):
            if args['relaysDown']:
                raise V.CheckFailed("/network Relays: couldn't load relays")
            return {'relay_regions': args['relays']}

        def resolve(device, names):
            if names[0].endswith('.example.test') and names[0] in NODES:
                return NODES[names[0]]
            return [EU_IP, US_IP]  # a public name: both regions' edges

        def device(self_t, role, platform=None, among=None):
            return product.machines[role.upper()]
        environment = {'E2E_G32_EU_NODE': 'eu.node.example.test', 'E2E_G32_US_NODE': 'us.node.example.test',
                       'E2E_G32_EU_REGION': eu_region, 'E2E_G32_US_REGION': 'us'}
        fakes = [
            mock.patch.dict('os.environ', environment), mock.patch.object(T, 'device', device),
            mock.patch.object(T, 'account', lambda self_t, role='owner': object()),
            mock.patch.object(T, 'browser', lambda self_t, account=None, name='browser':
                              types.SimpleNamespace(run=browser_run)),
            mock.patch.object(T, 'wait_until', wait_until), mock.patch.object(T, 'pause', lambda *a: None),
            mock.patch.object(devices, 'provision'), mock.patch.object(common, 'sign_in'),
            mock.patch.object(common, 'pb_json', product.pb_json), mock.patch.object(sshsetup, 'ensure_client_tools'),
            mock.patch.object(g32, 'make', return_value=('/work/file', 'sha')),
            mock.patch.object(g32, 'inbox_path', return_value='/inbox'),
            mock.patch.object(g32, 'arrived'), mock.patch.object(g32, 'confirmed'),
            mock.patch.object(netblock, 'blocked', blocked),
            mock.patch.object(netblock, 'reaches', lambda device, address, port=443: not (
                address in device.blocked or address in self.product.unreachable
                or (self.product.cut_takes_both and device.blocked))),
            mock.patch.object(netblock, 'needed', lambda devices_, names: self.keep),
            mock.patch.object(netblock, 'protected_names', return_value=NAMES),
            mock.patch.object(netblock, 'resolve', resolve),
            mock.patch.object(g32, 'Visitor', Visitor), mock.patch.object(g32, 'pinned', pinned),
        ]
        for patcher in fakes:
            patcher.start()
        stopped = None
        try:
            meta.load('G-32').body(t)
        except Exception as problem:
            stopped = problem
        finally:
            for patcher in reversed(fakes):
                patcher.stop()
        for machine in product.machines.values():
            self.assertEqual(machine.blocked, set(), 'a block outlived the row')
        return t, stopped

    def steps_run(self, t):
        return (t.dir / 'transcript.log').read_text()

    def relay_not_tried(self, said, **product):
        """The precondition fails with its reason, relay failover cuts nothing, and edge failover still runs."""
        for name, value in product.items():
            setattr(self.product, name, value)
        self.blocks_seen.clear()
        t, stopped = self.run_row()
        self.assertIsInstance(stopped, g32.Precondition, stopped)
        self.assertIsInstance(stopped, V.SetupError)
        self.assertIn('relay failover, nothing cut: ', str(stopped))
        self.assertIn(said, str(stopped))
        self.assertEqual([label for label, _ in self.blocks_seen], ['US', 'EU'], 'only the edge cut: visitor, origin')
        self.assertIn('edge_back_seconds', t.notes)
        self.assertNotIn('relay_cut', t.notes)
        self.assertNotIn('relay_failover_seconds', t.notes)
        return t

    def test_a_home_in_the_other_region_is_the_one_cut_and_step_one_still_fails(self):
        self.product.wrong_home = 'EU'  # the EU machine names the US relay as its home
        t, stopped = self.run_row()
        self.assertIsNone(stopped)
        self.assertEqual(self.blocks_seen[0], ('EU', (US_IP,)), 'on the EU machine only, the relay it names')
        self.assertEqual(self.blocks_seen[1:], [('US', (EU_IP,)), ('EU', (EU_IP,))])
        self.assertIn(f"cut the US relay ['{US_IP}'] on the EU machine only; its home was region us, NOT its own "
                      'region eu', t.notes['relay_cut'])
        self.assertIn('home in region us (NOT its own region eu), loses the US relay and moves to another region\'s relay',
                      self.steps_run(t))
        self.assertIn('relay_failover_seconds', t.notes)
        self.assertIn('returned to us', t.notes['after the unblock'])
        failed = self.failed(t)
        self.assertEqual(len(failed), 2, t.failed_steps)  # steps 1 and 4 keep asserting each home's own region
        self.assertIn("each machine's home relay is in its own region", failed[0])
        self.assertIn('pb status, doctor, relay list and edge list', failed[1])

    def test_no_named_home_or_one_the_run_does_not_know_cuts_nothing(self):
        t = self.relay_not_tried('named no home relay while it held its own pb exec', forced_home='')
        self.assertIn('nothing cut', t.notes['relay_failover'])
        self.relay_not_tried("has its home in region 'ap', which is neither of the two", forced_home='ap')

    def test_no_relay_to_move_to_cuts_nothing(self):
        self.relay_not_tried('cannot reach the US relay', unreachable={US_IP})

    def test_a_home_that_moves_by_itself_before_the_cut_cuts_nothing(self):
        with mock.patch.object(g32, 'settled_home', return_value='us'):  # settled on us; pb status now says eu
            t = self.relay_not_tried("moved from 'us' to 'eu' by itself just before the cut")
        self.assertIn('by itself', t.notes['relay_failover'])

    def test_a_cut_that_loses_the_other_relay_too_is_not_judged(self):
        self.product.cut_takes_both = True
        _, stopped = self.run_row()
        self.assertIsInstance(stopped, V.SetupError)
        self.assertNotIsInstance(stopped, g32.Precondition)
        self.assertIn('also lost the US relay', str(stopped))
        self.assertEqual(len(self.blocks_seen), 1)

    def failed(self, t):
        return [item['step'] for item in t.failed_steps]

    def test_a_healthy_product_passes_every_part(self):
        t, stopped = self.run_row()
        self.assertIsNone(stopped)
        self.assertEqual(self.failed(t), [])
        self.assertEqual(t.notes['carried EU -> US'], 'direct, no relay')
        self.assertIn('relay_failover_seconds', t.notes)
        self.assertIn('edge_back_seconds', t.notes)
        self.assertIn('returned to eu', t.notes['after the unblock'])
        self.assertEqual(self.blocks_seen, [('EU', (EU_IP,)), ('US', (EU_IP,)), ('EU', (EU_IP,))])
        self.assertIn(f"cut the EU relay ['{EU_IP}'] on the EU machine only; its home was region eu, its own region",
                      t.notes['relay_cut'])
        self.assertIn('home in region eu (its own region), loses the EU relay and moves to another region\'s relay within 90 s',
                      self.steps_run(t))
        self.assertNotIn('relay_failover', t.notes)

    def test_with_a_third_region_a_move_to_it_passes_and_staying_put_still_fails(self):
        self.product.third = ('ap',)
        t, stopped = self.run_row(eu_region='eu')  # three regions: the run names the EU one
        self.assertIsNone(stopped)
        self.assertEqual(self.failed(t), [])
        self.assertEqual(t.notes['relay_failover_to'], 'ap')
        with mock.patch.object(self.product, 'home', lambda machine: machine.region):  # never leaves the cut relay
            t, _ = self.run_row(eu_region='eu')
        self.assertTrue(any('relay failover' in step for step in self.failed(t)), t.failed_steps)

    def only(self, broken, *wanted):
        t, stopped = self.run_row(broken)
        self.assertIsNone(stopped, f'{broken}: the body stopped: {stopped!r}')
        failed = self.failed(t)
        self.assertEqual(len(failed), len(wanted), f'{broken}: {t.failed_steps}')
        for part, step in zip(wanted, failed):
            self.assertIn(part, step, broken)
        self.assertTrue(t._broken_asked, broken)
        self.assertFalse(any(machine.offline for machine in self.product.machines.values()), broken)
        return t

    def test_each_sabotage_switch_fails_its_own_part_and_nothing_else(self):
        self.only('us-daemon-stopped', 'exec, ssh and send EU -> US', 'exec, ssh and send US -> EU')
        self.only('console-relays-down', 'the console shows both regions')
        t = self.only('both-relays-blocked', 'relay failover')
        self.assertIn("to leave 'eu' within 90 s", t.failed_steps[0]['reason'])
        self.assertIn("expected one of ['us']", t.failed_steps[0]['reason'])
        t = self.only('survivor-edge-blocked', 'edge failover')
        self.assertIn('requests through the other edge failed', t.failed_steps[0]['reason'])
        self.assertEqual(sorted(meta.load('G-32').breaks), sorted(
            ['us-daemon-stopped', 'console-relays-down', 'both-relays-blocked', 'survivor-edge-blocked']))

    def test_a_machine_with_its_home_in_the_wrong_region_fails_with_the_reason(self):
        self.product.wrong_home = 'EU'
        t, _ = self.run_row()
        self.assertIn("each machine's home relay is in its own region", self.failed(t)[0])
        self.assertIn("home relay region is 'us', expected 'eu'", t.failed_steps[0]['reason'])

    def test_what_carried_the_exec_is_what_pb_status_says_and_only_a_home_relay_will_do(self):
        for carrier, consumer, said in (({'selected_path': 'relay', 'relay_region': 'us'}, None, 'relay in region us'),
                                        ({'selected_path': 'wss', 'relay_region': 'eu'}, None, 'relay in region eu'),
                                        ({'selected_path': 'direct'}, {'path': 'regional_relay',
                                         'relay_region': 'us'}, 'relay in region us')):
            self.product.carrier, self.product.consumer = carrier, consumer
            t, _ = self.run_row()
            self.assertEqual(self.failed(t), [], (carrier, consumer))
            self.assertEqual(t.notes['carried US -> EU'], said)
        for carrier, said in (({'selected_path': 'relay', 'relay_region': 'ap'}, "region 'ap'"),
                              ({'selected_path': 'relay'}, "region ''"),
                              ({'selected_path': 'wss', 'relay_region': 'ap'}, "region 'ap'"),
                              ({'selected_path': 'none'}, 'reports no path in use'),
                              ({'selected_path': 'mixed'}, 'reports no path in use')):
            self.product.carrier, self.product.consumer = carrier, None
            t, _ = self.run_row()
            self.assertEqual([step.split(',')[0] for step in self.failed(t)], ['exec', 'exec'], carrier)
            self.assertIn(said, t.failed_steps[0]['reason'])

    def test_a_home_relay_is_read_only_while_the_machine_holds_a_connection_it_dialed_and_that_is_ended(self):
        t, _ = self.run_row()
        self.assertEqual(self.failed(t), [])
        eu, us = self.product.machines['EU'], self.product.machines['US']
        for machine, peer in ((eu, us), (us, eu)):
            self.assertEqual(machine.dialed, [], 'a held connection was left open')
            held = [connection for connection in machine.holds if str(g32.HOLD) in connection]
            self.assertTrue(held and all(connection[1] == peer.name for connection in held), machine.holds)
            self.assertEqual(len(machine.killed), len(held), 'every held pb exec is ended on the machine too')
            self.assertTrue(all(f"[e]xec {peer.name} --timeout {g32.HOLD}s -- sleep {g32.HOLD}" in script
                                for script in machine.killed), machine.killed)

    def test_the_command_that_ends_a_held_exec_does_not_match_its_own_shell(self):
        pattern = '[e]xec us-machine --timeout 600s -- sleep 600'
        self.assertTrue(re.search(pattern, 'pb exec us-machine --timeout 600s -- sleep 600'))
        self.assertFalse(re.search(pattern, f"bash -c pkill -f -- '{pattern}' || true"))

    def test_a_node_that_shares_a_needed_address_is_never_cut_and_the_gap_is_said(self):
        self.keep = {EU_IP: 'the API host'}
        # the EU machine's home is that node: relay failover says why it cuts nothing; edge failover cuts the other
        t = self.relay_not_tried(f'cutting the EU relay (region eu), the home of the EU machine, would take what the '
                                 f'harness or the machine needs for something else: {EU_IP} is also the API host')
        self.assertEqual({addresses for _, addresses in self.blocks_seen}, {(US_IP,)})
        self.assertIn('also the API host', t.notes['NOT COVERED: losing the EU node'])
        self.assertEqual(self.failed(t), [])

    def test_with_both_nodes_needed_nothing_is_blocked(self):
        self.keep = {EU_IP: 'the API host', US_IP: 'an ssh connection of eu'}
        _, stopped = self.run_row()
        self.assertIsInstance(stopped, V.SetupError)
        self.assertEqual(self.blocks_seen, [])

    def test_a_sabotage_never_blocks_a_needed_address_either(self):
        self.keep = {US_IP: 'the API host'}
        for broken in ('both-relays-blocked', 'survivor-edge-blocked'):
            self.blocks_seen.clear()
            _, stopped = self.run_row(broken)
            self.assertIsInstance(stopped, V.SetupError, broken)
            self.assertNotIn(US_IP, [address for _, addresses in self.blocks_seen for address in addresses])


class SettledHome(unittest.TestCase):
    def settle(self, *homes):
        replies, paused = iter(homes), []

        def wait_until(probe, timeout, what, interval=1.0, error=V.CheckFailed):
            try:
                return probe()
            except AssertionError as problem:
                raise error(str(problem)) from None
        t = types.SimpleNamespace(wait_until=wait_until, pause=lambda seconds, why: paused.append(seconds))
        with mock.patch.object(g32, 'home_region', lambda t, device: next(replies)):
            return g32.settled_home(t, types.SimpleNamespace(label='EU', device=None)), paused

    def test_a_home_counts_only_after_it_has_held(self):
        self.assertEqual(self.settle('us', 'us'), ('us', [g32.SETTLE]))
        self.assertGreater(g32.SETTLE, 10, "longer than the product's dwell before it changes a home")
        for homes, said in ((('', ''), 'names no home relay'), (('us', 'eu'), "moved from 'us' to 'eu'")):
            with self.assertRaises(V.CheckFailed) as caught:
                self.settle(*homes)
            self.assertIn(said, str(caught.exception))


class CutProof(unittest.TestCase):
    def cut(self, answers, present=lambda: None, just_before=None, applied=None):
        replies = iter(answers)

        @contextlib.contextmanager
        def blocked(*a, **k):
            if applied is not None:
                applied.append(True)
            yield types.SimpleNamespace(require_present=present)
        with mock.patch.object(netblock, 'reaches', lambda device, address: next(replies)), \
                mock.patch.object(netblock, 'blocked', blocked):
            with g32.cut_off(None, types.SimpleNamespace(label='eu'), [EU_IP], 'the EU edge', just_before):
                return 'cut'

    def test_a_cut_counts_only_if_the_address_answered_before_and_not_after(self):
        self.assertEqual(self.cut([True, False]), 'cut')
        for answers in ([False], [True, True]):
            with self.assertRaises(V.SetupError):
                self.cut(answers)

        def refuse():
            raise g32.Precondition('relay failover, nothing cut: no')
        applied = []
        with self.assertRaises(g32.Precondition):
            self.cut([True, False], just_before=refuse, applied=applied)
        self.assertEqual(applied, [], 'nothing is blocked when the last look refuses')

        def gone():
            raise V.SetupError('the block was gone before the measurement ended')
        with self.assertRaises(V.SetupError):
            self.cut([True, False], present=gone)


@unittest.skipUnless(shutil.which('node'), 'no node on this host')
class Driver(unittest.TestCase):
    def test_the_page_driver_parses(self):
        path = Path(g32.__file__).with_name('browser') / 'g32_regions.mjs'
        done = subprocess.run(['node', '--check', str(path)], capture_output=True, text=True, timeout=60)
        self.assertEqual(done.returncode, 0, done.stderr)


if __name__ == '__main__':
    unittest.main()
