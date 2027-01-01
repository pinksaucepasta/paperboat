import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';
import 'package:paperboat/core/events.dart';
import 'package:paperboat/core/models.dart';
import 'package:paperboat/core/usage_models.dart';
import 'package:paperboat/ui/usage_parts.dart';
import 'package:paperboat/widgets/tap_row.dart';

import 'fake_core.dart';
import 'harness.dart';

/// Tall, so the whole page is built: a list builds only what is near the screen.
const _tall = Size(412, 2000);

Future<void> openUsage(
  WidgetTester tester,
  FakeCore core, {
  Size size = _tall,
  double textScale = 1.0,
}) async {
  core.onMachines = () async => MachineList([nas, laptop, desk, pi]);
  await pumpApp(tester, core, size: size, textScale: textScale);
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

Future<void> press(WidgetTester tester, String text) async {
  await tester.ensureVisible(find.text(text));
  await tester.pumpAndSettle();
  await tester.tap(find.text(text));
  await settle(tester);
}

bool chosen(WidgetTester tester, String name) =>
    tester.widget<ChoiceChip>(find.widgetWithText(ChoiceChip, name)).selected;

void main() {
  test('amounts and speeds are written as the console writes them', () {
    expect(trafficBytes(1328000000), '1.3 GB');
    expect(trafficBytes(8000000000), '8.0 GB');
    expect(trafficBytes(999), '999 B');
    expect(speedText(1), '1 Mbit/s');
    expect(speedText(2.5), '2.5 Mbit/s');
    expect(speedText(0.512), '512 kbit/s');
  });

  test('a part that could not be read keeps what it had', () {
    final before = usageFixture();
    final after = const UsageSummary(
      period: 'billing',
      trafficError: 'no',
    ).over(before);
    expect(after.traffic, same(before.traffic));
    expect(after.at, before.at);
    // Absent without an error is not allowed to be seen: nothing is kept.
    expect(after.included, isNull);
    // Another period's traffic is not this one's.
    expect(
      const UsageSummary(period: '7d', trafficError: 'no').over(before).traffic,
      isNull,
    );
    // A server that said it has no billing still has none when a later read of it fails.
    final own = usageFixture(selfHosted: true);
    expect(
      const UsageSummary(includedError: 'no').over(own).includedError,
      isNull,
    );
  });

  testWidgets('managed: included traffic, the period and the machines', (
    tester,
  ) async {
    await openUsage(tester, FakeCore()..usageSummary = usageFixture());
    for (final text in [
      'Included traffic',
      '6.7 GB',
      'left of 8.0 GB',
      'Resets Jan 3',
      'Traffic',
      'Total',
      '2.8 GB',
      'Sent 1.7 GB',
      'Received 1.1 GB',
      'By machine',
      'Sent 1.0 GB',
      'Received 680 MB',
      'old-thinkpad',
    ]) {
      expect(find.text(text), findsOneWidget, reason: text);
    }
    // A row's bar is that machine's own paths.
    final bar = tester.widget<Meter>(
      find.descendant(
        of: find.ancestor(
          of: find.text('laptop'),
          matching: find.byType(TapRow),
        ),
        matching: find.byType(Meter),
      ),
    );
    expect(bar.parts.map((p) => p.bytes), [660000000, 172000000, 0]);
    expect(chosen(tester, 'This billing period'), isTrue);
    expect(chosen(tester, 'Combined'), isTrue);
    expect(find.text('Add bandwidth'), findsNothing);
    expect(find.text('Details in the console'), findsNothing);
    await tester.tap(find.byTooltip('About hosted traffic'));
    await settle(tester);
    expect(find.text('What counts'), findsOneWidget);
    expect(
      find.textContaining('8.0 GB a month, shared by tunnels'),
      findsOneWidget,
    );
  });

  testWidgets('a machine opens its own usage by resource', (tester) async {
    final core = FakeCore()
      ..onUsage = (period, machine) => usageFixture(machine: machine);
    await openUsage(tester, core);
    await press(tester, 'nas');
    expect(core.calls, contains('usage.get m1'));
    expect(find.text('By resource'), findsOneWidget);
    expect(find.text('Tunnel'), findsOneWidget);
    expect(find.text('Terminal'), findsOneWidget);
    expect(find.text('Files'), findsOneWidget);
    expect(find.text('Included traffic'), findsNothing);
  });

  testWidgets('a period is chosen and read', (tester) async {
    final core = FakeCore()
      ..onUsage = (period, machine) =>
          usageFixture(period: period, sparse: period != null);
    await openUsage(tester, core);
    await press(tester, 'Last 7 days');
    expect(core.calls, contains('usage.get 7d'));
    expect(chosen(tester, 'Last 7 days'), isTrue);
    // The total and the chart's peak: all of it in one day.
    expect(find.text('42.0 MB'), findsNWidgets(2));
    // It stays chosen when the page is read again.
    await tester.pump(const Duration(minutes: 1));
    await settle(tester);
    expect(core.calls.where((c) => c == 'usage.get 7d'), hasLength(2));
  });

  testWidgets('own relays and edges can be shown alone', (tester) async {
    await openUsage(
      tester,
      FakeCore()..usageSummary = usageFixture(ownNodes: true),
    );
    await press(tester, 'Self-hosted');
    expect(find.text('Direct'), findsNothing);
    expect(find.text('155 MB'), findsWidgets);
    expect(find.text('100%'), findsOneWidget);
  });

  testWidgets('self-hosted has no billing and no billing words', (
    tester,
  ) async {
    await openUsage(
      tester,
      FakeCore()
        ..features = {}
        ..usageSummary = usageFixture(selfHosted: true, sparse: true),
    );
    expect(find.text('Included traffic'), findsNothing);
    expect(find.textContaining('billing'), findsNothing);
    expect(find.textContaining('Resets'), findsNothing);
    expect(find.text('All nodes'), findsNothing);
    expect(chosen(tester, 'Last 30 days'), isTrue);
    // The total and the chart's peak: all of it in one day.
    expect(find.text('42.0 MB'), findsNWidgets(2));
    expect(find.text('By machine'), findsOneWidget);
  });

  testWidgets('self-hosted with own nodes names them as the console does', (
    tester,
  ) async {
    await openUsage(
      tester,
      FakeCore()
        ..features = {}
        ..usageSummary = usageFixture(selfHosted: true, ownNodes: true),
    );
    expect(chosen(tester, 'All nodes'), isTrue);
    expect(find.text('Global nodes'), findsOneWidget);
    expect(find.text('Own nodes'), findsOneWidget);
    expect(find.text('Managed'), findsNothing);
  });

  testWidgets('used up says the speed and offers more', (tester) async {
    final core = FakeCore()..usageSummary = usageFixture();
    await openUsage(tester, core);
    core.usageSummary = usageFixture(usedUp: true);
    // The figures update while the page is open.
    await tester.pump(const Duration(minutes: 1));
    await settle(tester);
    expect(find.text('Slowed to 1 Mbit/s until Jan 3'), findsOneWidget);
    expect(find.text('Resets Jan 3'), findsOneWidget);
    expect(find.text('Change plan'), findsOneWidget);
    await press(tester, 'Add bandwidth');
    expect(
      core.calls.where((c) => c.startsWith('browser.open ')).single,
      startsWith(
        'browser.open https://console.example.test/billing?workspace=',
      ),
    );
  });

  testWidgets('who cannot buy is told whom to ask', (tester) async {
    await openUsage(
      tester,
      FakeCore()..usageSummary = usageFixture(usedUp: true, canBuy: false),
    );
    expect(
      find.text('Ask the owner or a billing admin to add bandwidth.'),
      findsOneWidget,
    );
    expect(find.text('Add bandwidth'), findsNothing);
  });

  testWidgets('on your own edges there is no limit', (tester) async {
    await openUsage(
      tester,
      FakeCore()..usageSummary = usageFixture(ownEdges: true),
    );
    expect(find.text('Unlimited'), findsOneWidget);
    expect(find.textContaining('Resets'), findsNothing);
    await tester.tap(find.byTooltip('About hosted traffic'));
    await settle(tester);
    expect(find.textContaining('never counted or limited'), findsOneWidget);
  });

  testWidgets('an empty period says so', (tester) async {
    await openUsage(
      tester,
      FakeCore()..usageSummary = usageFixture(empty: true),
    );
    expect(find.text('No traffic in this period.'), findsOneWidget);
    expect(find.text('By machine'), findsNothing);
    expect(find.textContaining('%'), findsNothing);
  });

  testWidgets('a touched bar reads out its own numbers', (tester) async {
    await openUsage(tester, FakeCore()..usageSummary = usageFixture());
    final chart = tester.getRect(
      find.byWidgetPredicate((w) => w is SizedBox && w.height == 120),
    );
    await tester.tapAt(chart.centerRight - const Offset(2, 0));
    await settle(tester);
    expect(find.textContaining('Dec 22: '), findsOneWidget);
  });

  testWidgets('the first ten machines, then all of them', (tester) async {
    final fixture = usageFixture();
    final view = fixture.traffic!.views['all']!;
    await openUsage(
      tester,
      FakeCore()
        ..usageSummary = UsageSummary(
          traffic: Traffic(
            views: {
              'all': TrafficView(
                totalBytes: view.totalBytes,
                rows: [
                  for (var i = 1; i <= 12; i++)
                    UsageRow('x$i', 'box-$i', down: (13 - i) * 1000),
                ],
              ),
            },
          ),
        ),
    );
    expect(find.text('Top machines'), findsOneWidget);
    expect(find.text('box-11'), findsNothing);
    await press(tester, 'Show all 12');
    expect(find.text('box-12'), findsOneWidget);
    expect(find.text('Show top 10'), findsOneWidget);
  });

  testWidgets('an unknown amount is never shown as zero', (tester) async {
    await openUsage(
      tester,
      FakeCore()
        ..usageSummary = UsageSummary(
          includedError: 'Paperboat could not load the included traffic.',
          traffic: usageFixture().traffic,
        ),
    );
    expect(find.text('Not available right now'), findsOneWidget);
    expect(find.textContaining('left of'), findsNothing);
  });

  testWidgets('a split that could not be read says so', (tester) async {
    final fixture = usageFixture();
    await openUsage(
      tester,
      FakeCore()
        ..usageSummary = UsageSummary(
          included: fixture.included,
          splitFailed: true,
          traffic: fixture.traffic,
        ),
    );
    expect(find.text('Couldn’t load the split.'), findsOneWidget);
    expect(find.text('Retry'), findsOneWidget);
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
    await tester.fling(find.text('2.8 GB'), const Offset(0, 800), 1000);
    await tester.pumpAndSettle();
    expect(find.textContaining('Couldn’t update'), findsNothing);
    expect(find.text('Slowed to 1 Mbit/s until Jan 3'), findsOneWidget);
  });

  testWidgets('nothing read yet: the failure and Retry', (tester) async {
    final core = FakeCore()
      ..usageError = failure('network', 'Check the connection and try again.');
    await openUsage(tester, core);
    expect(find.text('Couldn’t load usage.'), findsOneWidget);
    core
      ..usageError = null
      ..usageSummary = usageFixture();
    await press(tester, 'Retry');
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
  });

  // An overflow fails the test by itself.
  for (final (size, scale) in [
    (const Size(320, 568), 1.0),
    (const Size(320, 568), 2.0),
    (const Size(412, 915), 2.0),
    (const Size(800, 360), 1.0),
  ]) {
    testWidgets('it fits ${size.width}x${size.height} at text $scale', (
      tester,
    ) async {
      final core = FakeCore()..usageSummary = usageFixture(usedUp: true);
      await openUsage(tester, core, size: size, textScale: scale);
      for (final next in [
        usageFixture(ownNodes: true),
        usageFixture(selfHosted: true, sparse: true),
        usageFixture(machine: 'm1'),
      ]) {
        for (var i = 0; i < 6; i++) {
          await tester.drag(find.byType(ListView).last, const Offset(0, -500));
          await settle(tester);
        }
        expect(tester.takeException(), isNull);
        core.usageSummary = next;
        await tester.pump(const Duration(minutes: 1));
        await settle(tester);
        for (var i = 0; i < 6; i++) {
          await tester.drag(find.byType(ListView).last, const Offset(0, 500));
          await settle(tester);
        }
      }
    });
  }
}
