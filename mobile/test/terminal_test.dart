import 'dart:async';

import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:paperboat/core/events.dart';
import 'package:paperboat/core/models.dart';
import 'package:paperboat/state/app_models.dart';
import 'package:paperboat/ui/terminal/extra_keys.dart';
import 'package:paperboat/ui/terminal/terminal_overlay.dart';
import 'package:paperboat/widgets/status_dot.dart';

import 'fake_core.dart';
import 'harness.dart';

const wide = Size(1400, 800);

/// Opens `nas`'s page, then New terminal, and returns the app's models.
Future<AppModels> openTerminal(WidgetTester tester, {Size size = phone}) async {
  final models = await pumpApp(tester, FakeCore(), size: size);
  await tester.tap(find.text('nas'));
  await settle(tester);
  await tester.tap(find.text('New terminal'));
  await settle(tester);
  return models;
}

FakeCore coreOf(AppModels models) => models.core as FakeCore;

void main() {
  testWidgets('a new terminal opens on the machine and says Connecting', (
    tester,
  ) async {
    final core = coreOf(await openTerminal(tester));
    expect(core.calls, contains('terminal.open new'));
    expect(find.text('terminal h1'), findsOneWidget);
    expect(find.text('Connecting'), findsOneWidget);
  });

  testWidgets('the keyboard moves the keys row, never the terminal\'s size', (
    tester,
  ) async {
    await openTerminal(tester);
    final view = terminalControllers['h1']!;
    final surface = find
        .ancestor(
          of: find.text('terminal h1'),
          matching: find.byType(RepaintBoundary),
        )
        .first;
    final size = tester.getSize(surface);
    final keys = tester.getBottomLeft(find.byType(ExtraKeys)).dy;
    addTearDown(tester.view.resetViewInsets);
    for (final keyboard in [40.0, 180.0, 300.0]) {
      tester.view.viewInsets = FakeViewPadding(bottom: keyboard * 3);
      await tester.pump();
      expect(tester.getSize(surface), size);
      expect(tester.getBottomLeft(find.byType(ExtraKeys)).dy, keys - keyboard);
      expect(view.request.covered, keyboard);
    }
    // The raised row still takes the taps.
    expect(find.byType(ExtraKeys).hitTestable(), findsOneWidget);
    tester.view.viewInsets = FakeViewPadding.zero;
    await tester.pump();
    expect(tester.getBottomLeft(find.byType(ExtraKeys)).dy, keys);
    expect(view.request.covered, 0);
  });

  testWidgets('attached removes the overlay', (tester) async {
    final core = coreOf(await openTerminal(tester));
    core.emit(const TerminalEvent(handle: 'h1', phase: TerminalPhase.attached));
    await settle(tester);
    expect(find.text('Connecting'), findsNothing);
    expect(find.byType(TerminalOverlay), findsOneWidget);
    expect(find.text('terminal h1'), findsOneWidget);
  });

  testWidgets('the connection path shows under the name, only when said', (
    tester,
  ) async {
    final core = coreOf(await openTerminal(tester));
    core.emit(const TerminalEvent(handle: 'h1', phase: TerminalPhase.attached));
    await settle(tester);
    expect(find.textContaining('end-to-end encrypted'), findsNothing);

    for (final (path, word) in [
      (ConnectionPath.direct, 'Direct'),
      (ConnectionPath.relay, 'Via relay'),
      (ConnectionPath.wss, 'Via relay (HTTPS)'),
    ]) {
      core.emit(
        TerminalEvent(handle: 'h1', phase: TerminalPhase.attached, path: path),
      );
      await settle(tester);
      expect(find.text('$word · end-to-end encrypted'), findsOneWidget);
    }

    core.emit(
      const TerminalEvent(handle: 'h1', phase: TerminalPhase.reconnecting),
    );
    await settle(tester);
    expect(find.textContaining('end-to-end encrypted'), findsNothing);
  });

  testWidgets('the tab is called by what the terminal shows, at one width', (
    tester,
  ) async {
    final core = coreOf(await openTerminal(tester));
    double width(String label) => tester
        .getSize(
          find.ancestor(of: find.text(label), matching: find.byType(DotName)),
        )
        .width;
    expect(width('shell 1'), 180);
    void shows(String title) => core.emit(
      TerminalDetailsEvent(
        'h1',
        TerminalDetails(title: title, folder: '/home/a/api', running: 'vim'),
      ),
    );
    for (final (title, label) in [
      ('A long title that a program chose to set', null),
      ('', 'vim · api'),
    ]) {
      shows(title);
      await settle(tester);
      expect(width(label ?? title), 180);
    }
  });

  test('a name a person chose wins over what the terminal shows', () {
    const shows = TerminalDetails(
      title: 'Claude Code',
      folder: 'C:\\work\\api\\',
      running: 'claude',
    );
    expect(terminalLabel('deploy', named: true, shows: shows), 'deploy');
    expect(terminalLabel('calm', named: false, shows: shows), 'Claude Code');
    expect(
      terminalLabel(
        'calm',
        named: false,
        shows: TerminalDetails(folder: shows.folder, running: 'pwsh'),
      ),
      'pwsh · api',
    );
    expect(terminalLabel('calm', named: false), 'calm');
  });

  test('a row says what is running once', () {
    TerminalRow row({required bool named, String? title}) => TerminalRow(
      id: 't',
      name: 'deploy',
      machineId: 'm1',
      state: 'running',
      named: named,
      title: title,
      folder: '/srv/api',
      running: 'vim',
    );
    expect(row(named: true).activity, 'vim');
    expect(row(named: false).activity, null); // vim · api
    expect(row(named: false, title: 'main.go').activity, 'vim');
    expect(row(named: true, title: 'main.go').activity, 'main.go');
  });

  test('a path the app does not know is not shown', () {
    final event = CoreEvent.parse({
      'type': 'terminal',
      'handle': 'h1',
      'state': 'attached',
      'path': 'carrier-pigeon',
    });
    expect((event as TerminalEvent).path, isNull);
    expect(ConnectionPath.parse('wss'), ConnectionPath.wss);
  });

  testWidgets('reconnecting shows the reason and Reconnect now works', (
    tester,
  ) async {
    final core = coreOf(await openTerminal(tester));
    core.emit(
      const TerminalEvent(
        handle: 'h1',
        phase: TerminalPhase.reconnecting,
        message: 'timeout',
      ),
    );
    await settle(tester);
    expect(find.text('Reconnecting: timeout'), findsOneWidget);

    await tester.tap(find.text('Reconnect now'));
    await settle(tester);
    expect(core.calls, contains('terminal.reconnect h1'));
  });

  testWidgets('keys that were not sent are said over an attached terminal', (
    tester,
  ) async {
    final core = coreOf(await openTerminal(tester));
    core.emit(
      const TerminalEvent(
        handle: 'h1',
        phase: TerminalPhase.attached,
        message: 'Not sent.',
      ),
    );
    await settle(tester);
    expect(find.text('Not sent.'), findsOneWidget);
    core.emit(const TerminalEvent(handle: 'h1', phase: TerminalPhase.attached));
    await settle(tester);
    expect(find.text('Not sent.'), findsNothing);
  });

  testWidgets('a silent link counts up from the last contact', (tester) async {
    final core = coreOf(await openTerminal(tester));
    final heard = DateTime.now().subtract(const Duration(seconds: 12));
    final event = CoreEvent.parse({
      'type': 'terminal',
      'handle': 'h1',
      'state': 'reconnecting',
      'message': 'No reply from nas.',
      'lastContact': heard.millisecondsSinceEpoch,
    });
    core.emit(event!);
    await settle(tester);
    // A slow runner may cross a second boundary between the event and the check.
    expect(
      find.textContaining(RegExp(r'nas\. Last contact 1[23] s ago\.$')),
      findsOneWidget,
    );

    await tester.runAsync(
      () => Future<void>.delayed(const Duration(milliseconds: 1100)),
    );
    await tester.pump(const Duration(seconds: 1));
    expect(
      find.textContaining(RegExp(r'nas\. Last contact 1[345] s ago\.$')),
      findsOneWidget,
    );

    core.emit(const TerminalEvent(handle: 'h1', phase: TerminalPhase.attached));
    await settle(tester); // the overlay fades out
    expect(find.textContaining('Last contact'), findsNothing);
    await tester.pump(const Duration(seconds: 1)); // the count stops with it
  });

  testWidgets('a Reconnect the core cannot try keeps the count going', (
    tester,
  ) async {
    final models = await openTerminal(tester);
    final core = coreOf(models);
    final heard = DateTime.now().subtract(const Duration(seconds: 12));
    core.emit(
      TerminalEvent(
        handle: 'h1',
        phase: TerminalPhase.reconnecting,
        message: 'No reply from nas.',
        lastContact: heard,
      ),
    );
    await settle(tester);
    core
      ..reconnectError = StateError('gone')
      ..reconnectGate = Completer<void>();
    final tried = models.terminals.reconnect('h1');
    // A tick while the core is asked finds no count and stops the ticker.
    await tester.pump(const Duration(seconds: 1));
    core.reconnectGate!.complete();
    await expectLater(tried, throwsStateError);
    await tester.runAsync(
      () => Future<void>.delayed(const Duration(milliseconds: 1100)),
    );
    await tester.pump(const Duration(seconds: 1));
    expect(
      find.textContaining(RegExp(r'nas\. Last contact 1[345] s ago\.$')),
      findsOneWidget,
    );

    core.emit(const TerminalEvent(handle: 'h1', phase: TerminalPhase.attached));
    await tester.pump(const Duration(seconds: 1));
  });

  testWidgets('offline while reconnecting says it will retry', (tester) async {
    final core = coreOf(await openTerminal(tester));
    core.emit(const NetworkEvent(false));
    core.emit(
      const TerminalEvent(handle: 'h1', phase: TerminalPhase.reconnecting),
    );
    await settle(tester);
    expect(
      find.text('You are offline. Reconnecting when the network is back.'),
      findsOneWidget,
    );
  });

  testWidgets('a lost connection offers Reconnect', (tester) async {
    final core = coreOf(await openTerminal(tester));
    core.emit(
      const TerminalEvent(
        handle: 'h1',
        phase: TerminalPhase.failed,
        message: 'The machine stopped answering.',
      ),
    );
    await settle(tester);
    expect(find.text('Connection lost'), findsOneWidget);
    expect(find.text('The machine stopped answering.'), findsOneWidget);
    await tester.tap(find.text('Reconnect'));
    await settle(tester);
    expect(core.calls, contains('terminal.reconnect h1'));
  });

  testWidgets('a closed terminal says so', (tester) async {
    final core = coreOf(await openTerminal(tester));
    core.emit(const TerminalEvent(handle: 'h1', phase: TerminalPhase.closed));
    await settle(tester);
    expect(find.text('Terminal closed'), findsOneWidget);
    expect(find.text('Reconnect'), findsOneWidget);
  });

  testWidgets('a terminal the core closed says why, as a note not an error', (
    tester,
  ) async {
    final core = coreOf(await openTerminal(tester));
    const why = 'Switched to Acme; reopen this terminal there.';
    core.emit(
      const TerminalEvent(
        handle: 'h1',
        phase: TerminalPhase.closed,
        message: why,
      ),
    );
    await settle(tester);
    expect(find.text('Terminal closed'), findsOneWidget);
    expect(find.text(why), findsOneWidget);
    expect(tester.takeException(), isNull);
  });

  testWidgets('an ended session can be closed', (tester) async {
    final core = coreOf(await openTerminal(tester));
    core.emit(const TerminalEvent(handle: 'h1', phase: TerminalPhase.ended));
    await settle(tester);
    expect(find.text('Terminal closed'), findsOneWidget);
    await tester.tap(find.text('Close tab'));
    await settle(tester);
    expect(core.calls, contains('terminal.close h1'));
    expect(find.text('terminal h1'), findsNothing);
  });

  Future<void> more(WidgetTester tester, String item) async {
    await tester.tap(find.byTooltip('More'));
    await settle(tester);
    await tester.tap(find.text(item));
    await settle(tester);
  }

  testWidgets('Close tab leaves the shell running and says so', (tester) async {
    final core = coreOf(await openTerminal(tester));
    await more(tester, 'Close tab');
    expect(core.calls, contains('terminal.close h1'));
    expect(find.text('shell 1 keeps running on nas'), findsOneWidget);
  });

  testWidgets('Close terminal ends the shell for everyone, and asks first', (
    tester,
  ) async {
    final core = coreOf(await openTerminal(tester));
    await more(tester, 'Close terminal');
    expect(find.text('Close shell 1?'), findsOneWidget);
    expect(core.calls, isNot(contains('terminal.end h1')));
    await tester.tap(find.widgetWithText(TextButton, 'Close terminal'));
    await settle(tester);
    expect(core.calls, contains('terminal.end h1'));
  });

  testWidgets('a lost terminal keeps its last output in view', (tester) async {
    final core = coreOf(await openTerminal(tester));
    core.emit(const TerminalEvent(handle: 'h1', phase: TerminalPhase.failed));
    await settle(tester);
    final bar = tester.getRect(find.text('Connection lost'));
    expect(
      bar.top,
      greaterThan(tester.getRect(find.text('terminal h1')).bottom),
    );
  });

  testWidgets('a phone on its side gives the terminal the height', (
    tester,
  ) async {
    await openTerminal(tester, size: const Size(800, 360));
    expect(find.byTooltip('New terminal'), findsNothing); // in the menu
    await more(tester, 'New terminal');
    expect(find.text('shell 2'), findsOneWidget); // two: the tabs show
    expect(tester.takeException(), isNull);
  });

  testWidgets('extra keys go to the native view by name', (tester) async {
    await openTerminal(tester, size: wide);
    for (final label in ['Esc', 'Tab', '↑', 'PgDn', '/']) {
      await tester.tap(
        label == '↑' ? find.byIcon(Icons.arrow_upward) : find.text(label),
      );
    }
    await settle(tester);
    expect(terminalControllers['h1']!.calls, [
      'focus', // the keyboard opens with the first terminal
      'key esc',
      'key tab',
      'key up',
      'key pageDown',
      'text /',
    ]);
  });

  testWidgets('Ctrl latches in the native view until it reports it used up', (
    tester,
  ) async {
    await openTerminal(tester, size: wide);
    final view = terminalControllers['h1']!;
    bool lit() => tester.widget<ExtraKeys>(find.byType(ExtraKeys)).ctrl;
    await tester.tap(find.text('Ctrl'));
    await settle(tester);
    expect(view.calls, contains('modifiers true false'));
    expect(lit(), isTrue);

    // A key typed on Android's keyboard used the latch: the chip lets go.
    view.request.onModifiers(false, false);
    await settle(tester);
    expect(lit(), isFalse);
  });

  testWidgets('Alt and Ctrl latch together', (tester) async {
    await openTerminal(tester, size: wide);
    await tester.tap(find.text('Alt'));
    await tester.pump(); // a frame between taps, as on a device: the row shows the latch it is given
    await tester.tap(find.text('Ctrl'));
    await settle(tester);
    expect(terminalControllers['h1']!.calls.last, 'modifiers true true');
  });

  testWidgets('copy, paste and select all go to the native view', (
    tester,
  ) async {
    await openTerminal(tester);
    // Copy last: its message floats over the extra-keys row.
    await tester.tap(find.byTooltip('Paste').first);
    await settle(tester);
    await tester.tap(find.byTooltip('More'));
    await settle(tester);
    await tester.tap(find.text('Select all'));
    await settle(tester);
    await tester.tap(find.byTooltip('Copy'));
    await settle(tester);
    expect(
      terminalControllers['h1']!.calls,
      containsAll(['copy', 'paste', 'selectAll']),
    );
    expect(find.text('Copied'), findsOneWidget);
  });

  testWidgets('text size changes are saved and reach the view', (tester) async {
    final models = await openTerminal(tester);
    expect(models.settings.fontSize, 14);
    await tester.tap(find.byTooltip('More'));
    await settle(tester);
    await tester.tap(find.text('Larger text'));
    await settle(tester);
    expect(models.settings.fontSize, 15);
    expect(find.text('terminal h1'), findsOneWidget);
  });

  testWidgets('a second terminal adds a tab and keeps the first', (
    tester,
  ) async {
    final core = coreOf(await openTerminal(tester));
    await tester.tap(find.byTooltip('New terminal'));
    await settle(tester);
    expect(core.calls.where((c) => c == 'terminal.open new').length, 2);
    expect(find.text('shell 1'), findsOneWidget);
    expect(find.text('shell 2'), findsOneWidget);
    expect(find.text('terminal h2'), findsOneWidget);

    await tester.tap(find.text('shell 1'));
    await settle(tester);
    expect(find.text('terminal h1'), findsOneWidget);
  });

  testWidgets('a tab opened without its name gets it, at full width', (
    tester,
  ) async {
    final core = FakeCore()
      ..unnamedOpen = true
      ..onSessions = (_) async => const [
        TerminalSession(id: 's1', name: 'build-server'),
      ];
    await pumpApp(tester, core);
    await tester.tap(find.text('nas'));
    await settle(tester);
    await tester.tap(find.text('New terminal'));
    await settle(tester);
    expect(find.text('build-server'), findsOneWidget);
    final chip = find.ancestor(
      of: find.text('build-server'),
      matching: find.byType(InkWell),
    );
    // Dot, gap, the whole name and the padding: not the 48 dp an empty label leaves.
    final name = tester.getSize(find.text('build-server')).width;
    expect(tester.getSize(chip.first).width, greaterThanOrEqualTo(name + 40));
  });

  testWidgets('a tab whose name is not known yet says Terminal', (
    tester,
  ) async {
    final core = FakeCore()..unnamedOpen = true;
    await pumpApp(tester, core);
    await tester.tap(find.text('nas'));
    await settle(tester);
    await tester.tap(find.text('New terminal'));
    await settle(tester);
    expect(find.text('Terminal'), findsAtLeastNWidgets(1));
  });

  testWidgets('a terminal stays open when leaving it for the machine page', (
    tester,
  ) async {
    final models = await openTerminal(tester);
    await tester.pageBack();
    await settle(tester);
    expect(find.text('New terminal'), findsOneWidget);
    expect(models.terminals.tabsFor('m1').length, 1);
  });

  testWidgets('New terminal on the details starts another session', (
    tester,
  ) async {
    final core = FakeCore()
      ..onSessions = (_) async => const [
        TerminalSession(id: 'work', name: 'work'),
      ];
    await pumpApp(tester, core);
    await tester.tap(find.text('nas'));
    await settle(tester);
    await tester.tap(find.text('New terminal'));
    await settle(tester);
    expect(core.calls, contains('terminal.open new'));
    expect(find.text('terminal h1'), findsOneWidget);
  });

  testWidgets('every terminal control meets the tap target guideline', (
    tester,
  ) async {
    final handle = tester.ensureSemantics();
    final models = await openTerminal(tester);
    // Not the extra-keys row: its 37.5 dp rows are a deliberate choice so the terminal keeps the screen. The tab bar is
    // 36 dp high for the same reason; a phone on its side hides it, and every other control stays at 48 dp.
    models.terminalPrefs.setExtraKeys([]);
    await settle(tester);
    expect(
      tester.getSize(find.byTooltip('New terminal')).height,
      lessThanOrEqualTo(36),
    );
    tester.view.physicalSize =
        const Size(800, 360) * tester.view.devicePixelRatio;
    await settle(tester);
    await expectLater(tester, meetsGuideline(androidTapTargetGuideline));
    handle.dispose();
  });

  testWidgets('Reconnect clears the reason of the state before', (
    tester,
  ) async {
    final core = coreOf(await openTerminal(tester));
    core.emit(
      const TerminalEvent(
        handle: 'h1',
        phase: TerminalPhase.failed,
        message: 'The machine stopped answering.',
      ),
    );
    await settle(tester);
    await tester.tap(find.text('Reconnect'));
    await settle(tester);
    expect(core.calls, contains('terminal.reconnect h1'));
    expect(find.text('Reconnecting'), findsOneWidget);
    expect(
      find.text('Reconnecting: The machine stopped answering.'),
      findsNothing,
    );
  });

  testWidgets('resume leaves an ended session ended', (tester) async {
    final models = await openTerminal(tester);
    final core = coreOf(models);
    core.emit(
      const TerminalEvent(
        handle: 'h1',
        phase: TerminalPhase.ended,
        message: 'The session ended (exit 0).',
      ),
    );
    await settle(tester);
    models.resumed();
    await settle(tester);
    expect(core.calls, isNot(contains('terminal.reconnect h1')));
    expect(find.text('Terminal closed'), findsOneWidget);
    expect(find.textContaining('Reconnecting'), findsNothing);
  });

  testWidgets('resume reconnects a dropped terminal', (tester) async {
    final models = await openTerminal(tester);
    final core = coreOf(models);
    core.emit(
      const TerminalEvent(
        handle: 'h1',
        phase: TerminalPhase.reconnecting,
        message: 'The connection dropped.',
      ),
    );
    await settle(tester);
    models.resumed();
    await settle(tester);
    expect(core.calls, contains('terminal.reconnect h1'));
  });
}
