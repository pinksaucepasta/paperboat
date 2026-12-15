import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:paperboat/core/events.dart';
import 'package:paperboat/core/models.dart';
import 'package:paperboat/ui/vpn_card.dart';

import 'fake_core.dart';
import 'harness.dart';

final toggle = find.byKey(const ValueKey('vpn-card-toggle'));

const remembered = {'onboarded': 'yes', 'vpnExplained': 'yes'};

void main() {
  testWidgets('the VPN is a switch on the home screen, off at first', (
    tester,
  ) async {
    await pumpApp(tester, FakeCore());
    final title = find.descendant(
      of: find.byType(VpnCard),
      matching: find.text('VPN'),
    );
    expect(title, findsOneWidget);
    expect(find.text('Off'), findsOneWidget);
    expect(find.byType(Switch), findsOneWidget);
    expect(tester.widget<Switch>(find.byType(Switch)).value, isFalse);
    // Home is the machine list: the switch sits above it.
    expect(
      tester.getTopLeft(title).dy,
      lessThan(tester.getTopLeft(find.text('nas')).dy),
    );
  });

  testWidgets('the first start explains the permission, then goes on', (
    tester,
  ) async {
    final core = FakeCore();
    final models = await pumpApp(tester, core);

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
    expect(tester.widget<Switch>(find.byType(Switch)).value, isTrue);
  });

  testWidgets('the VPN address can be copied while it is on', (tester) async {
    final core = FakeCore();
    await pumpApp(tester, core);
    core.emit(const VpnEvent(VpnState(VpnPhase.on, address: '100.127.0.1')));
    await settle(tester);
    await tester.tap(find.byTooltip('Copy VPN address'));
    await settle(tester);
    expect(find.text('Copied VPN address'), findsOneWidget);
  });

  testWidgets('tapping while on turns it off', (tester) async {
    final core = FakeCore();
    await pumpApp(tester, core, stored: remembered);
    core.emit(const VpnEvent(VpnState(VpnPhase.on, address: '100.127.0.1')));
    await settle(tester);

    await tester.tap(toggle);
    await settle(tester);
    expect(core.calls, contains('vpn.stop'));
    expect(find.text('Off'), findsOneWidget);
  });

  testWidgets('a tap while starting cancels the start', (tester) async {
    final core = FakeCore();
    await pumpApp(tester, core, stored: remembered);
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
    await pumpApp(tester, core, stored: remembered);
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

  testWidgets('a VPN error shows its message on the card', (tester) async {
    final core = FakeCore();
    await pumpApp(tester, core);
    core.emit(
      const VpnEvent(
        VpnState(VpnPhase.error, message: 'The VPN stopped. Turn it on again.'),
      ),
    );
    await settle(tester);
    expect(find.text('Couldn’t turn on'), findsOneWidget);
    expect(find.text('The VPN stopped. Turn it on again.'), findsOneWidget);
  });

  testWidgets('the VPN card says its state to a screen reader', (tester) async {
    final handle = tester.ensureSemantics();
    final core = FakeCore();
    await pumpApp(tester, core);
    expect(find.bySemanticsLabel('VPN, Off'), findsOneWidget);
    core.emit(const VpnEvent(VpnState(VpnPhase.on, address: '100.127.0.1')));
    await settle(tester);
    expect(find.bySemanticsLabel('VPN, On'), findsOneWidget);
    handle.dispose();
  });

  testWidgets(
    'the home screen meets the tap target guideline with the VPN on',
    (tester) async {
      final handle = tester.ensureSemantics();
      final core = FakeCore();
      await pumpApp(tester, core);
      core.emit(const VpnEvent(VpnState(VpnPhase.on, address: '100.127.0.1')));
      await settle(tester);
      await expectLater(tester, meetsGuideline(androidTapTargetGuideline));
      handle.dispose();
    },
  );
}
