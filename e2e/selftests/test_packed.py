"""Packed cells: which machines a cell gets, their places on shared hosts, and that a place is a container of the cell's
own. The claim code is the real one over test_mac_last's fake runner tool. No ssh, no docker."""
import os
import platform
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest import mock

from e2e.core import context, meta, platforms as P, plan, verdict as V
from e2e.fixtures import controller_pb, devices, hostbudget, packed, pool
from e2e.platforms.container import PackedDevice
from e2e.platforms.linux import LinuxDevice
from e2e.selftests.test_hostbudget import world_of
from e2e.suites.golden import g13_ssh

BOARD = ''.join(f'linuxpool-{slot} up FREE\n' for slot in range(1, 5))


class Kinds(unittest.TestCase):
    def test_a_cell_gets_the_lightest_machine_all_its_rows_allow(self):
        self.assertEqual(plan.machine_kind(['G-10', 'G-11']), 'plain')
        self.assertEqual(plan.machine_kind(['G-12', 'G-13']), 'systemd')
        self.assertEqual(plan.machine_kind(['G-10', 'G-47']), 'real')
        for test_id in ('G-32', 'G-45', 'G-47', 'G-48'):
            self.assertEqual(plan.machine_kind([test_id]), 'real', test_id)
        for test_id in ('G-37', 'G-39', 'G-46', 'G-51', 'G-59', 'G-60', 'G-61'):  # docker, iptables, nft: measured 2026-12-17
            self.assertEqual(plan.machine_kind([test_id]), 'systemd', test_id)

    def test_the_runner_tells_the_cell_and_e2e_pack_0_turns_it_off(self):
        with mock.patch.dict(os.environ, {'E2E_PACK': ''}):
            self.assertEqual(plan.cell_env(['G-10']), {'E2E_MACHINES': 'plain'})
            self.assertEqual(plan.cell_env(['G-04']), {'E2E_MACHINES': 'systemd'})
            self.assertEqual(plan.cell_env(['G-47']), {'E2E_REAL_HOSTS': '1', 'E2E_MACHINES': '', 'E2E_REBOOT_HOSTS': '1'})
        with mock.patch.dict(os.environ, {'E2E_PACK': '0'}):
            self.assertEqual(plan.cell_env(['G-10']), {'E2E_MACHINES': ''})

    def test_the_plan_counts_a_packed_machine_as_its_share_of_a_host(self):
        with mock.patch.dict(os.environ, {'E2E_PACK': '', 'E2E_PACK_UNITS': '10'}):
            self.assertEqual(plan.machine_hosts(2, ['G-10'], P.LINUX), 0.2)
            self.assertEqual(plan.machine_hosts(2, ['G-13'], P.LINUX), 0.4)
            self.assertEqual(plan.machine_hosts(4, ['G-07'], P.ALPINE), 0.4)
            self.assertEqual(plan.machine_hosts(2, ['G-47'], P.LINUX), 2)


class CircleLease(unittest.TestCase):
    def test_a_circlepool_host_must_cover_the_cells_whole_need(self):
        """A cell never starts on a host that ends under it: capped at 1800 s, a cell that needs more took a circlepool
        host with half an hour left."""
        host = mock.Mock(**{'run.return_value.stdout': 'lease-left 3000\n'})
        with mock.patch.object(pool, 'static_hosts', return_value={}), mock.patch.object(pool, 'lease_left', return_value=None):
            with self.assertRaisesRegex(V.SetupError, 'its lease ends in 3000s, the cell needs 4000s'):
                pool.require_lease(host, 'circlepool-3', 4000)
            self.assertEqual(pool.require_lease(host, 'circlepool-3', 2900), 3000)


class Places(unittest.TestCase):
    def setUp(self):
        self.world = world_of(self, BOARD)
        patch = mock.patch.dict(os.environ, {'E2E_PACK_UNITS': '4'})
        patch.start()
        self.addCleanup(patch.stop)

    def held(self):
        return sorted(path.name for path in self.world.locks.glob('*') if (path / 'owner').exists())

    def take(self, ticket, machines, weight=1, count=0):
        claims = hostbudget.take_all(ticket, count, 100, f'golden {ticket}', {}, machines=machines, weight=weight)
        if claims:
            self.addCleanup(hostbudget.release, claims)
        return claims

    def test_cells_share_hosts_and_the_last_one_out_frees_them(self):
        first = self.take('a', 3)
        second = self.take('b', 3)
        one = first[0].name
        self.assertEqual([c.name for c in first], [one] * 3)
        other = second[1].name
        self.assertEqual([c.name for c in second], [one, other, other], 'the free unit first, then a new host')
        self.assertNotEqual(one, other)
        self.assertEqual(self.held(), sorted([one, other]))
        hostbudget.release(first)
        self.assertEqual(self.held(), sorted([one, other]), 'the other cell is still on it')
        hostbudget.release(second)
        self.assertEqual(self.held(), [])

    def test_a_heavier_machine_takes_more_of_a_host(self):
        claims = self.take('a', 3, weight=2)
        names = [c.name for c in claims]
        self.assertEqual((names[0] == names[1], names[1] == names[2]), (True, False), names)

    def test_only_a_pool_runner_holds_containers(self):
        with mock.patch.object(pool, 'candidates', lambda *a: ['az-static', 'linuxpool-2']):
            self.assertEqual([c.name for c in self.take('a', 2)], ['linuxpool-2'] * 2)

    def test_a_new_pack_host_is_swept_and_a_kept_one_is_joined_by_nobody(self):
        claims = self.take('a', 1)
        ran = [str(call) for call in pool.golden_host(claims[0].name).run.call_args_list]
        self.assertTrue(any('name=az-box-c' in call for call in ran), ran)
        claims[0].keep('its container could not be removed')
        self.assertNotEqual(self.take('b', 1)[0].name, claims[0].name)

    def test_a_smoke_that_names_a_packed_machine_runs_inside_it(self):
        from e2e.fixtures import smoke_g31k, smoke_g36
        host = mock.Mock(alias='linuxpool-1', **{'argv.return_value': ['ssh', '-o', 'A=b', 'linuxpool-1', '']})
        device = PackedDevice('x', P.UBUNTU, host)
        for module in (smoke_g36, smoke_g31k):
            self.assertEqual(module.ssh_prefix(device),
                             f'ssh -o A=b linuxpool-1 sudo -n docker exec -i -e HOME=/root {device.container}')

    def test_it_takes_all_or_nothing(self):
        for slot in (1, 2, 3):
            (self.world.locks / f'linuxpool-{slot}').mkdir(parents=True)
            (self.world.locks / f'linuxpool-{slot}' / 'owner').write_text('another lane\n')
        self.assertIsNone(self.take('a', 8))
        self.assertEqual(self.held(), ['linuxpool-1', 'linuxpool-2', 'linuxpool-3'])

    def test_a_host_of_known_size_holds_what_its_memory_does(self):
        with mock.patch.dict(os.environ, {'E2E_PACK_UNITS': ''}):
            self.assertEqual(hostbudget.pack_units(None), hostbudget.PACK_UNITS)
            self.assertEqual(hostbudget.pack_units(8_070_000), 20)
            self.assertEqual(hostbudget.pack_units(7_962_872), 20, 'a circlepool host')
            self.assertEqual(hostbudget.pack_units(32_000_000), hostbudget.PACK_MAX)
            self.assertEqual(hostbudget.pack_units(1_000_000), 2)


class Machines(unittest.TestCase):
    def claim(self, kind, test_id='G-10', require_lease=None):
        world = world_of(self, BOARD)
        if require_lease:  # after the world's own fake
            patch = mock.patch.object(pool, 'require_lease', require_lease)
            patch.start()
            self.addCleanup(patch.stop)
        calls = []

        def boxpool(*arguments, **_):
            calls.append(arguments)
            return subprocess.CompletedProcess([], 0, '', '')
        def host(name):
            return mock.MagicMock(alias=name, claimed_as=name, **{'probe.return_value': True, 'run.return_value.code': 0,
                                                                 'run.return_value.output': 'MemTotal: 16374000 kB\n'})
        for patch in (mock.patch.dict(os.environ, {'E2E_MACHINES': kind}), mock.patch.object(packed, 'boxpool', boxpool),
                      mock.patch.object(pool, 'golden_host', host),
                      mock.patch.object(devices.uninstall, 'check'), mock.patch.object(devices.removal_logs, 'save_after'),
                      mock.patch.object(PackedDevice, 'cleanup', lambda self: calls.append(('cleanup', self.label))),
                      mock.patch.object(LinuxDevice, 'cleanup', lambda self: calls.append(('cleanup', self.label)))):
            patch.start()
            self.addCleanup(patch.stop)
        test = meta.golden('G-12', title='t', platforms=(P.LINUX,), asserts=['a'], timeout=60, needs=('devices:2',),
                           breaks={'x': 'break x'})(lambda t: None).golden
        t = world.cell(test, P.LINUX)
        found = [devices.acquire(t, role, P.LINUX) for role in ('client', 'target')]
        return world, t, found, calls

    def test_after_the_reservation_a_machine_asks_only_what_is_left_of_the_cells_lease(self):
        """golden-20261217: the reservation found 1855 s on circlepool-7 for a need of 1800; 86 s later the packed
        machine's own check asked 1800 again and failed the cell (39 cells and fixtures)."""
        asked, clock = [], [1_000_000.0]

        def require_lease(host, name, need, log=None):
            asked.append(need)
            clock[0] += 86
            return 9000
        with mock.patch.object(devices.time, 'time', lambda: clock[0]):
            self.claim('plain', require_lease=require_lease)
        need = asked[0]
        self.assertEqual(asked[-1], need - 86, asked)
        self.assertTrue(all(value <= need for value in asked), asked)

    def test_plain_machines_are_containers_of_their_own_on_one_shared_host(self):
        world, t, (client, target), _ = self.claim('plain')
        self.assertIsInstance(client, PackedDevice)
        self.assertNotEqual((client.container, client.label), (target.container, target.label))
        self.assertEqual(client.os, 'container')
        self.assertEqual(len([e for e in world.events if e[0] == 'take']), 1, 'one host for both')

    def test_systemd_machines_are_boxes_started_on_the_host_and_removed_with_the_cell(self):
        world, t, (client, target), calls = self.claim('systemd')
        self.assertIsInstance(client, LinuxDevice)
        boxes = [c for c in calls if c[0] == 'box']
        self.assertEqual(len(boxes), 2)
        self.assertEqual(boxes[0][1], boxes[1][1], 'both on the one shared host')
        self.assertTrue(all(c[2].startswith(pool.CELL_BOX_PREFIX) for c in boxes), boxes)
        self.assertEqual(len({c[2] for c in boxes}), 2)

    def test_a_box_that_cannot_start_is_removed_and_fails_the_setup(self):
        calls = []

        def boxpool(*arguments, **_):
            calls.append(arguments[0])
            return subprocess.CompletedProcess([], 1 if arguments[0] == 'box' else 0, 'no docker', '')
        with mock.patch.object(packed, 'boxpool', boxpool):
            with self.assertRaisesRegex(V.SetupError, 'no docker'):
                packed.machine(P.LINUX, 'x', mock.Mock(alias='linuxpool-1'), 'systemd', lambda result: None)
        self.assertEqual(calls, ['box', 'unbox'])

    def test_a_cells_own_box_is_offered_to_nobody(self):
        hosts = {name: pool.StaticHost(name, name, P.LINUX) for name in ('az-box-c0abc', 'az-box-b2-1')}
        with mock.patch.object(pool, 'static_hosts', return_value=hosts), mock.patch.object(pool.guard, 'require_golden'):
            board = 'az-box-c0abc up FREE\naz-box-b2-1 up FREE\n'
            self.assertEqual(pool.static_candidates(P.LINUX_POOL, board, {})[0], ['az-box-b2-1'])


class Hold(unittest.TestCase):
    def test_a_circlepool_host_can_be_taken_as_long_as_the_harness_offers_it(self):
        # `runner take` wants the hold plus 20 minutes of lease left: a circlepool host (60 minutes) for its first half hour
        self.assertLessEqual((pool.hold_minutes('circlepool-3') + pool.TAKE_MARGIN_MINUTES) * 60, 1800)
        self.assertGreater(pool.hold_minutes('circlepool-3') * 60, pool.RENEW_SECONDS)
        for name in ('linuxpool-3', 'winpool-3', 'az-wu2-3'):
            self.assertEqual(pool.hold_minutes(name), pool.HOLD_MINUTES, name)


class Rename(unittest.TestCase):
    def box(self, code=0):
        device = PackedDevice.__new__(PackedDevice)
        device.hostname, device.container, device.run_uid = 'old', 'pbe2e-ubuntu-1', None
        device.host = mock.Mock()
        device.host.run.return_value = mock.Mock(code=code, stderr='refused')
        return device

    def test_the_host_renames_in_the_containers_uts_namespace(self):
        device = self.box()
        device.set_hostname('g08-aaf978-4db4')
        rename, hosts = [call.args[0] for call in device.host.run.call_args_list]
        self.assertIn('[ "$pid" -gt 1 ] && sudo -n nsenter -t "$pid" -u hostname g08-aaf978-4db4', rename)
        self.assertIn('{{.State.Pid}}', rename)
        self.assertIn('/etc/hosts', hosts)
        self.assertNotIn('--privileged', hosts)
        self.assertEqual(device.hostname, 'g08-aaf978-4db4')

    def test_a_refused_rename_or_a_name_that_is_no_host_name_changes_nothing(self):
        device = self.box(code=1)
        self.assertRaises(V.SetupError, device.set_hostname, 'g08-x')
        self.assertEqual((device.hostname, device.host.run.call_count), ('old', 1))
        self.assertRaises(ValueError, device.set_hostname, 'x; reboot')


class ControllerPbClient(unittest.TestCase):
    def client(self, code=0):
        ran = []

        def docker(*arguments, **_):
            ran.append(arguments)
            return mock.Mock(returncode=code if arguments[0] == 'run' else 0, stderr='no docker')

        with tempfile.TemporaryDirectory() as made:
            (Path(made) / controller_pb.binary_name(platform.machine())).write_bytes(b'build')
            with mock.patch.object(controller_pb, 'docker', docker), \
                    mock.patch.object(controller_pb.build, 'manifest', return_value=Path(made) / 'manifest.json'), \
                    mock.patch.object(controller_pb.Client, 'run') as pb:
                if code:
                    self.assertRaises(V.SetupError, controller_pb.Client, mock.Mock(), mock.Mock())
                    return None, ran
                client = controller_pb.Client(mock.Mock(), mock.Mock())
                self.addCleanup(shutil.rmtree, client.home, ignore_errors=True)
                return client, ran

    def test_pb_runs_in_a_container_of_its_own_never_on_the_controller(self):
        client, ran = self.client()
        script = client.binary.read_text()
        self.assertIn(f'docker exec -i --user {os.getuid()}:{os.getgid()} $flags -e HOME={client.home} {client.container} '
                      f'{client.home}/build/pb "$@"', script)
        self.assertEqual(subprocess.run(['sh', '-n', str(client.binary)], check=False).returncode, 0)
        self.assertEqual(ran[0][0], 'run')
        self.assertIn(f'useradd -o -u {os.getuid()}', ran[1][-1])
        self.assertIn(f'{client.home}:{client.home}', ran[0])
        self.assertEqual((client.home / 'build' / 'pb').read_bytes(), b'build')
        self.assertEqual(client.env()['TMPDIR'], str(client.home / 'tmp'))
        with mock.patch.object(controller_pb, 'docker', lambda *a, **_: ran.append(a) or mock.Mock(returncode=0)), \
                mock.patch.object(client, 'run'):
            client.close()
        self.assertEqual(ran[-1], ('rm', '-f', client.container))
        self.assertFalse(client.home.exists())

    def test_no_container_is_a_setup_failure_and_leaves_nothing(self):
        _, ran = self.client(code=1)
        self.assertEqual(ran[-1][0], 'rm')


class RotatedHostKey(unittest.TestCase):
    def test_a_box_that_got_new_host_keys_is_forgotten_by_name_and_others_are_left_alone(self):
        box = mock.Mock(box_on='linuxpool-1', host=mock.Mock(claimed_as='az-box-cab12'))
        with mock.patch.object(packed.subprocess, 'run', return_value=mock.Mock(returncode=0)) as run:
            packed.forget_host_key(box)
            packed.forget_host_key(mock.Mock(box_on=None))
        self.assertEqual(run.call_count, 1)
        self.assertEqual(run.call_args.args[0],
                         ['ssh-keygen', '-q', '-f', str(packed.BOX_KNOWN_HOSTS), '-R', 'az-box-cab12'])

    def test_a_key_that_could_not_be_forgotten_is_a_setup_failure(self):
        box = mock.Mock(box_on='linuxpool-1', host=mock.Mock(claimed_as='az-box-cab12'))
        with mock.patch.object(packed.subprocess, 'run', return_value=mock.Mock(returncode=255, stderr='no')):
            self.assertRaises(V.SetupError, packed.forget_host_key, box)

    def test_g13_forgets_it_after_each_change_of_the_keys(self):
        t, device = mock.Mock(), mock.Mock(platform=P.LINUX, box_on='linuxpool-1')
        with mock.patch.object(g13_ssh.packed, 'forget_host_key') as forget:
            g13_ssh.rotate_host_key(t, device)
            g13_ssh.set_host_key(t, device, 'private', 'public')
        self.assertEqual(forget.call_args_list, [mock.call(device), mock.call(device)])

    def test_a_box_the_jump_host_refused_a_channel_for_is_made_again(self):
        # golden G-35 windows #1 2026-12-17: boxpool.sh's plain ssh met the busy jump host's refusal (ssh.REFUSED)
        refused = mock.Mock(returncode=255, stdout='', stderr='channel 0: open failed: administratively prohibited: '
                            'open failed\nstdio forwarding failed\n')
        made, other = mock.Mock(returncode=0, stdout='', stderr=''), mock.Mock(returncode=1, stdout='', stderr='full')
        host = mock.Mock(alias='linuxpool-1')
        for answers, works in (([refused, made], True), ([other, made], False), ([refused] * 6, False)):
            with mock.patch.object(packed, 'boxpool', side_effect=answers) as box, \
                    mock.patch.object(packed, 'drop_box', return_value='') as drop, \
                    mock.patch.object(packed.time, 'sleep'), mock.patch.object(packed.pool, 'golden_host'):
                if works:
                    self.assertIsInstance(packed.machine(P.LINUX, 'm', host, 'box', print), LinuxDevice)
                    self.assertEqual((box.call_count, drop.call_count), (2, 1))
                else:
                    self.assertRaises(V.SetupError, packed.machine, P.LINUX, 'm', host, 'box', print)
                    self.assertEqual(box.call_count, drop.call_count)


if __name__ == '__main__':
    unittest.main()
