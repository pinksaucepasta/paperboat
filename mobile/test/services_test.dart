import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:paperboat/core/models.dart';
import 'package:paperboat/ui/exit_node.dart';
import 'package:paperboat/ui/format.dart';
import 'package:paperboat/ui/services_list.dart';
import 'package:paperboat/widgets/copy.dart';

import 'fake_core.dart';
import 'harness.dart';

const _mac = '3c:5a:b4:12:9f:01';

Machine publisher({
  bool canManage = true,
  bool online = true,
  String? printerHost = 'printer.nas.example.test',
}) => Machine.fromJson({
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
      'host': ?printerHost,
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
  Future<FakeCore> openList(
    WidgetTester tester, {
    WakeStatus status = const WakeStatus(mac: _mac),
    bool online = true,
    String? printerHost = 'printer.nas.example.test',
  }) async {
    final core = FakeCore()..wake = {'s1': status};
    await pumpApp(tester, core);
    final machine = publisher(
      canManage: false,
      online: online,
      printerHost: printerHost,
    );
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

  Future<void> open(WidgetTester tester, String row) async {
    await reach(tester, find.text(row));
    await tester.tap(find.text(row));
    await settle(tester);
  }

  /// The sheet is a lazy list: scrolls it until [finder] is built.
  Future<void> inSheet(WidgetTester tester, Finder finder) async {
    await reach(tester, finder, within: find.byType(BottomSheet));
    await settle(tester);
  }

  testWidgets('the list is rows only: name, address and ports, a chevron', (
    tester,
  ) async {
    await openList(tester);
    expect(find.text('192.168.1.20 · port 80'), findsOneWidget);
    expect(find.text('Port 19132'), findsOneWidget);
    expect(find.text('100.127.0.5 · port 19132'), findsOneWidget);
    expect(find.byIcon(Icons.chevron_right), findsWidgets);
    expect(find.byType(CopyRow), findsNothing);
    expect(find.byType(OutlinedButton), findsNothing);
    expect(find.text('Wake'), findsNothing);
    expect(find.textContaining('Wake-on-LAN'), findsNothing);
    // Nothing is known of the device's state until a wake.
    expect(dotSaying('On'), findsNothing);
    expect(dotSaying('Offline'), findsNothing);
  });

  testWidgets('a tap opens the details, with each address to copy', (
    tester,
  ) async {
    final core = await openList(tester);
    await open(tester, 'printer');
    expect(copyRow('printer.nas.example.test'), findsOneWidget);
    await inSheet(tester, copyRow('100.127.128.5'));
    await tester.tap(find.text('100.127.128.5'));
    await settle(tester);
    expect(find.text('Phone IP copied'), findsOneWidget);
    await inSheet(tester, find.text(_mac));
    expect(find.text('Network card'), findsOneWidget);
    await inSheet(tester, find.text('Open in browser'));
    await tester.tap(find.text('Open in browser'));
    await settle(tester);
    expect(
      core.calls,
      contains('browser.open https://printer.nas.example.test'),
    );
  });

  testWidgets('two buttons side by side, or one across the sheet', (
    tester,
  ) async {
    await openList(tester);
    await open(tester, 'printer');
    await inSheet(tester, find.text('Wake'));
    final browser = find.ancestor(
      of: find.text('Open in browser'),
      matching: find.bySubtype<FilledButton>(),
    );
    final wake = find.ancestor(
      of: find.text('Wake'),
      matching: find.bySubtype<OutlinedButton>(),
    );
    expect(tester.getTopLeft(browser).dy, tester.getTopLeft(wake).dy);
    expect(tester.getSize(browser).width, tester.getSize(wake).width);
  });

  testWidgets('Wake alone is filled and takes the width', (tester) async {
    await openList(tester, printerHost: null);
    await open(tester, 'printer');
    await inSheet(tester, find.text('Wake'));
    expect(find.text('Open in browser'), findsNothing);
    final wake = find.ancestor(
      of: find.text('Wake'),
      matching: find.bySubtype<FilledButton>(),
    );
    expect(
      tester.getSize(wake).width,
      tester.getSize(find.byType(BottomSheet)).width - 32,
    );
  });

  testWidgets('a UDP port and a subnet host have no actions', (tester) async {
    await openList(tester);
    await open(tester, '192.168.1.50');
    expect(copyRow('100.127.128.6'), findsOneWidget);
    expect(find.text('Open in browser'), findsNothing);
    expect(find.text('Wake'), findsNothing);
  });

  T button<T extends ButtonStyleButton>(WidgetTester tester, String label) =>
      tester.widget<T>(
        find.ancestor(of: find.text(label), matching: find.bySubtype<T>()),
      );

  bool enabled(WidgetTester tester, [String label = 'Wake']) =>
      button<ButtonStyleButton>(tester, label).onPressed != null;

  const caveat = 'Only works if Wake-on-LAN is on.';

  testWidgets('Wake asks once, checks, and says the device is on', (
    tester,
  ) async {
    final core = await openList(tester);
    await open(tester, 'printer');
    await inSheet(tester, find.text('Wake'));
    expect(find.text(caveat), findsOneWidget);
    core.wake = {'s1': const WakeStatus(mac: _mac, state: 'waiting')};
    await tester.tap(find.text('Wake'));
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 100));
    expect(core.calls, contains('service.wake s1'));
    expect(find.byType(Dialog), findsNothing);
    expect(find.text('Checking, up to 2 minutes'), findsOneWidget);
    expect(find.byType(CircularProgressIndicator), findsOneWidget);
    expect(enabled(tester, 'Waking'), isFalse);

    core.wake = {'s1': const WakeStatus(mac: _mac, state: 'on')};
    await tester.pump(const Duration(seconds: 2));
    await settle(tester);
    expect(find.text('printer is on.'), findsOneWidget);
    expect(enabled(tester), isTrue);
    final reads = core.calls.length;
    await tester.pump(const Duration(seconds: 10));
    expect(core.calls.length, reads);
  });

  testWidgets('after a failed wake the reasons are under the row', (
    tester,
  ) async {
    await openList(
      tester,
      status: const WakeStatus(mac: _mac, state: 'no_answer'),
    );
    expect(dotSaying('Offline'), findsOneWidget);
    expect(find.text('Offline'), findsNothing);
    expect(find.textContaining('did not wake up'), findsNothing);
    await open(tester, 'printer');
    await inSheet(
      tester,
      find.text('It was unplugged or has no standby power.'),
    );
    expect(find.text('printer did not wake up.'), findsOneWidget);
    expect(
      find.text('It is on Wi-Fi; most devices only wake by cable.'),
      findsOneWidget,
    );
    expect(
      find.textContaining('Wake-on-LAN is off in its BIOS'),
      findsOneWidget,
    );
  });

  testWidgets('a packet that was not sent says why', (tester) async {
    await openList(
      tester,
      status: const WakeStatus(
        mac: _mac,
        state: 'not_sent',
        error: 'No such network.',
      ),
    );
    await open(tester, 'printer');
    await inSheet(tester, find.text('No such network.'));
    expect(find.text('nas could not send the wake packet.'), findsOneWidget);
  });

  testWidgets('offline, rows say Offline and Wake is off', (tester) async {
    await openList(tester, online: false);
    expect(dotSaying('Offline'), findsWidgets);
    expect(find.text('Offline'), findsNothing);
    expect(find.textContaining('is offline'), findsNothing);
    await open(tester, 'printer');
    await inSheet(tester, find.text('Wake'));
    expect(find.text('nas is offline.'), findsOneWidget);
    expect(enabled(tester), isFalse);
  });

  testWidgets('a device whose network card is unknown says what to do', (
    tester,
  ) async {
    await openList(tester, status: const WakeStatus());
    await open(tester, 'printer');
    await inSheet(tester, find.text('Wake'));
    expect(find.text('Turn it on once so it can be woken.'), findsOneWidget);
    expect(enabled(tester), isFalse);
    expect(find.text('Network card'), findsNothing);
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
    expect(find.text('jellyfin.nas.example.test · port 8096'), findsOneWidget);
    await tester.tap(find.text('jellyfin'));
    await settle(tester);
    expect(copyRow('jellyfin.nas.example.test'), findsOneWidget);
    await reach(
      tester,
      find.text('Open in browser'),
      within: find.byType(BottomSheet),
    );
    await settle(tester);
    await tester.tap(find.text('Open in browser'));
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
