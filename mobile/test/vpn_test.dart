import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:paperboat/core/events.dart';
import 'package:paperboat/core/models.dart';

import 'fake_core.dart';
import 'harness.dart';

Future<void> openVpn(WidgetTester tester) async {
  await tester.tap(
    find.descendant(of: find.byType(NavigationBar), matching: find.text('VPN')),
  );
  await settle(tester);
}

final toggle = find.byKey(const ValueKey('vpn-toggle'));

void main() {
  testWidgets('starts off, with what it does and the one-VPN note', (
    tester,
  ) async {
    await pumpApp(tester, FakeCore());
    await openVpn(tester);
    expect(find.text('Off'), findsOneWidget);
    expect(
      find.text(
        'The VPN lets this device reach your machines by name and address.',
      ),
      findsOneWidget,
    );
    await tester.scrollUntilVisible(find.text('Set up browser HTTPS'), 200);
    expect(find.text('Set up browser HTTPS'), findsOneWidget);
    await tester.scrollUntilVisible(
      find.textContaining('Android allows one VPN at a time'),
      200,
    );
    expect(
      find.textContaining('Android allows one VPN at a time'),
      findsOneWidget,
    );
    expect(
      find.text('If Chrome asks “Connect to nearby devices?”'),
      findsOneWidget,
    );
    expect(find.textContaining('Nearby devices > Allow'), findsOneWidget);
  });

  testWidgets('browser HTTPS is a step until the certificate is installed', (
    tester,
  ) async {
    final core = FakeCore()..caInstalled = true;
    await pumpApp(tester, core);
    await openVpn(tester);
    expect(find.text('Browser HTTPS is set up'), findsOneWidget);
    expect(find.text('Set up browser HTTPS'), findsNothing);
  });

  testWidgets('the first start explains the permission, then goes on', (
    tester,
  ) async {
    final core = FakeCore();
    final models = await pumpApp(tester, core);
    await openVpn(tester);

    await tester.tap(toggle);
    await settle(tester);
    expect(find.text('Turn on the VPN'), findsOneWidget);
    expect(core.calls, isNot(contains('vpn.start')));

    await tester.tap(find.text('Connect'));
    await settle(tester);
    expect(core.calls, contains('vpn.start'));
    expect(find.text('Turning on'), findsOneWidget);
    expect(find.text('Tap to cancel'), findsOneWidget);
    expect(models.settings.vpnExplained, isTrue);

    core.emit(const VpnEvent(VpnState(VpnPhase.on, address: '100.127.0.1')));
    await settle(tester);
    expect(find.text('On'), findsOneWidget);
    expect(find.text('100.127.0.1'), findsOneWidget);
    expect(find.text('nas.example.test'), findsOneWidget);
  });

  testWidgets('Private DNS set to a host is named while the VPN is on', (
    tester,
  ) async {
    final core = FakeCore();
    await pumpApp(tester, core);
    await openVpn(tester);
    core.emit(
      const VpnEvent(
        VpnState(
          VpnPhase.on,
          address: '100.127.0.1',
          privateDns: 'dns.adguard-dns.com',
        ),
      ),
    );
    await settle(tester);
    expect(
      find.textContaining('Private DNS is set to dns.adguard-dns.com'),
      findsOneWidget,
    );
    core.emit(const VpnEvent(VpnState(VpnPhase.on, address: '100.127.0.1')));
    await settle(tester);
    expect(find.textContaining('Private DNS is set to'), findsNothing);
  });

  testWidgets('tapping while on turns it off', (tester) async {
    final core = FakeCore();
    await pumpApp(
      tester,
      core,
      stored: const {'onboarded': 'yes', 'vpnExplained': 'yes'},
    );
    await openVpn(tester);
    core.emit(const VpnEvent(VpnState(VpnPhase.on, address: '100.127.0.1')));
    await settle(tester);

    await tester.tap(toggle);
    await settle(tester);
    expect(core.calls, contains('vpn.stop'));
    expect(find.text('Off'), findsOneWidget);
  });

  testWidgets('a tap while starting cancels the start', (tester) async {
    final core = FakeCore();
    await pumpApp(
      tester,
      core,
      stored: const {'onboarded': 'yes', 'vpnExplained': 'yes'},
    );
    await openVpn(tester);
    await tester.tap(toggle);
    await settle(tester);
    expect(find.text('Turning on'), findsOneWidget);

    await tester.tap(toggle);
    await settle(tester);
    expect(core.calls, contains('vpn.stop'));
    expect(find.text('Off'), findsOneWidget);
  });

  testWidgets('a refused permission explains and offers Try again', (
    tester,
  ) async {
    final core = FakeCore()
      ..onVpnStart = () async => throw failure(
        'vpn_denied',
        'Android did not allow the VPN. Turn it on again and tap OK.',
      );
    await pumpApp(
      tester,
      core,
      stored: const {'onboarded': 'yes', 'vpnExplained': 'yes'},
    );
    await openVpn(tester);
    await tester.tap(toggle);
    await settle(tester);
    expect(find.text('VPN permission needed'), findsOneWidget);
    expect(
      find.text('Android did not allow the VPN. Turn it on again and tap OK.'),
      findsOneWidget,
    );
    expect(find.text('Off'), findsOneWidget);

    await tester.tap(find.text('Try again'));
    await settle(tester);
    expect(core.calls.where((c) => c == 'vpn.start').length, 2);
  });

  testWidgets('a VPN error shows its message', (tester) async {
    final core = FakeCore();
    await pumpApp(tester, core);
    await openVpn(tester);
    core.emit(
      const VpnEvent(
        VpnState(VpnPhase.error, message: 'The VPN stopped. Turn it on again.'),
      ),
    );
    await settle(tester);
    expect(find.text('Couldn’t turn on'), findsOneWidget);
    expect(find.text('The VPN stopped. Turn it on again.'), findsOneWidget);
  });

  testWidgets('the certificate tutorial walks through the steps', (
    tester,
  ) async {
    final core = FakeCore();
    await pumpApp(tester, core);
    await openVpn(tester);
    await tester.tap(find.text('Set up'));
    await settle(tester);
    expect(find.text('Save the certificate'), findsOneWidget);

    await tester.tap(find.text('Save certificate'));
    await settle(tester);
    expect(core.calls, contains('ca.save'));
    expect(
      find.text('Saved as Paperboat-local-CA.crt in Downloads.'),
      findsOneWidget,
    );

    await tester.ensureVisible(find.text('Open settings'));
    await tester.pump();
    await tester.tap(find.text('Open settings'));
    await settle(tester);
    expect(core.calls, contains('settings.openSecurity'));

    await tester.scrollUntilVisible(find.text('AB:CD:EF'), 200);
    expect(find.text('AB:CD:EF'), findsOneWidget);
    await tester.scrollUntilVisible(find.textContaining('Private DNS'), 300);
    expect(
      find.textContaining('Chrome trusts the certificate'),
      findsOneWidget,
    );
  });

  testWidgets('the VPN screen meets the tap target guideline', (tester) async {
    final handle = tester.ensureSemantics();
    await pumpApp(tester, FakeCore());
    await openVpn(tester);
    await expectLater(tester, meetsGuideline(androidTapTargetGuideline));
    handle.dispose();
  });
}
