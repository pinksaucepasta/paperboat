import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:paperboat/core/events.dart';
import 'package:paperboat/core/models.dart';
import 'package:paperboat/theme/app_theme.dart';

import 'fake_core.dart';
import 'harness.dart';

/// The VPN is a card at the top of the home screen, so there is nothing to open.
Future<void> openVpn(WidgetTester tester) => settle(tester);

final toggle = find.byKey(const ValueKey('vpn-card-toggle'));

void main() {
  testWidgets('starts off', (tester) async {
    await pumpApp(tester, FakeCore());
    expect(dotSaying('Off'), findsOneWidget);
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
    expect(
      find.textContaining('Android allows one VPN at a time'),
      findsOneWidget,
    );
    expect(core.calls, isNot(contains('vpn.start')));

    await tester.tap(find.text('Turn on'));
    await settle(tester);
    expect(core.calls, contains('vpn.start'));
    expect(find.text('Turning on'), findsOneWidget);
    expect(find.text('Tap to cancel'), findsOneWidget);
    expect(models.settings.vpnExplained, isTrue);

    core.emit(const VpnEvent(VpnState(VpnPhase.on, address: '100.127.0.1')));
    await settle(tester);
    expect(dotSaying('On'), findsOneWidget);
    expect(find.text('100.127.0.1'), findsNothing);
  });

  // Android sends every app's lookups, Paperboat's included, to a Private DNS host: the app is slow or fails with the VPN
  // off too, so the notice is at the top of the app, not only on the VPN card.
  testWidgets('Private DNS set to a host is named at the top, VPN on or off', (
    tester,
  ) async {
    final core = FakeCore();
    await pumpApp(tester, core);
    final notice = find.textContaining(
      'Private DNS is set to dns.adguard-dns.com',
    );
    expect(notice, findsNothing);
    core.emit(
      const VpnEvent(VpnState(VpnPhase.off, privateDns: 'dns.adguard-dns.com')),
    );
    await settle(tester);
    expect(notice, findsOneWidget);
    expect(find.textContaining('Machine names won’t open'), findsOneWidget);
    // The same rounded warning card as the other notices, inset from the screen's edges, not a full-width block.
    final card = find.ancestor(of: notice, matching: find.byType(Card));
    expect(
      tester.widget<Card>(card).color,
      brandScheme(Brightness.light).tertiaryContainer,
    );
    expect(tester.getTopLeft(card).dx, greaterThan(0));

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
    expect(notice, findsOneWidget);

    await tester.tap(find.text('Open network settings'));
    await settle(tester);
    expect(core.calls, contains('settings.open network'));

    core.emit(const VpnEvent(VpnState(VpnPhase.on, address: '100.127.0.1')));
    await settle(tester);
    expect(find.textContaining('Private DNS is set to'), findsNothing);
  });

  testWidgets('a domain this phone does not take from the server is named', (
    tester,
  ) async {
    final core = FakeCore();
    final onMachines = core.onMachines;
    core.onMachines = () async => MachineList(
      (await onMachines()).machines,
      refusedDomain: 'boats.example.net',
    );
    await pumpApp(tester, core);
    expect(
      find.text('Names under boats.example.net don’t open on this phone'),
      findsOneWidget,
    );
    expect(find.textContaining('The server’s admin can use'), findsOneWidget);
  });

  testWidgets('tapping while on turns it off', (tester) async {
    final core = FakeCore();
    await pumpApp(tester, core, stored: const {'vpnExplained': 'yes'});
    await openVpn(tester);
    core.emit(const VpnEvent(VpnState(VpnPhase.on, address: '100.127.0.1')));
    await settle(tester);

    await tester.tap(toggle);
    await settle(tester);
    expect(core.calls, contains('vpn.stop'));
    expect(dotSaying('Off'), findsOneWidget);
  });

  testWidgets('a tap while starting cancels the start', (tester) async {
    final core = FakeCore();
    await pumpApp(tester, core, stored: const {'vpnExplained': 'yes'});
    await openVpn(tester);
    await tester.tap(toggle);
    await settle(tester);
    expect(find.text('Turning on'), findsOneWidget);

    await tester.tap(toggle);
    await settle(tester);
    expect(core.calls, contains('vpn.stop'));
    expect(dotSaying('Off'), findsOneWidget);
  });

  testWidgets('a refused permission explains and offers Try again', (
    tester,
  ) async {
    final core = FakeCore()
      ..onVpnStart = () async => throw failure(
        'vpn_denied',
        'Android did not allow the VPN. Turn it on again and tap OK.',
      );
    await pumpApp(tester, core, stored: const {'vpnExplained': 'yes'});
    await openVpn(tester);
    await tester.tap(toggle);
    await settle(tester);
    expect(find.text('VPN permission needed'), findsOneWidget);
    expect(
      find.text('Android did not allow the VPN. Turn it on again and tap OK.'),
      findsOneWidget,
    );
    expect(dotSaying('Off'), findsOneWidget);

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
}
