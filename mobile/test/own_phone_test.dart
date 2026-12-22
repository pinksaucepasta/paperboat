import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';
import 'package:paperboat/core/events.dart';
import 'package:paperboat/core/models.dart';

import 'fake_core.dart';
import 'harness.dart';

void main() {
  testWidgets('the phone in hand is in the list by its name', (tester) async {
    final core = FakeCore();
    await pumpApp(tester, core);
    core.emit(const VpnEvent(VpnState(VpnPhase.on, address: '100.127.0.1')));
    await settle(tester);
    expect(machineNamed('Pixel 9'), findsOneWidget);
    // Every phone has the same one, so it says nothing in a list.
    expect(machineNamed('100.127.0.1'), findsNothing);
    expect(find.byTooltip('Open terminal on Pixel 9'), findsNothing);
    expect(find.text('Paperboat needs an update'), findsNothing);

    await tester.ensureVisible(find.byTooltip('Actions for Pixel 9'));
    await tester.tap(find.byTooltip('Actions for Pixel 9'));
    await settle(tester);
    expect(find.text('Details'), findsOneWidget);
    for (final item in ['Open terminal', 'Open in browser', 'Send files']) {
      expect(find.text(item), findsNothing);
    }
    await tester.tap(find.text('Rename'));
    await settle(tester);
    await tester.enterText(find.byType(TextField).last, 'Kitchen phone');
    await tester.tap(find.widgetWithText(TextButton, 'Save'));
    await settle(tester);
    expect(core.calls, contains('device.rename Kitchen phone'));
    expect(machineNamed('Kitchen phone'), findsOneWidget);

    await tester.tap(machineNamed('Kitchen phone'));
    await settle(tester);
    expect(find.text('Model'), findsOneWidget);
    expect(copyRow('100.127.0.1'), findsOneWidget);
  });

  testWidgets('it is not offered as a machine to send files to', (
    tester,
  ) async {
    await pumpApp(tester, FakeCore());
    await openDrawerTo(tester, 'Files');
    await tester.tap(find.text('Send files'));
    await settle(tester);
    expect(find.text('nas'), findsOneWidget);
    expect(find.text('Pixel 9'), findsNothing);
  });

  testWidgets('with no machine yet it shows above how to add one', (
    tester,
  ) async {
    await pumpApp(
      tester,
      FakeCore()..onMachines = () async => const MachineList([]),
    );
    expect(machineNamed('Pixel 9'), findsOneWidget);
    expect(find.text('Add your first machine'), findsOneWidget);
  });
}
