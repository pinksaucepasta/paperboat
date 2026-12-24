import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:paperboat/core/models.dart';
import 'package:paperboat/ui/exit_node.dart';
import 'package:paperboat/ui/format.dart';
import 'package:paperboat/ui/services_list.dart';

import 'fake_core.dart';
import 'harness.dart';

Machine publisher({bool canManage = true}) => Machine.fromJson({
  'id': 'm1',
  'alias': 'nas',
  'online': true,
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
    final core = FakeCore();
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
    await tester.tap(find.byTooltip('Wake printer'));
    await settle(tester);
    expect(core.calls, contains('service.wake s1'));
    // A subnet's host is reached by its address; it has no page or packet of its own.
    expect(find.byTooltip('Open 192.168.1.50 in browser'), findsNothing);
    expect(find.byTooltip('Wake 192.168.1.50'), findsNothing);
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
