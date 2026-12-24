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
