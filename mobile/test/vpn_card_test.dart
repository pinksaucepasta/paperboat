import 'package:flutter/rendering.dart';
import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:paperboat/core/events.dart';
import 'package:paperboat/core/models.dart';
import 'package:paperboat/ui/exit_node.dart';
import 'package:paperboat/ui/vpn_card.dart';

import 'fake_core.dart';
import 'harness.dart';
import 'screens_render_test.dart' show loadFonts;

final toggle = find.byKey(const ValueKey('vpn-card-toggle'));

const remembered = {'vpnExplained': 'yes'};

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
    expect(dotSaying('Off'), findsOneWidget);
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
    expect(tester.widget<Switch>(find.byType(Switch)).value, isTrue);
  });

  testWidgets('tapping while on turns it off', (tester) async {
    final core = FakeCore();
    await pumpApp(tester, core, stored: remembered);
    core.emit(const VpnEvent(VpnState(VpnPhase.on, address: '100.127.0.1')));
    await settle(tester);

    await tester.tap(toggle);
    await settle(tester);
    expect(core.calls, contains('vpn.stop'));
    expect(dotSaying('Off'), findsOneWidget);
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
    await pumpApp(tester, core, stored: remembered);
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

  testWidgets('the exit node cannot be chosen until the VPN is on', (
    tester,
  ) async {
    final handle = tester.ensureSemantics();
    final core = FakeCore();
    await pumpApp(tester, core);
    const exit = ExitNode(id: 'm1', alias: 'homelab', state: 'offline');
    const chooser = 'Use this phone’s own network';
    for (final phase in [VpnPhase.off, VpnPhase.starting, VpnPhase.stopping]) {
      core.emit(VpnEvent(VpnState(phase, exit: exit)));
      await settle(tester);
      expect(find.text('homelab'), findsOneWidget);
      expect(find.text(exitWord(exit)), findsNothing);
      expect(
        tester.getSemantics(find.text('Exit node')),
        isSemantics(
          hasEnabledState: true,
          isEnabled: false,
          hint: 'Unavailable until the VPN is on',
        ),
      );
      await tester.tap(find.byType(ExitNodeRow));
      await settle(tester);
      expect(find.text(chooser), findsNothing, reason: phase.name);
    }
    core.emit(const VpnEvent(VpnState(VpnPhase.on, exit: exit)));
    await settle(tester);
    await tester.tap(find.byType(ExitNodeRow));
    await settle(tester);
    expect(find.text(chooser), findsOneWidget);
    handle.dispose();
  });

  testWidgets('the card changes height with Android’s animations off', (
    tester,
  ) async {
    tester.platformDispatcher.accessibilityFeaturesTestValue =
        const FakeAccessibilityFeatures(disableAnimations: true);
    final core = FakeCore();
    await pumpApp(tester, core);
    for (final state in const [
      VpnState(VpnPhase.starting),
      VpnState(VpnPhase.error, message: 'The VPN stopped.'),
      VpnState.off,
    ]) {
      core.emit(VpnEvent(state));
      await settle(tester);
      expect(tester.takeException(), isNull, reason: state.phase.name);
    }
  });

  group('beside the exit node, in the app’s own fonts', () {
    setUpAll(loadFonts);

    testWidgets('two equal halves, nothing cut at 360 dp and font size 1.3', (
      tester,
    ) async {
      final core = FakeCore();
      await pumpApp(tester, core, textScale: 1.3);
      const offline = ExitNode(id: 'm1', alias: 'homelab', state: 'offline');
      for (final state in const [
        VpnState.off,
        VpnState(VpnPhase.starting),
        VpnState(VpnPhase.stopping),
        VpnState(VpnPhase.on),
        VpnState(
          VpnPhase.on,
          exit: ExitNode(id: 'm1', alias: 'homelab', state: 'active'),
        ),
        VpnState(VpnPhase.on, exit: offline),
        VpnState(VpnPhase.error, message: 'The VPN stopped.'),
      ]) {
        core.emit(VpnEvent(state));
        await settle(tester);
        final vpn = tester.getRect(toggle);
        final exit = tester.getRect(find.byType(ExitNodeRow));
        expect(exit.top, vpn.top, reason: state.phase.name);
        expect(exit.size, vpn.size, reason: state.phase.name);
        expect(exit.left, greaterThan(vpn.right));
        for (final line in tester.renderObjectList<RenderParagraph>(
          find.descendant(
            of: find.byType(VpnCard),
            matching: find.byType(RichText),
          ),
        )) {
          expect(
            line.didExceedMaxLines,
            isFalse,
            reason: '${state.phase.name}: ${line.text.toPlainText()}',
          );
        }
        if (state.exit == offline) {
          expect(find.text(exitWord(offline)), findsOneWidget);
        }
      }
    });
  });
}
