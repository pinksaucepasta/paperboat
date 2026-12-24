import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:paperboat/core/models.dart';
import 'package:paperboat/ui/exit_node.dart';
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
  'udpPorts': [53, 19132],
  'lanServices': [
    {
      'id': 's1',
      'name': 'printer',
      'kind': 'host',
      'target': '192.168.1.20',
      'ports': '80',
      'address': '100.127.128.5',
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

    await tester.tap(find.text('100.127.0.5:19132'));
    await settle(tester);
    expect(find.text('Copied address'), findsOneWidget);

    await tester.tap(find.text('printer'));
    await settle(tester);
    expect(find.text('Copied address of printer'), findsOneWidget);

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

  Future<FakeCore> openForm(WidgetTester tester, {FakeCore? core}) async {
    core ??= FakeCore();
    await pumpApp(tester, core);
    await tester.tap(machineNamed('nas'));
    await settle(tester);
    await tester.tap(find.textContaining('Services'));
    await settle(tester);
    await tester.tap(find.text('New service'));
    await settle(tester);
    return core;
  }

  Future<void> press(WidgetTester tester, String label) async {
    await tester.ensureVisible(find.text(label).last);
    await tester.tap(find.text(label).last);
    await settle(tester);
  }

  Finder field(String label) => find.widgetWithText(TextField, label);

  testWidgets('a port is published from its machine, named as the console '
      'names it', (tester) async {
    final core = await openForm(
      tester,
      core: FakeCore()
        ..onMachines = () async =>
            MachineList([nas], localDomain: 'example.test'),
    );
    await tester.enterText(field('Port'), '8096');
    await settle(tester);
    expect(find.textContaining('jellyfin.nas.'), findsOneWidget);
    await press(tester, 'Publish');
    expect(core.calls, contains('service.publish m1 port jellyfin 8096  '));
    expect(find.text('Published jellyfin.studio.example.test'), findsOneWidget);
    expect(find.text('New service on nas'), findsNothing);
  });

  testWidgets('a device and a network are shared through the machine', (
    tester,
  ) async {
    final core = await openForm(tester);
    await press(tester, 'Device');
    await tester.enterText(field('IP or DNS name'), '192.168.1.20');
    await tester.enterText(field('Name'), 'Printer');
    await tester.enterText(field('Ports'), '22, 80');
    await settle(tester);
    await press(tester, 'Publish');
    expect(
      core.calls,
      contains('service.publish m1 host printer 0 192.168.1.20 22, 80'),
    );

    await press(tester, 'New service');
    await press(tester, 'Network');
    await tester.enterText(field('Range'), '192.168.1.0/24');
    await settle(tester);
    await press(tester, 'Publish');
    // An empty name is the core's to make, from the range.
    expect(
      core.calls,
      contains('service.publish m1 subnet  0 192.168.1.0/24 '),
    );
  });

  testWidgets('a refusal stays on the form in the server’s words', (
    tester,
  ) async {
    const refusal =
        'Paperboat could not publish it: A machine already has this name.';
    final core = await openForm(
      tester,
      core: FakeCore()..publishError = failure('refused', refusal),
    );
    await tester.enterText(field('Port'), '3000');
    await settle(tester);
    await press(tester, 'Publish');
    expect(find.text(refusal), findsOneWidget);
    expect(find.text('New service on nas'), findsOneWidget);
    expect(core.calls, contains('service.publish m1 port app-3000 3000  '));
  });

  testWidgets('the machine is offered as an exit node', (tester) async {
    final core = await openForm(tester);
    await press(tester, 'Exit node');
    await press(tester, 'Offer as exit node');
    expect(core.calls, contains('exit.offer m1 true'));
    expect(find.text('nas is now an exit node'), findsOneWidget);
  });

  testWidgets('an offer is stopped only after asking', (tester) async {
    final core = FakeCore()
      ..onMachines = () async => MachineList([
        Machine.fromJson({
          'id': 'm1',
          'alias': 'nas',
          'online': true,
          'canManage': true,
          'exitNodeOffered': true,
        }),
      ]);
    await openForm(tester, core: core);
    await press(tester, 'Exit node');
    await press(tester, 'Stop offering');
    expect(core.calls.where((c) => c.startsWith('exit.offer')), isEmpty);
    await press(tester, 'Stop offering');
    expect(core.calls, contains('exit.offer m1 false'));
  });

  testWidgets('who cannot manage a machine is offered nothing to publish', (
    tester,
  ) async {
    final core = FakeCore()
      ..onMachines = () async => MachineList([publisher(canManage: false)]);
    await pumpApp(tester, core);
    await tester.tap(machineNamed('nas'));
    await settle(tester);
    await tester.tap(find.textContaining('Services'));
    await settle(tester);
    expect(find.text('New service'), findsNothing);
  });

  testWidgets('a published port with a name is listed with its address', (
    tester,
  ) async {
    final core = FakeCore()
      ..onMachines = () async => MachineList([
        Machine.fromJson({
          'id': 'm1',
          'alias': 'nas',
          'online': true,
          'apps': [
            {
              'name': 'jellyfin',
              'port': 8096,
              'host': 'jellyfin.nas.example.test',
            },
          ],
        }),
      ]);
    await pumpApp(tester, core);
    await tester.tap(machineNamed('nas'));
    await settle(tester);
    await tester.tap(find.textContaining('Services'));
    await settle(tester);
    expect(find.text('port 8096'), findsOneWidget);
    await tester.tap(find.text('jellyfin'));
    await settle(tester);
    expect(find.text('Copied address of jellyfin'), findsOneWidget);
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
