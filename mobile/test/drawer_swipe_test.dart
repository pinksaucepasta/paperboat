import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';
import 'package:paperboat/core/files_models.dart';
import 'package:paperboat/core/models.dart';

import 'fake_core.dart';
import 'harness.dart';

void main() {
  Future<void> swipe(WidgetTester tester, Offset from, double dx) async {
    await tester.timedDragFrom(
      from,
      Offset(dx, 0),
      const Duration(milliseconds: 200),
    );
    await settle(tester);
  }

  testWidgets('a swipe to the right from the page opens the drawer, and one '
      'to the left closes it', (tester) async {
    await pumpApp(tester, FakeCore());
    // Past the edge that Android's back gesture takes.
    await swipe(tester, const Offset(80, 500), 120);
    expect(find.byType(Drawer), findsOneWidget);
    await swipe(tester, const Offset(280, 500), -250);
    expect(find.byType(Drawer), findsNothing);
  });

  testWidgets('not to the left, from the right half, or while scrolling', (
    tester,
  ) async {
    await pumpApp(tester, FakeCore());
    await swipe(tester, const Offset(150, 500), -120);
    await swipe(tester, const Offset(220, 500), 120);
    await tester.timedDragFrom(
      const Offset(80, 600),
      const Offset(20, -200),
      const Duration(milliseconds: 200),
    );
    await settle(tester);
    expect(find.byType(Drawer), findsNothing);
  });

  testWidgets('the open terminals still scroll sideways', (tester) async {
    final core = FakeCore()
      ..terminals = [
        for (var i = 0; i < 6; i++)
          TerminalRow(
            id: 's$i',
            name: 'shell-$i',
            machineId: 'm1',
            machine: 'nas',
            state: 'attached',
          ),
      ];
    await pumpApp(tester, core);
    final strip = tester.getCenter(find.text('shell-0'));
    final before = tester.getTopLeft(find.text('shell-0')).dx;
    await swipe(tester, strip, -80);
    final scrolled = tester.getTopLeft(find.text('shell-0')).dx;
    expect(scrolled, lessThan(before));
    await swipe(tester, Offset(40, strip.dy), 60);
    expect(tester.getTopLeft(find.text('shell-0')).dx, greaterThan(scrolled));
    expect(find.byType(Drawer), findsNothing);
  });

  testWidgets('an Inbox row: right opens the drawer, left deletes', (
    tester,
  ) async {
    final core = FakeCore()
      ..onInbox = () async =>
          InboxList([const InboxFile(id: 'f1', name: 'report.pdf', size: 9)]);
    await pumpApp(tester, core);
    await openDrawerTo(tester, 'Files');
    final row = Offset(80, tester.getCenter(find.text('report.pdf')).dy);
    await swipe(tester, row, 120);
    expect(find.byType(Drawer), findsOneWidget);
    await swipe(tester, const Offset(280, 500), -250);
    expect(find.text('report.pdf'), findsOneWidget);
    await swipe(tester, Offset(330, row.dy), -300);
    expect(find.text('report.pdf'), findsNothing);
  });
}
