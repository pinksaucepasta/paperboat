import 'dart:async';

import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:paperboat/core/events.dart';
import 'package:paperboat/core/models.dart';
import 'package:paperboat/widgets/skeleton.dart';

import 'fake_core.dart';
import 'harness.dart';

void main() {
  testWidgets('lists machines with status words, names and addresses', (
    tester,
  ) async {
    await pumpApp(tester, FakeCore());
    expect(find.text('nas'), findsOneWidget);
    expect(find.text('Connected'), findsOneWidget);
    expect(find.text('nas.example.test'), findsOneWidget);
    expect(find.text('100.127.0.5'), findsOneWidget);
    expect(find.text('laptop'), findsOneWidget);
    expect(find.text('Last seen 3 h ago'), findsOneWidget);
  });

  testWidgets('shows placeholders while the list loads', (tester) async {
    final core = FakeCore()..onMachines = () => Completer<MachineList>().future;
    await pumpApp(tester, core);
    expect(find.byType(Skeleton), findsWidgets);
    expect(find.text('nas'), findsNothing);
  });

  testWidgets('an empty account is told how to add a machine', (tester) async {
    final core = FakeCore()..onMachines = () async => const MachineList([]);
    await pumpApp(tester, core);
    expect(find.text('Add your first machine'), findsOneWidget);
    expect(
      find.text('Run one command on a computer to add it.'),
      findsOneWidget,
    );
  });

  testWidgets('a failed load shows the message and Retry loads again', (
    tester,
  ) async {
    const message =
        'Paperboat could not reach the server. Check the connection.';
    final core = FakeCore()
      ..onMachines = () async => throw failure('network', message);
    await pumpApp(tester, core);
    expect(find.text('Couldn’t load machines.'), findsOneWidget);
    expect(find.text(message), findsOneWidget);

    core.onMachines = () async => MachineList([nas]);
    await tester.tap(find.text('Retry'));
    await settle(tester);
    expect(find.text('nas'), findsOneWidget);
    expect(find.text('Couldn’t load machines.'), findsNothing);
  });

  testWidgets('the offline banner follows network events', (tester) async {
    final core = FakeCore();
    await pumpApp(tester, core);
    expect(find.text('You are offline.'), findsNothing);

    core.emit(const NetworkEvent(false));
    await settle(tester);
    expect(find.text('You are offline.'), findsOneWidget);
    expect(find.text('nas'), findsOneWidget);

    core.emit(const NetworkEvent(true));
    await settle(tester);
    expect(find.text('You are offline.'), findsNothing);
  });

  testWidgets('search filters by name and says when nothing matches', (
    tester,
  ) async {
    await pumpApp(tester, FakeCore());
    await tester.enterText(find.byType(TextField), 'lap');
    await settle(tester);
    expect(find.text('laptop'), findsOneWidget);
    expect(find.text('nas'), findsNothing);

    await tester.enterText(find.byType(TextField), 'zzz');
    await settle(tester);
    expect(find.text('No machines match these filters'), findsOneWidget);

    await tester.tap(find.byTooltip('Clear search'));
    await settle(tester);
    expect(find.text('nas'), findsOneWidget);
    expect(find.text('laptop'), findsOneWidget);
  });

  testWidgets('pulling down refreshes the list', (tester) async {
    final core = FakeCore();
    await pumpApp(tester, core);
    expect(core.calls.where((c) => c == 'machines.list').length, 1);

    await tester.fling(find.text('nas'), const Offset(0, 400), 1000);
    await settle(tester);
    await tester.pump(const Duration(seconds: 2));
    expect(core.calls.where((c) => c == 'machines.list').length, 2);
  });

  testWidgets('a machine that disappears leaves the list', (tester) async {
    final core = FakeCore();
    await pumpApp(tester, core);
    core.onMachines = () async => MachineList([nas]);
    await tester.fling(find.text('nas'), const Offset(0, 400), 1000);
    await settle(tester);
    await tester.pump(const Duration(seconds: 2));
    await settle(tester);
    expect(find.text('laptop'), findsNothing);
    expect(find.text('nas'), findsOneWidget);
  });

  testWidgets('2.0 text scale does not overflow the Machines list', (
    tester,
  ) async {
    await pumpApp(tester, FakeCore(), textScale: 2.0);
    expect(find.text('nas'), findsOneWidget);
    expect(tester.takeException(), isNull);
  });

  testWidgets('every control on the list is at least 48dp', (tester) async {
    final handle = tester.ensureSemantics();
    await pumpApp(tester, FakeCore());
    await expectLater(tester, meetsGuideline(androidTapTargetGuideline));
    handle.dispose();
  });

  testWidgets('a tablet gets a navigation rail instead of a bottom bar', (
    tester,
  ) async {
    await pumpApp(tester, FakeCore(), size: tablet);
    expect(find.byType(NavigationRail), findsOneWidget);
    expect(find.byType(NavigationBar), findsNothing);
  });

  testWidgets('a phone gets the bottom bar with four tabs', (tester) async {
    await pumpApp(tester, FakeCore());
    expect(find.byType(NavigationBar), findsOneWidget);
    for (final label in ['Machines', 'Files', 'VPN', 'Settings']) {
      expect(find.text(label), findsWidgets);
    }
  });

  testWidgets('opening a machine shows its terminal, files and names', (
    tester,
  ) async {
    await pumpApp(tester, FakeCore());
    await tester.tap(find.text('nas'));
    await settle(tester);
    expect(find.text('New terminal'), findsOneWidget);
    expect(find.text('Send files'), findsOneWidget);
    expect(find.text('127.100.0.5'), findsOneWidget);
    expect(
      find.text('Turn on the VPN to open this machine in a browser.'),
      findsOneWidget,
    );
  });

  testWidgets('an offline machine cannot start a terminal', (tester) async {
    await pumpApp(tester, FakeCore());
    await tester.tap(find.text('laptop'));
    await settle(tester);
    expect(find.text('laptop is offline'), findsOneWidget);
    expect(
      tester
          .widget<FilledButton>(
            find.ancestor(
              of: find.text('New terminal'),
              matching: find.bySubtype<FilledButton>(),
            ),
          )
          .onPressed,
      isNull,
    );
  });
}
