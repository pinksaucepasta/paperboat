import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';
import 'package:paperboat/core/events.dart';
import 'package:paperboat/core/files_models.dart';
import 'package:paperboat/core/models.dart';
import 'package:paperboat/ui/browser_sheet.dart';

import 'fake_core.dart';
import 'harness.dart';

/// A button that cannot work now says why, and no internal word is shown.
Machine box({
  bool online = true,
  bool canTerminal = true,
  bool canReceiveFiles = true,
  Blocked filesBlocked = Blocked.none,
}) => Machine(
  id: 'm2',
  alias: 'box',
  online: online,
  canTerminal: canTerminal,
  canReceiveFiles: canReceiveFiles,
  filesBlocked: filesBlocked,
);

Future<FakeCore> start(WidgetTester tester, List<Machine> machines) async {
  final core = FakeCore()..onMachines = () async => MachineList(machines);
  await pumpApp(tester, core);
  return core;
}

Future<void> menu(WidgetTester tester, String machine, String item) async {
  await tester.tap(find.byTooltip('Actions for $machine'));
  await settle(tester);
  await tester.tap(find.text(item));
  await settle(tester);
}

void main() {
  for (final (machine, says) in [
    (box(online: false), 'box is offline'),
    (box(canTerminal: false), 'Paperboat is starting on box'),
    (box(), 'box has no published ports'),
  ]) {
    testWidgets('Open in browser says: $says', (tester) async {
      await start(tester, [machine]);
      await menu(tester, 'box', 'Open in browser');
      expect(find.text(says), findsOneWidget);
      expect(
        find.textContaining('has no published ports'),
        says.contains('ports') ? findsOneWidget : findsNothing,
      );
    });
  }

  testWidgets('the VPN card in a sheet says what the VPN is doing', (
    tester,
  ) async {
    final core = FakeCore();
    await pumpApp(tester, core);
    await menu(tester, 'nas', 'Open in browser');
    Finder inCard(Finder finder) =>
        find.descendant(of: find.byType(VpnOffCard), matching: finder);
    VoidCallback? turnOn() => tester
        .widget<FilledButton>(inCard(find.byType(FilledButton)))
        .onPressed;
    for (final (state, title, enabled) in const [
      (VpnState(VpnPhase.off), 'The VPN is off', true),
      (VpnState(VpnPhase.starting), 'Turning on', false),
      (VpnState(VpnPhase.stopping), 'Turning off', false),
      (
        VpnState(VpnPhase.error, message: 'Android refused.'),
        'Couldn’t turn on',
        true,
      ),
    ]) {
      core.emit(VpnEvent(state));
      await settle(tester);
      expect(inCard(find.text(title)), findsOneWidget);
      expect(turnOn() != null, enabled, reason: title);
    }
    expect(inCard(find.text('Android refused.')), findsOneWidget);
  });

  testWidgets('Share files on an online machine says what stops it', (
    tester,
  ) async {
    await start(tester, [
      box(canReceiveFiles: false, filesBlocked: Blocked.notAllowed),
    ]);
    await menu(tester, 'box', 'Share files');
    expect(find.textContaining('send files to box'), findsOneWidget);
    expect(find.textContaining('Bring it online'), findsNothing);
  });

  testWidgets('Send files to an app with nothing to hold them says so first', (
    tester,
  ) async {
    await start(tester, const [
      Machine(id: 'p2', alias: 'tablet', online: false, phone: PhoneInfo()),
    ]);
    await menu(tester, 'tablet', 'Send files');
    expect(find.text('None of your machines is online'), findsOneWidget);
    expect(find.text('Choose files'), findsNothing);
  });

  testWidgets('the notification switch shows what Android allows', (
    tester,
  ) async {
    final core = FakeCore()
      ..systemPermissions = const SystemPermissions(notifications: false);
    final models = await pumpApp(tester, core);
    await tester.tap(find.byTooltip('Account and settings'));
    await settle(tester);
    await reach(tester, find.text('Terminal settings'));
    await tester.tap(find.text('Terminal settings'));
    await settle(tester);
    final tile = find.widgetWithText(SwitchListTile, 'Notification');
    bool shown() => tester.widget<SwitchListTile>(tile).value;
    await reach(tester, tile);
    await tester.tap(tile);
    await settle(tester);
    expect(models.terminalPrefs.bell.notify, isTrue);
    expect(core.calls, contains('settings.open notifications'));
    expect(shown(), isFalse);

    core.systemPermissions = const SystemPermissions(notifications: true);
    tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.inactive);
    tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.resumed);
    await settle(tester);
    expect(shown(), isTrue);
  });

  testWidgets('details show a tag without its prefix', (tester) async {
    await pumpApp(tester, FakeCore());
    await menu(tester, 'nas', 'Details');
    await reach(
      tester,
      find.text('home, prod'),
      within: find.byType(BottomSheet),
    );
    expect(find.text('home, prod'), findsOneWidget);
  });

  testWidgets('a removed holding machine is "a machine"', (tester) async {
    final core = FakeCore()
      ..serverTransfers = [
        const ServerTransfer(
          id: 's1',
          files: [(name: 'plan.pdf', size: 1)],
          totalBytes: 1,
          destinationName: 'desk',
          state: ServerTransferState.paused,
          pauseReason: 'waiting_holder_offline',
        ),
      ];
    await pumpApp(tester, core);
    await openDrawerTo(tester, 'Files');
    expect(
      find.text(
        'a machine keeps the files and is offline. They arrive when both '
        'machines are on.',
      ),
      findsOneWidget,
    );
  });

  testWidgets('a terminal of a machine that is gone keeps its name', (
    tester,
  ) async {
    final core = FakeCore();
    final models = await pumpApp(tester, core);
    await menu(tester, 'nas', 'Open terminal');
    core.onMachines = () async => const MachineList([]);
    await models.machines.load(silent: true);
    await settle(tester);
    expect(
      find.descendant(of: find.byType(AppBar), matching: find.text('nas')),
      findsOneWidget,
    );
  });
}
