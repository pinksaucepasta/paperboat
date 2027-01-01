import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';
import 'package:paperboat/core/models.dart';

import 'fake_core.dart';
import 'harness.dart';

Future<void> openSettings(WidgetTester tester) async {
  await tester.tap(find.byTooltip('Account and settings'));
  await settle(tester);
}

/// Opens Settings and then the row named [row], scrolling to it as a person would.
Future<void> openRow(WidgetTester tester, String row) async {
  await openSettings(tester);
  await tester.scrollUntilVisible(find.text(row), 200);
  await tester.ensureVisible(find.text(row));
  await settle(tester);
  await tester.tap(find.text(row));
  await settle(tester);
}

void main() {
  testWidgets('Settings has Help rows for permissions, reports and About', (
    tester,
  ) async {
    await pumpApp(tester, FakeCore());
    await openSettings(tester);
    await tester.scrollUntilVisible(find.text('About Paperboat'), 200);
    expect(find.text('Help and privacy'), findsOneWidget);
    expect(find.text('Permissions'), findsOneWidget);
    expect(find.text('Report a problem'), findsOneWidget);
    expect(find.text('Version 0.1.0'), findsOneWidget);
  });

  group('About', () {
    testWidgets('shows version, revision and server, and copies them', (
      tester,
    ) async {
      await pumpApp(tester, FakeCore());
      await openRow(tester, 'About Paperboat');
      expect(find.text('0.1.0 (1)'), findsOneWidget);
      expect(find.text('4f9c2a1b7d'), findsOneWidget);
      expect(copyRow('https://server.example.test'), findsOneWidget);
      await tester.tap(find.byTooltip('Copy version'));
      await settle(tester);
      expect(find.text('Version copied'), findsOneWidget);
      await tester.tap(find.text('Copy app details'));
      await settle(tester);
      expect(find.text('App details copied'), findsOneWidget);
    });

    testWidgets('the privacy policy opens the address the server gave', (
      tester,
    ) async {
      final core = FakeCore();
      await pumpApp(tester, core);
      await openRow(tester, 'About Paperboat');
      expect(find.text('site.example.test'), findsOneWidget);
      await tester.tap(find.text('Privacy policy'));
      await settle(tester);
      expect(
        core.calls,
        contains('browser.open https://site.example.test/legal/privacy/'),
      );
    });

    testWidgets('a server without a policy address hides the row', (
      tester,
    ) async {
      final core = FakeCore()..onAboutInfo = () async => const AboutInfo();
      await pumpApp(tester, core);
      await openRow(tester, 'About Paperboat');
      expect(find.text('Privacy policy'), findsNothing);
      expect(find.text('Open-source licenses'), findsOneWidget);
    });

    testWidgets('an address that could not be loaded is asked for again', (
      tester,
    ) async {
      var answers = 0;
      final core = FakeCore()
        ..onAboutInfo = () async => answers++ == 0
            ? const AboutInfo(
                privacyError: 'Paperboat could not load the privacy policy address. Check the connection and try again.',
              )
            : const AboutInfo(
                privacyUrl: 'https://site.example.test/legal/privacy/',
              );
      await pumpApp(tester, core);
      await openRow(tester, 'About Paperboat');
      expect(find.textContaining('Check the connection'), findsOneWidget);
      await tester.tap(find.text('Privacy policy'));
      await settle(tester);
      expect(core.calls.where((c) => c == 'about.info').length, 2);
      expect(find.text('site.example.test'), findsOneWidget);
    });

    testWidgets('the open-source licences open', (tester) async {
      await pumpApp(tester, FakeCore());
      await openRow(tester, 'About Paperboat');
      await tester.tap(find.text('Open-source licenses'));
      await settle(tester);
      expect(find.byType(LicensePage), findsOneWidget);
    });
  });

  group('Permissions', () {
    testWidgets('each row says where it stands and opens Android', (
      tester,
    ) async {
      final core = FakeCore()
        ..systemPermissions = const SystemPermissions(
          notifications: false,
          batteryUnrestricted: true,
        );
      await pumpApp(tester, core);
      await openRow(tester, 'Permissions');
      expect(find.textContaining('Blocked.'), findsOneWidget);
      expect(find.text('Unrestricted'), findsOneWidget);

      await tester.tap(find.text('Notifications'));
      await tester.tap(find.text('Battery'));
      await tester.tap(find.text('Always-on VPN'));
      await tester.tap(find.text('All Paperboat permissions'));
      await settle(tester);
      expect(
        core.calls.where((c) => c.startsWith('settings.open ')),
        [
          'notifications',
          'battery',
          'vpn',
          'app',
        ].map((p) => 'settings.open $p').toList(),
      );
    });

    testWidgets('an unreadable state still lets the person open Android', (
      tester,
    ) async {
      final core = FakeCore()
        ..permissionsError = failure('internal', 'Android did not answer.');
      await pumpApp(tester, core);
      await openRow(tester, 'Permissions');
      expect(
        find.text('Paperboat could not read these settings'),
        findsOneWidget,
      );
      expect(find.text('Android did not answer.'), findsOneWidget);
      await tester.tap(find.text('Notifications'));
      await settle(tester);
      expect(core.calls, contains('settings.open notifications'));

      core.permissionsError = null;
      await tester.tap(find.text('Try again'));
      await settle(tester);
      expect(find.text('Allowed'), findsOneWidget);
    });
  });

  group('Report a problem', () {
    testWidgets('sends the report and shows the reference to copy', (
      tester,
    ) async {
      final core = FakeCore();
      await pumpApp(tester, core);
      await openRow(tester, 'Report a problem');
      await tester.tap(find.text('Send report'));
      await settle(tester);
      expect(core.calls, contains('report.send'));
      expect(find.text('Report sent'), findsOneWidget);
      expect(
        find.text('Tell the admin of boat.example.test what went wrong.'),
        findsOneWidget,
      );
      expect(
        copyRow('support_01234567-89ab-4def-8123-456789abcdef'),
        findsOneWidget,
      );
      await tester.tap(find.byTooltip('Copy support reference'));
      await settle(tester);
      expect(find.text('Support reference copied'), findsOneWidget);
    });

    testWidgets('a failed send says why and can be tried again', (
      tester,
    ) async {
      const message =
          'Paperboat could not send the report. Check the connection and try again.';
      final core = FakeCore()
        ..onSendReport = () async => throw failure('network', message);
      await pumpApp(tester, core);
      await openRow(tester, 'Report a problem');
      await tester.tap(find.text('Send report'));
      await settle(tester);
      expect(find.text('The report was not sent'), findsOneWidget);
      expect(find.text(message), findsOneWidget);

      core.onSendReport = () async => (reference: 'support_retry', next: '');
      await tester.tap(find.text('Try again'));
      await settle(tester);
      expect(find.text('Report sent'), findsOneWidget);
      expect(find.text('support_retry'), findsOneWidget);
    });
  });
}
