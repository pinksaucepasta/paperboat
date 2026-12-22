import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';
import 'package:paperboat/core/models.dart';

import 'fake_core.dart';
import 'harness.dart';

void main() {
  Future<void> openRename(WidgetTester tester, String alias) async {
    await tester.tap(find.byTooltip('Actions for $alias'));
    await settle(tester);
    await tester.tap(find.text('Rename'));
    await settle(tester);
  }

  FakeCore named(String Function() alias) => FakeCore()
    ..onMachines = () async => MachineList([
      Machine(id: 'm1', alias: alias(), online: true, canManage: true),
    ], localDomain: 'example.test');

  testWidgets('a machine is renamed with the name made valid as it is typed', (
    tester,
  ) async {
    var alias = 'nas';
    final core = named(() => alias);
    await pumpApp(tester, core);
    await openRename(tester, 'nas');
    expect(find.text('Reachable as nas.example.test'), findsOneWidget);
    await tester.enterText(find.byType(TextField).last, " Ada's  Big_NAS ");
    await tester.pump();
    expect(find.text('Reachable as adas-big-nas.example.test'), findsOneWidget);
    alias = 'adas-big-nas'; // what the server answers once it has saved
    await tester.tap(find.widgetWithText(TextButton, 'Save'));
    await settle(tester);
    expect(core.calls, contains('machine.rename m1 adas-big-nas-'));
    expect(find.byType(AlertDialog), findsNothing);
    expect(machineNamed('adas-big-nas'), findsOneWidget);
  });

  testWidgets('a refusal stays in the dialog, and a blank name is not sent', (
    tester,
  ) async {
    const taken = 'A machine named pi already exists. Choose another name.';
    final core = named(() => 'nas')..renameError = failure('refused', taken);
    await pumpApp(tester, core);
    await openRename(tester, 'nas');
    final field = find.byType(TextField).last;
    await tester.enterText(field, 'pi');
    await tester.tap(find.widgetWithText(TextButton, 'Save'));
    await settle(tester);
    expect(find.text(taken), findsOneWidget);
    core.calls.clear();
    await tester.enterText(field, '');
    await tester.pump();
    expect(find.text(taken), findsNothing);
    expect(find.text('Enter a name'), findsOneWidget);
    await tester.tap(find.widgetWithText(TextButton, 'Save'));
    await settle(tester);
    expect(core.calls.where((c) => c.startsWith('machine.rename')), isEmpty);
  });

  testWidgets('Details renames too, and shows the new name', (tester) async {
    var alias = 'nas';
    await pumpApp(tester, named(() => alias));
    await tester.tap(find.byTooltip('Actions for nas'));
    await settle(tester);
    await tester.tap(find.text('Details'));
    await settle(tester);
    await reach(tester, find.text('Rename'));
    await tester.tap(find.text('Rename'));
    await settle(tester);
    alias = 'attic';
    await tester.enterText(find.byType(TextField).last, 'attic');
    await tester.tap(find.widgetWithText(TextButton, 'Save'));
    await settle(tester);
    expect(
      find.descendant(
        of: find.byType(BottomSheet),
        matching: find.text('attic'),
      ),
      findsOneWidget,
    );
  });
}
