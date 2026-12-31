// Lists must not stay behind what happened: each test is one order of reads and changes that did.
import 'dart:async';

import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';
import 'package:paperboat/core/models.dart';

import 'fake_core.dart';
import 'harness.dart';

List<TerminalRow> _terminals(int n) => [
  for (var i = 0; i < n; i++)
    TerminalRow(id: 't$i', name: 'term$i', machineId: 'm1', state: 'running'),
];

/// Drags the list on screen to its end, where the next page is asked for.
Future<void> _toEnd(WidgetTester tester) async {
  await tester.drag(
    find.byType(ListView).hitTestable().last,
    const Offset(0, -20000),
  );
  await settle(tester);
}

void main() {
  testWidgets('the next page is read after a refresh that ran during it', (
    tester,
  ) async {
    final core = FakeCore()..terminals = _terminals(60);
    final models = await pumpApp(tester, core);
    await openDrawerTo(tester, 'Terminals');
    final held = core.listGate = Completer<void>();
    await _toEnd(tester); // the second page is asked for and held
    models.lists.refresh({'terminals'});
    await tester.pump();
    core.listGate = null;
    held.complete();
    await settle(tester);
    await _toEnd(tester);
    await _toEnd(tester);
    expect(find.text('term59'), findsOneWidget);
  });

  testWidgets('a list paged further is still read again, as far as it was', (
    tester,
  ) async {
    final core = FakeCore()..terminals = _terminals(60);
    final models = await pumpApp(tester, core);
    await openDrawerTo(tester, 'Terminals');
    await _toEnd(tester);
    await _toEnd(tester);
    expect(find.text('term59'), findsOneWidget);
    core.terminals = [
      ..._terminals(59),
      const TerminalRow(
        id: 't59',
        name: 'renamed',
        machineId: 'm1',
        state: 'running',
      ),
    ];
    models.lists.refresh({'terminals'});
    await settle(tester);
    expect(find.text('renamed'), findsOneWidget);
  });

  testWidgets('a shared machine’s terminals are read again while shown', (
    tester,
  ) async {
    const shared = Machine(
      id: 'm9',
      alias: 'team-host',
      online: true,
      ownerAccount: 'a2',
      canTerminal: true,
      platform: 'linux',
    );
    final core = FakeCore()
      ..onMachines = (() async => const MachineList([shared]));
    await pumpApp(tester, core);
    await tester.tap(find.text('team-host'));
    await settle(tester);
    core.terminals = const [
      TerminalRow(id: 'x', name: 'fresh', machineId: 'm9', state: 'running'),
    ];
    // The server's events do not tell of another account's machine.
    await tester.pump(const Duration(seconds: 30));
    await settle(tester);
    expect(find.text('fresh'), findsOneWidget);
  });

  testWidgets('a change while the machines are read is read once more', (
    tester,
  ) async {
    final core = FakeCore();
    final machines = (await pumpApp(tester, core)).machines;
    final answers = <Completer<MachineList>>[];
    core.onMachines = () => (answers..add(Completer())).last.future;
    final first = machines.load(silent: true);
    final second = machines.load(silent: true); // something changed meanwhile
    answers[0].complete(MachineList([nas]));
    await tester.pump();
    expect(answers, hasLength(2));
    answers[1].complete(MachineList([nas, laptop]));
    await Future.wait([first, second]);
    expect(machines.machines, hasLength(2));
  });
}
