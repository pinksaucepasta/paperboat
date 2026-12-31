import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';
import 'package:paperboat/core/events.dart';
import 'package:paperboat/core/models.dart';
import 'package:paperboat/ui/terminal/terminal_settings_screen.dart';

import 'fake_core.dart';
import 'harness.dart';

/// Opens Settings, brings [label] onto the screen and returns once it can be tapped.
Future<void> openSettingsAt(WidgetTester tester, String label) async {
  await tester.tap(find.byTooltip('Account and settings'));
  await settle(tester);
  await tester.scrollUntilVisible(find.text(label), 200);
  await tester.ensureVisible(find.text(label));
  await settle(tester);
}

void main() {
  testWidgets(
    'Settings links the terminal settings, the text size among them',
    (tester) async {
      await pumpApp(tester, FakeCore());
      await openSettingsAt(tester, 'Terminal settings');
      expect(
        find.text('Text size, theme, bell, volume keys and extra keys'),
        findsOneWidget,
      );
      await tester.tap(find.text('Terminal settings'));
      await settle(tester);
      expect(find.byType(TerminalSettingsScreen), findsOneWidget);
      expect(find.text('Text size'), findsOneWidget);
    },
  );

  testWidgets('the error reports switch is on, saved and handed to the core', (
    tester,
  ) async {
    final core = FakeCore();
    final models = await pumpApp(tester, core);
    await openSettingsAt(tester, 'Send error reports');
    expect(models.settings.errorReports, isTrue);
    await tester.tap(find.text('Send error reports'));
    await settle(tester);
    expect(models.settings.errorReports, isFalse);
    expect(core.errorReports, isFalse);
    await tester.tap(find.text('Send error reports'));
    await settle(tester);
    expect(core.errorReports, isTrue);
  });

  // With a server of one's own the switch was greyed out and nothing was reported anywhere.
  testWidgets('with an own server the error reports switch works', (
    tester,
  ) async {
    const own =
        'Crash and error reports go to your server. They never hold your files or terminal text.';
    final core = FakeCore();
    final models = await pumpApp(tester, core);
    await openSettingsAt(tester, 'Send error reports');
    SwitchListTile row() => tester.widget(
      find.widgetWithText(SwitchListTile, 'Send error reports'),
    );
    expect(find.text(own), findsNothing);
    core.emit(const ReportsEvent(ReportsTo.server));
    await settle(tester);
    expect(find.text(own), findsOneWidget);
    expect(row().value, isTrue);
    await tester.tap(find.text('Send error reports'));
    await settle(tester);
    expect(row().value, isFalse);
    expect(core.errorReports, isFalse);
    expect(models.sendsReports, ReportsTo.nobody);
    // Another account of this phone is on a server of its own: the text says that nothing is sent.
    core.emit(const ReportsEvent(ReportsTo.nobody));
    await settle(tester);
    expect(
      find.textContaining('Nothing is sent from this account'),
      findsOneWidget,
    );
  });

  testWidgets(
    'received files go to Downloads/Paperboat until a folder is chosen',
    (tester) async {
      final core = FakeCore();
      await pumpApp(tester, core);
      await openSettingsAt(tester, 'Save received files to');
      expect(find.text('Downloads/Paperboat'), findsOneWidget);
      expect(find.text('Reset to Downloads/Paperboat'), findsNothing);

      await tester.tap(find.text('Save received files to'));
      await settle(tester);
      expect(core.calls, contains('files.chooseSaveFolder'));
      expect(find.text('Paperboat files'), findsOneWidget);

      await tester.ensureVisible(find.text('Reset to Downloads/Paperboat'));
      await tester.tap(find.text('Reset to Downloads/Paperboat'));
      await settle(tester);
      expect(core.calls, contains('files.resetSaveFolder'));
      expect(
        find.text('Downloads/Paperboat', skipOffstage: false),
        findsOneWidget,
      );
      expect(find.text('Reset to Downloads/Paperboat'), findsNothing);
    },
  );

  testWidgets('a folder chosen earlier is shown when Settings opens', (
    tester,
  ) async {
    await pumpApp(tester, FakeCore()..folder = 'Camera uploads');
    await openSettingsAt(tester, 'Save received files to');
    expect(find.text('Camera uploads'), findsOneWidget);
  });
}
