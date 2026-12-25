import 'package:flutter/widgets.dart';
import 'package:flutter_test/flutter_test.dart';

import 'fake_core.dart';
import 'harness.dart';
import 'settings_test.dart' show reveal;

Future<void> openBrowserHttps(WidgetTester tester) async {
  await tester.tap(find.byTooltip('Account and settings'));
  await settle(tester);
  await reveal(tester, find.text('Browser HTTPS'));
  await tester.tap(find.text('Browser HTTPS'));
  await settle(tester);
}

void main() {
  testWidgets('Settings says whether the certificate is installed', (
    tester,
  ) async {
    await pumpApp(tester, FakeCore());
    await tester.tap(find.byTooltip('Account and settings'));
    await settle(tester);
    await reveal(tester, find.text('Browser HTTPS'));
    expect(find.text('Browser HTTPS'), findsOneWidget);
    expect(find.text('Certificate not installed'), findsOneWidget);
  });

  testWidgets('an installed certificate shows as installed', (tester) async {
    await pumpApp(tester, FakeCore()..caInstalled = true);
    await tester.tap(find.byTooltip('Account and settings'));
    await settle(tester);
    await reveal(tester, find.text('Browser HTTPS'));
    expect(dotSaying('Certificate installed'), findsOneWidget);
    expect(find.text('Certificate installed'), findsNothing);
  });

  testWidgets('when Android cannot tell, Settings says to set it up', (
    tester,
  ) async {
    await pumpApp(tester, FakeCore()..caInstalled = null);
    await tester.tap(find.byTooltip('Account and settings'));
    await settle(tester);
    await reveal(tester, find.text('Browser HTTPS'));
    expect(find.text('Set up so Chrome trusts machine names'), findsOneWidget);
  });

  testWidgets('the steps start with the status, then save, open, install', (
    tester,
  ) async {
    final core = FakeCore();
    await pumpApp(tester, core);
    await openBrowserHttps(tester);
    expect(find.text('Certificate not installed'), findsOneWidget);
    expect(
      find.text('Machine names open over http until you install it.'),
      findsOneWidget,
    );
    expect(find.text('Save the certificate'), findsOneWidget);

    await tester.tap(find.text('Save certificate'));
    await settle(tester);
    expect(core.calls, contains('ca.save'));
    expect(
      find.text('Saved in your Downloads folder as Paperboat-local-CA.crt.'),
      findsOneWidget,
    );
    expect(find.text('Save again'), findsOneWidget);

    // Leaving the steps and coming back still says where the file is.
    await tester.pageBack();
    await settle(tester);
    await tester.tap(find.text('Browser HTTPS'));
    await settle(tester);
    expect(
      find.text('Saved in your Downloads folder as Paperboat-local-CA.crt.'),
      findsOneWidget,
    );
    expect(find.text('Save again'), findsOneWidget);

    await tester.ensureVisible(find.text('Open settings'));
    await tester.pump();
    await tester.tap(find.text('Open settings'));
    await settle(tester);
    expect(core.calls, contains('settings.openSecurity'));
    expect(find.textContaining('choose CA certificate'), findsOneWidget);
    expect(
      find.textContaining(
        'Not “VPN & app user certificate” and not “Wi-Fi certificate”',
      ),
      findsOneWidget,
    );
    expect(find.textContaining('More security settings'), findsOneWidget);
    expect(find.textContaining('Install a certificate'), findsWidgets);
    await tester.scrollUntilVisible(
      find.text('Tap Install anyway and pick the file'),
      200,
    );
    expect(
      find.textContaining('uses it only for your machines’ names'),
      findsOneWidget,
    );

    await tester.scrollUntilVisible(find.text('AB:CD:EF'), 200);
    expect(find.text('AB:CD:EF'), findsOneWidget);
    await tester.scrollUntilVisible(find.text('Good to know'), 200);
    await tester.ensureVisible(find.text('Good to know'));
    await tester.tap(find.text('Good to know'));
    await settle(tester);
    expect(
      find.textContaining('Chrome trusts the certificate'),
      findsOneWidget,
    );
  });

  testWidgets('coming back from Android settings shows it installed', (
    tester,
  ) async {
    final core = FakeCore();
    await pumpApp(tester, core);
    await openBrowserHttps(tester);
    expect(find.text('Certificate not installed'), findsOneWidget);

    core.caInstalled = true;
    // Away and back, in the order the framework allows.
    tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.inactive);
    tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.resumed);
    await settle(tester);
    expect(find.text('Certificate installed'), findsOneWidget);
    expect(
      find.text('Machine names open over https in Chrome.'),
      findsOneWidget,
    );
  });
}
