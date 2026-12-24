import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:paperboat/core/models.dart';
import 'package:paperboat/ui/exit_node.dart';
import 'package:paperboat/ui/format.dart';
import 'package:paperboat/ui/services_list.dart';

import 'fake_core.dart';
import 'harness.dart';

const _mac = '3c:5a:b4:12:9f:01';

Machine publisher({bool canManage = true, bool online = true}) =>
    Machine.fromJson({
      'id': 'm1',
      'alias': 'nas',
      'online': online,
      'state': 'online',
      'canManage': canManage,
      'address': '100.127.0.5',
      'localAddress': '127.100.0.5',
      'udpPorts': [53, 19132],
      'lanServices': [
        {
          'id': 's1',
          'name': 'printer',
          'kind': 'host',
          'target': '192.168.1.20',
          'ports': '80',
          'address': '100.127.128.5',
          'localAddress': '127.100.128.5',
          'host': 'printer.nas.example.test',
        },
        {
          'id': 's2',
          'name': 'office',
          'kind': 'subnet',
          'target': '192.168.1.0/24',
          'ports': '',
          'hosts': [
            {
              'name': '',
              'target': '192.168.1.50',
              'ports': '22',
              'address': '100.127.128.6',
            },
          ],
        },
      ],
    });

void main() {
  testWidgets('a machine lists what it publishes, one tap from its address', (
    tester,
  ) async {
    final core = FakeCore()..wake = {'s1': const WakeStatus(mac: _mac)};
    await pumpApp(tester, core);
    final navigator = tester.state<NavigatorState>(
      find.byType(Navigator).first,
    );
    navigator.push(
      MaterialPageRoute<void>(
        builder: (_) => Scaffold(body: ServicesList(machine: publisher())),
      ),
    );
    await settle(tester);
    expect(find.text('100.127.128.5'), findsOneWidget);
    expect(find.text('100.127.128.6'), findsOneWidget);
    expect(find.text('127.100.128.5'), findsOneWidget);
    expect(find.text('127.100.0.5:19132'), findsOneWidget);

    await tester.tap(find.text('100.127.0.5:19132'));
    await settle(tester);
    expect(find.text('Phone IP copied'), findsOneWidget);

    await tester.ensureVisible(find.text('127.100.128.5'));
    await tester.tap(find.text('127.100.128.5'));
    await settle(tester);
    expect(find.text('Computer IP copied'), findsOneWidget);

    await tester.ensureVisible(find.byTooltip('Open printer in browser'));
    await tester.tap(find.byTooltip('Open printer in browser'));
    await settle(tester);
    expect(
      core.calls,
      contains('browser.open https://printer.nas.example.test'),
    );
    // A subnet's host is reached by its address; it has no page or packet of its own.
    expect(find.byTooltip('Open 192.168.1.50 in browser'), findsNothing);
    expect(find.text('Wake'), findsOneWidget);
  });

  Future<FakeCore> wakeRow(
    WidgetTester tester,
    WakeStatus status, {
    bool online = true,
  }) async {
    final core = FakeCore()..wake = {'s1': status};
    await pumpApp(tester, core);
    final machine = publisher(canManage: false, online: online);
    tester
        .state<NavigatorState>(find.byType(Navigator).first)
        .push(
          MaterialPageRoute<void>(
            builder: (_) => Scaffold(body: ServicesList(machine: machine)),
          ),
        );
    await settle(tester);
    return core;
  }

  bool enabled(WidgetTester tester, String label) =>
      tester
          .widget<OutlinedButton>(
            find.ancestor(
              of: find.text(label),
              matching: find.bySubtype<OutlinedButton>(),
            ),
          )
          .onPressed !=
      null;

  const caveat =
      'Works only if Wake-on-LAN is on in the device’s settings, usually over a cable.';

  testWidgets('Wake asks once, checks, and says the device is on', (
    tester,
  ) async {
    final core = await wakeRow(tester, const WakeStatus(mac: _mac));
    expect(find.text(caveat), findsNothing);
    core.wake = {'s1': const WakeStatus(mac: _mac, state: 'waiting')};
    await tester.ensureVisible(find.text('Wake'));
    await tester.tap(find.text('Wake'));
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 100));
    expect(core.calls, contains('service.wake s1'));
    expect(find.byType(Dialog), findsNothing);
    expect(find.text('Checking for printer…'), findsOneWidget);
    expect(find.text(caveat), findsOneWidget);
    expect(enabled(tester, 'Waking…'), isFalse);

    core.wake = {'s1': const WakeStatus(mac: _mac, state: 'on')};
    await tester.pump(const Duration(seconds: 2));
    await settle(tester);
    expect(find.text('printer is on.'), findsOneWidget);
    expect(enabled(tester, 'Wake'), isTrue);
    final reads = core.calls.length;
    await tester.pump(const Duration(seconds: 10));
    expect(core.calls.length, reads);
  });

  testWidgets('a device that did not wake lists the usual reasons', (
    tester,
  ) async {
    await wakeRow(tester, const WakeStatus(mac: _mac, state: 'no_answer'));
    expect(find.text('printer did not wake up.'), findsOneWidget);
    expect(
      find.text('It is on Wi-Fi; most devices only wake by cable.'),
      findsOneWidget,
    );
    expect(
      find.text('It was unplugged or has no standby power.'),
      findsOneWidget,
    );
    expect(
      find.textContaining('Wake-on-LAN is off in its BIOS'),
      findsOneWidget,
    );
  });

  testWidgets('a packet that was not sent says why', (tester) async {
    await wakeRow(
      tester,
      const WakeStatus(mac: _mac, state: 'not_sent', error: 'No such network.'),
    );
    expect(find.text('nas could not send the wake packet.'), findsOneWidget);
    expect(find.text('No such network.'), findsOneWidget);
  });

  testWidgets('Wake is off while the sharing machine is offline', (
    tester,
  ) async {
    await wakeRow(
      tester,
      const WakeStatus(mac: _mac, state: 'on'),
      online: false,
    );
    expect(enabled(tester, 'Wake'), isFalse);
    expect(
      find.text('nas is offline, so its services can’t be reached or woken.'),
      findsOneWidget,
    );
    expect(find.textContaining('so printer'), findsNothing);
    expect(find.text('printer is on.'), findsNothing);
    expect(find.text(caveat), findsNothing);
  });

  testWidgets('offline, a device with no known network card adds no line', (
    tester,
  ) async {
    await wakeRow(tester, const WakeStatus(), online: false);
    expect(find.textContaining('on once'), findsNothing);
    expect(find.textContaining('is offline'), findsOneWidget);
  });

  testWidgets('a device whose network card is unknown says what to do', (
    tester,
  ) async {
    await wakeRow(tester, const WakeStatus());
    expect(
      find.text('Turn printer on once so nas can learn how to wake it.'),
      findsOneWidget,
    );
    expect(find.text('Wake'), findsNothing);
    expect(find.text(caveat), findsNothing);
  });

  Future<FakeCore> openServices(
    WidgetTester tester,
    Map<String, Object?> machine,
  ) async {
    final core = FakeCore()
      ..onMachines = () async => MachineList([
        Machine.fromJson({
          'id': 'm1',
          'alias': 'nas',
          'online': true,
          'canManage': true,
          ...machine,
        }),
      ]);
    await pumpApp(tester, core);
    await tester.tap(machineNamed('nas'));
    await settle(tester);
    await tester.tap(find.textContaining('Services'));
    await settle(tester);
    return core;
  }

  testWidgets('a machine that publishes nothing points to its page in the '
      'console', (tester) async {
    final core = await openServices(tester, {});
    expect(find.text('Services are set up in the console.'), findsOneWidget);
    await tester.tap(find.text('Open console'));
    await settle(tester);
    expect(
      core.calls.last,
      'browser.open https://console.example.test/machines/m1/services?workspace=w0',
    );
  });

  testWidgets('a published port with a name is listed with its address', (
    tester,
  ) async {
    final core = await openServices(tester, {
      'apps': [
        {'name': 'jellyfin', 'port': 8096, 'host': 'jellyfin.nas.example.test'},
      ],
    });
    expect(find.text('port 8096'), findsOneWidget);
    await tester.tap(find.text('jellyfin'));
    await settle(tester);
    expect(find.text('Address of jellyfin copied'), findsOneWidget);
    await tester.tap(find.byTooltip('Open jellyfin in browser'));
    await settle(tester);
    expect(core.calls.last, contains('://jellyfin.nas.example.test'));
  });

  test('one port is a port, more are ports', () {
    expect(portsText('80'), 'port 80');
    expect(portsText('53/udp'), 'port 53/udp');
    expect(portsText('22,80'), 'ports 22, 80');
    expect(portsText('8000-8100'), 'ports 8000-8100');
  });

  testWidgets('the exit node is chosen under the VPN switch', (tester) async {
    final core = FakeCore()
      ..exits = const ExitNodes([
        ExitNode(id: 'm1', alias: 'homelab', online: true),
      ]);
    await pumpApp(tester, core);
    await tester.tap(find.byType(ExitNodeRow));
    await settle(tester);
    await tester.tap(find.text('homelab'));
    await settle(tester);
    expect(core.calls, contains('exit.set m1'));
    expect(find.text('Through homelab'), findsOneWidget);
  });

  test('an exit node that cannot carry traffic says it is blocked', () {
    for (final state in ['offline', 'not_allowed']) {
      expect(
        exitWord(ExitNode(id: 'm1', alias: 'homelab', state: state)),
        contains('blocked'),
      );
    }
  });
}
