import 'dart:async';

import 'package:flutter_test/flutter_test.dart';
import 'package:paperboat/core/events.dart';
import 'package:material_ui/material_ui.dart';
import 'package:paperboat/core/models.dart';
import 'package:paperboat/state/machines_model.dart' show LoadState;
import 'package:paperboat/theme/motion.dart';
import 'package:paperboat/ui/machine_order.dart';
import 'package:paperboat/ui/paged_list.dart';
import 'package:paperboat/widgets/async_content.dart';
import 'package:paperboat/widgets/skeleton.dart';

import 'fake_core.dart';
import 'harness.dart';

Widget _content(LoadState state) => MaterialApp(
  home: Scaffold(
    body: AsyncContent(
      state: state,
      skeleton: const Skeleton(height: 16),
      ready: (_) => const Text('the rows'),
      failed: (_) => const Text('it failed'),
    ),
  ),
);

int _terminalReads(FakeCore core) =>
    core.calls.where((c) => c.startsWith('terminals.list')).length;

void main() {
  group('async content', () {
    testWidgets('shows nothing for 300 ms, then a skeleton that fades in', (
      tester,
    ) async {
      await tester.pumpWidget(_content(LoadState.loading));
      await tester.pump(const Duration(milliseconds: 250));
      expect(find.byType(Skeleton), findsNothing);
      await tester.pump(const Duration(milliseconds: 100));
      expect(find.byType(Skeleton), findsOneWidget);
    });

    testWidgets('an answer before the delay never shows a skeleton', (
      tester,
    ) async {
      await tester.pumpWidget(_content(LoadState.loading));
      await tester.pump(const Duration(milliseconds: 100));
      await tester.pumpWidget(_content(LoadState.ready));
      await tester.pump();
      expect(find.byType(Skeleton), findsNothing);
      await tester.pump(Motion.skeletonDelay);
      expect(find.byType(Skeleton), findsNothing);
      expect(find.text('the rows'), findsOneWidget);
    });

    testWidgets('the rows cross-fade over the skeleton, which then goes', (
      tester,
    ) async {
      await tester.pumpWidget(_content(LoadState.loading));
      await tester.pump(
        Motion.skeletonDelay + const Duration(milliseconds: 300),
      );
      expect(find.byType(Skeleton), findsOneWidget);
      await tester.pumpWidget(_content(LoadState.ready));
      await tester.pump(const Duration(milliseconds: 60));
      // Mid-fade both are in the tree: the rows are not cut in over a blank.
      expect(find.text('the rows'), findsOneWidget);
      expect(find.byType(Skeleton), findsOneWidget);
      await tester.pump(Motion.fade);
      expect(find.byType(Skeleton), findsNothing);
    });

    testWidgets('a failure shows its own content', (tester) async {
      await tester.pumpWidget(_content(LoadState.failed));
      await tester.pump(Motion.fade);
      expect(find.text('it failed'), findsOneWidget);
    });
  });

  group('lists kept and refreshed', () {
    testWidgets('a page left and chosen again stays built and reads quietly', (
      tester,
    ) async {
      final core = FakeCore()
        ..terminals = [
          const TerminalRow(
            id: 'work',
            name: 'work',
            machineId: 'm1',
            state: 'running',
          ),
        ];
      // Home shows the running terminal too.
      Finder inList({bool offstage = false}) => find.descendant(
        of: find.byType(PagedList<TerminalRow>, skipOffstage: !offstage),
        matching: find.text('work', skipOffstage: !offstage),
        skipOffstage: !offstage,
      );
      await pumpApp(tester, core);
      await openDrawerTo(tester, 'Terminals');
      expect(inList(), findsOneWidget);
      final first = _terminalReads(core);

      await openDrawerTo(tester, 'Machines');
      // Still built under Machines, so the list, its scroll and its search are as they were left.
      expect(inList(offstage: true), findsOneWidget);
      expect(inList(), findsNothing);

      core.listGate = Completer<void>();
      await openDrawerTo(tester, 'Terminals');
      // The rows show at once while the read behind them is still out.
      expect(inList(), findsOneWidget);
      expect(find.byType(Skeleton), findsNothing);
      expect(_terminalReads(core), first + 1);
      core.listGate!.complete();
      await settle(tester);
      expect(inList(), findsOneWidget);
    });
  });

  group('lists kept on the phone', () {
    testWidgets('a cold start shows the kept first page while the read runs', (
      tester,
    ) async {
      final core = FakeCore()
        ..keptTerminalPage = const Paged(
          [
            TerminalRow(
              id: 'kept',
              name: 'kept session',
              machineId: 'm1',
              state: 'running',
            ),
          ],
          1,
          null,
        )
        ..listGate = Completer<void>();
      await pumpApp(tester, core);
      await openDrawerTo(tester, 'Terminals');
      expect(find.text('kept session'), findsOneWidget);
      expect(find.byType(Skeleton), findsNothing);
      core.listGate!.complete();
      await settle(tester);
      // The read's answer replaces what was kept.
      expect(find.text('kept session'), findsNothing);
    });
  });

  testWidgets(
    'the core is told when the app leaves and returns to the screen',
    (tester) async {
      final core = FakeCore();
      await pumpApp(tester, core);
      // The framework only allows the steps in order: resumed, inactive, hidden, paused, and back the same way.
      for (final state in [
        AppLifecycleState.inactive,
        AppLifecycleState.hidden,
        AppLifecycleState.paused,
      ]) {
        tester.binding.handleAppLifecycleStateChanged(state);
      }
      await tester.pump();
      expect(core.calls, contains('app.foreground false'));
      for (final state in [
        AppLifecycleState.hidden,
        AppLifecycleState.inactive,
        AppLifecycleState.resumed,
      ]) {
        tester.binding.handleAppLifecycleStateChanged(state);
      }
      await tester.pump();
      expect(core.calls.last, isNot('app.foreground false'));
      expect(core.calls, contains('app.foreground true'));
    },
  );

  group('live updates from the core', () {
    testWidgets(
      'terminals moved: the terminal lists read again, the others do not',
      (tester) async {
        final core = FakeCore();
        await pumpApp(tester, core);
        await openDrawerTo(tester, 'Terminals');
        final before = _terminalReads(core);

        core.emit(const DataChangedEvent({'tunnels'}));
        await settle(tester);
        expect(_terminalReads(core), before);

        core.emit(const DataChangedEvent({'terminals'}));
        await settle(tester);
        expect(_terminalReads(core), before + 1);
      },
    );

    testWidgets('machines moved: the machine list reads again', (tester) async {
      final core = FakeCore();
      await pumpApp(tester, core);
      final before = core.calls.where((c) => c == 'machines.list').length;
      core.emit(const DataChangedEvent({'machines'}));
      await settle(tester);
      expect(core.calls.where((c) => c == 'machines.list').length, before + 1);
    });
  });

  test('a picker sheet keeps each machine where it first showed it', () {
    final order = MachineOrder();
    expect(order.of([nas, laptop]).map((m) => m.id), [nas.id, laptop.id]);
    // The list came back in another order (a refresh while the sheet is open): nothing moves.
    expect(order.of([laptop, nas]).map((m) => m.id), [nas.id, laptop.id]);
    // A machine that appears comes last; one that is gone drops out.
    expect(order.of([desk, laptop, nas]).map((m) => m.id), [
      nas.id,
      laptop.id,
      desk.id,
    ]);
    expect(order.of([desk, nas]).map((m) => m.id), [nas.id, desk.id]);
  });

  test('machines that cannot be chosen come after all that can', () {
    final order = MachineOrder().of([
      desk,
      laptop,
      nas,
      pi,
    ], can: (m) => m.canReceiveLater);
    expect(order.map((m) => m.alias), ['nas', 'pi', 'laptop', 'desk']);
  });
}
