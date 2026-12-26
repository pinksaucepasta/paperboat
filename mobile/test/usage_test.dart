import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';
import 'package:paperboat/core/events.dart';
import 'package:paperboat/core/models.dart';
import 'package:paperboat/core/usage_models.dart';
import 'package:paperboat/ui/machine_detail_screen.dart';
import 'package:paperboat/ui/usage_screen.dart';

import 'fake_core.dart';
import 'harness.dart';

Future<void> openUsage(WidgetTester tester, FakeCore core) async {
  core.onMachines = () async => MachineList([nas, laptop, desk, pi]);
  await pumpApp(tester, core);
  await tester.tap(find.byTooltip('Open navigation menu'));
  await settle(tester);
  final entry = find.descendant(
    of: find.byType(Drawer),
    matching: find.text('Usage'),
  );
  await reach(tester, entry, within: find.byType(Drawer));
  await tester.tap(entry);
  await settle(tester);
}

void main() {
  test('amounts and speeds are written as the console writes them', () {
    expect(trafficBytes(1328000000), '1.3 GB');
    expect(trafficBytes(664000000), '664 MB');
    expect(trafficBytes(999), '999 B');
    expect(amountText(8000000000), '8 GB');
    expect(usedOfText(1328000000, 8000000000), '1.3 of 8 GB');
    expect(usedOfText(509000000, 8000000000), '509 MB of 8 GB');
    expect(speedText(1), '1 Mbit/s');
    expect(speedText(2.5), '2.5 Mbit/s');
    expect(speedText(0.512), '512 kbit/s');
  });

  test('a part that could not be read keeps what it had', () {
    final before = usageFixture();
    final after = const UsageSummary(trafficError: 'no').over(before);
    expect(after.traffic, same(before.traffic));
    expect(after.at, before.at);
    // Absent without an error is not allowed to be seen: nothing is kept.
    expect(after.included, isNull);
  });

  testWidgets('included traffic, the period and the top machines', (
    tester,
  ) async {
    final core = FakeCore()..usageSummary = usageFixture();
    await openUsage(tester, core);
    expect(find.text('6.7 GB left', findRichText: true), findsOneWidget);
    expect(find.text('1.3 of 8 GB'), findsOneWidget);
    expect(find.text('Resets Jan 3'), findsOneWidget);
    expect(find.text('This billing period'), findsOneWidget);
    expect(find.text('2.8 GB'), findsOneWidget);
    expect(find.text('old-thinkpad'), findsOneWidget);
    await tester.tap(find.text('nas'));
    await settle(tester);
    expect(find.byType(MachineDetailScreen), findsOneWidget);
    await tester.pageBack();
    await settle(tester);
    await reach(tester, find.text('Details in the console'));
    await tester.tap(find.text('Details in the console'));
    await settle(tester);
    expect(
      core.calls.where((c) => c.startsWith('browser.open ')).single,
      startsWith('browser.open https://console.example.test/usage?workspace='),
    );
  });

  testWidgets('the figures update while the page is open', (tester) async {
    final core = FakeCore()..usageSummary = usageFixture();
    await openUsage(tester, core);
    core.usageSummary = usageFixture(usedUp: true);
    await tester.pump(const Duration(minutes: 1));
    await settle(tester);
    expect(find.text('Slowed to 1 Mbit/s until Jan 3'), findsOneWidget);
  });

  testWidgets('used up says the speed and until when', (tester) async {
    await openUsage(
      tester,
      FakeCore()..usageSummary = usageFixture(usedUp: true),
    );
    expect(find.text('Slowed to 1 Mbit/s until Jan 3'), findsOneWidget);
    expect(find.text('8.3 of 8 GB used. Nothing is cut off.'), findsOneWidget);
  });

  testWidgets('on your own edges there is no limit', (tester) async {
    await openUsage(
      tester,
      FakeCore()..usageSummary = usageFixture(ownEdges: true),
    );
    expect(find.text('Unlimited'), findsOneWidget);
    expect(find.text('On your own edges: no limit.'), findsOneWidget);
  });

  testWidgets('an unknown amount is never shown as zero', (tester) async {
    final core = FakeCore()
      ..usageSummary = UsageSummary(
        includedError: 'Paperboat could not load the included traffic.',
        traffic: usageFixture().traffic,
      );
    await openUsage(tester, core);
    expect(find.text('Not available right now'), findsOneWidget);
    expect(find.textContaining('left'), findsNothing);
    expect(find.text('0 B'), findsNothing);
  });

  testWidgets('offline keeps the last numbers and says so', (tester) async {
    final core = FakeCore()
      ..keptUsageSummary = usageFixture()
      ..usageError = failure('network', 'Check the connection and try again.');
    await openUsage(tester, core);
    core.emit(const NetworkEvent(false));
    await settle(tester);
    expect(find.text('You are offline.'), findsOneWidget);
    expect(
      find.text('Couldn’t update. Numbers from 5 minutes ago.'),
      findsOneWidget,
    );
    expect(find.text('2.8 GB'), findsOneWidget);
    // Back again: a pull reads anew and the note goes.
    core
      ..usageError = null
      ..usageSummary = usageFixture(usedUp: true);
    await tester.fling(find.text('2.8 GB'), const Offset(0, 400), 1000);
    await tester.pumpAndSettle();
    expect(find.textContaining('Couldn’t update'), findsNothing);
    expect(find.text('Slowed to 1 Mbit/s until Jan 3'), findsOneWidget);
  });

  testWidgets('nothing read yet: the failure, Retry and the console', (
    tester,
  ) async {
    final core = FakeCore()
      ..usageError = failure('network', 'Check the connection and try again.');
    await openUsage(tester, core);
    expect(find.text('Couldn’t load usage.'), findsOneWidget);
    expect(find.text('Details in the console'), findsOneWidget);
    core
      ..usageError = null
      ..usageSummary = usageFixture();
    await tester.tap(find.text('Retry'));
    await settle(tester);
    expect(find.text('2.8 GB'), findsOneWidget);
  });

  testWidgets('what the account may not see is left out without an error', (
    tester,
  ) async {
    await openUsage(tester, FakeCore());
    expect(
      find.text('Usage is not shown to you in this workspace.'),
      findsOneWidget,
    );
    expect(find.text('Details in the console'), findsOneWidget);
  });
}
