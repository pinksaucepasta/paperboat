import 'dart:async';

import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';
import 'package:paperboat/core/events.dart';
import 'package:paperboat/core/models.dart';
import 'package:paperboat/state/app_models.dart';
import 'package:paperboat/ui/exit_node.dart';
import 'package:paperboat/ui/files/pick_sheet.dart';
import 'package:paperboat/ui/machine_actions.dart';
import 'package:paperboat/ui/machine_icon_sheet.dart';
import 'package:paperboat/ui/machine_info.dart';
import 'package:paperboat/ui/machine_picker.dart';
import 'package:paperboat/ui/terminal/extra_keys_editor_screen.dart';
import 'package:paperboat/ui/terminal/terminal_links_sheet.dart';
import 'package:paperboat/ui/terminal/terminal_theme_sheet.dart';
import 'package:paperboat/ui/workspace_switcher.dart';
import 'package:paperboat/widgets/reason_card.dart';

import 'fake_core.dart';
import 'harness.dart';

const _sizes = [Size(360, 740), Size(412, 915)];
const _topBar = 24.0;
const _bottomBar = 24.0;

List<Machine> _manyMachines(int count) => [
  for (var i = 0; i < count; i++)
    Machine(
      id: 'm-$i',
      alias: 'box-$i',
      online: true,
      platform: 'linux',
      canTerminal: true,
      canReceiveFiles: true,
    ),
];

Future<AppModels> _boot(
  WidgetTester tester,
  FakeCore core,
  Size size, {
  Map<String, String> stored = const {'vpnExplained': 'yes'},
}) async {
  const bars = FakeViewPadding(top: _topBar * 3, bottom: _bottomBar * 3);
  tester.view.padding = bars;
  tester.view.viewPadding = bars;
  return pumpApp(tester, core, size: size, stored: stored);
}

BuildContext _ctx(WidgetTester tester) =>
    tester.element(find.byType(Scaffold).first);

List<ScrollPosition> _verticalScrollsInSheet(WidgetTester tester) {
  final found = find.descendant(
    of: find.byType(BottomSheet),
    matching: find.byType(Scrollable),
  );
  return [
    for (final s in tester.stateList<ScrollableState>(found))
      if (s.position.axis == Axis.vertical) s.position,
  ];
}

void _expectFits(WidgetTester tester, Size size, String label) {
  final sheet = find.byType(BottomSheet);
  expect(sheet, findsOneWidget, reason: '$label sheet is open');
  expect(find.byType(DraggableScrollableSheet), findsNothing, reason: label);
  final rect = tester.getRect(sheet);
  final maxHeight = size.height - _topBar;
  expect(
    rect.height,
    lessThan(maxHeight - 1),
    reason: '$label leaves no empty space up to the status bar',
  );
  for (final p in _verticalScrollsInSheet(tester)) {
    expect(p.maxScrollExtent, 0, reason: '$label fits without scrolling');
  }
}

void _expectAtMaxHeight(WidgetTester tester, Size size, String label) {
  final sheet = find.byType(BottomSheet);
  expect(sheet, findsOneWidget, reason: '$label sheet is open');
  expect(find.byType(DraggableScrollableSheet), findsNothing, reason: label);
  final rect = tester.getRect(sheet);
  final maxHeight = size.height - _topBar;
  expect(
    rect.top,
    closeTo(_topBar, 1.0),
    reason: '$label stops below the status bar',
  );
  expect(
    rect.height,
    closeTo(maxHeight, 1.0),
    reason: '$label fills up to the status bar',
  );
  final scrolls = _verticalScrollsInSheet(tester);
  expect(
    scrolls.any((p) => p.maxScrollExtent > 0),
    isTrue,
    reason: '$label scrolls when taller than the screen',
  );
}

void _expectFitsOrAtMax(WidgetTester tester, Size size, String label) {
  final scrolls = _verticalScrollsInSheet(tester);
  if (scrolls.any((p) => p.maxScrollExtent > 0)) {
    _expectAtMaxHeight(tester, size, label);
  } else {
    _expectFits(tester, size, label);
  }
}

Future<void> _close(WidgetTester tester) async {
  Navigator.of(_ctx(tester)).pop();
  await settle(tester);
}

void main() {
  for (final size in _sizes) {
    final label = '${size.width.toInt()}x${size.height.toInt()}';

    group('bottom sheets at $label', () {
      testWidgets('showDetailsSheet fits short content and caps long content', (
        tester,
      ) async {
        await _boot(tester, FakeCore(), size);
        final notifier = ChangeNotifier();
        addTearDown(notifier.dispose);

        unawaited(
          showDetailsSheet(
            _ctx(tester),
            listenable: notifier,
            details: (_) => const [
              DetailField('Name', 'nas'),
              DetailField('Status', 'Online'),
            ],
          ),
        );
        await settle(tester);
        _expectFits(tester, size, 'showDetailsSheet short');
        await _close(tester);

        unawaited(
          showDetailsSheet(
            _ctx(tester),
            listenable: notifier,
            details: (_) => [
              for (var i = 0; i < 30; i++) DetailField('Field $i', 'Value $i'),
            ],
          ),
        );
        await settle(tester);
        _expectAtMaxHeight(tester, size, 'showDetailsSheet long');
        await _close(tester);
      });

      testWidgets('showMachineDetails fits when content fits', (tester) async {
        await _boot(tester, FakeCore(), size);
        unawaited(
          showMachineDetails(
            _ctx(tester),
            const Machine(id: 'm1', alias: 'tiny', online: true),
          ),
        );
        await settle(tester);
        _expectFits(tester, size, 'showMachineDetails');
        await _close(tester);
      });

      testWidgets('openMachinePage fits when VPN is off', (tester) async {
        await _boot(tester, FakeCore(), size);
        unawaited(openMachinePage(_ctx(tester), nas));
        await settle(tester);
        _expectFits(tester, size, 'openMachinePage');
        await _close(tester);
      });

      testWidgets('showMachinePicker fits short lists and caps long lists', (
        tester,
      ) async {
        final core = FakeCore()
          ..onMachines = () async => MachineList([nas, pi]);
        final models = await _boot(tester, core, size);

        unawaited(
          showMachinePicker(
            _ctx(tester),
            title: 'Pick machine',
            files: true,
            onChosen: (_) {},
          ),
        );
        await settle(tester);
        _expectFits(tester, size, 'showMachinePicker short');
        await _close(tester);

        core.onMachines = () async => MachineList(_manyMachines(25));
        await models.machines.load(silent: true);
        unawaited(
          showMachinePicker(
            _ctx(tester),
            title: 'Pick machine',
            files: true,
            onChosen: (_) {},
          ),
        );
        await settle(tester);
        _expectAtMaxHeight(tester, size, 'showMachinePicker long');
        await _close(tester);
      });

      testWidgets('showSendPicker fits short lists and caps long lists', (
        tester,
      ) async {
        final core = FakeCore()
          ..onMachines = () async => MachineList([nas, pi]);
        final models = await _boot(tester, core, size);

        unawaited(
          showSendPicker(
            _ctx(tester),
            title: 'Send to',
            phones: false,
            onSend: (_, _, _) {},
          ),
        );
        await settle(tester);
        _expectFits(tester, size, 'showSendPicker short');
        await _close(tester);

        core.onMachines = () async => MachineList(_manyMachines(25));
        await models.machines.load(silent: true);
        unawaited(
          showSendPicker(
            _ctx(tester),
            title: 'Send to',
            phones: false,
            onSend: (_, _, _) {},
          ),
        );
        await settle(tester);
        _expectAtMaxHeight(tester, size, 'showSendPicker long');
        await _close(tester);
      });

      testWidgets('exit node sheet fits short lists and caps long lists', (
        tester,
      ) async {
        final core = FakeCore()
          ..exits = const ExitNodes([
            ExitNode(id: 'm1', alias: 'homelab', online: true),
            ExitNode(id: 'm2', alias: 'laptop'),
          ]);
        await _boot(tester, core, size);
        core.emit(
          const VpnEvent(VpnState(VpnPhase.on, address: '100.127.0.1')),
        );
        await settle(tester);

        await tester.tap(find.byType(ExitNodeRow));
        await settle(tester);
        _expectFits(tester, size, 'exit node short');
        await _close(tester);

        core.exits = ExitNodes([
          for (var i = 0; i < 25; i++)
            ExitNode(id: 'e-$i', alias: 'exit-$i', online: true),
        ]);
        await tester.tap(find.byType(ExitNodeRow));
        await settle(tester);
        _expectAtMaxHeight(tester, size, 'exit node long');
        await _close(tester);
      });

      testWidgets('theme sheets fill max height and keep chosen row visible', (
        tester,
      ) async {
        final models = await _boot(tester, FakeCore(), size);
        models.terminalPrefs.setAccountTheme('solarized-light');

        unawaited(pickAccountTheme(_ctx(tester), models));
        await settle(tester);
        _expectAtMaxHeight(tester, size, 'pickAccountTheme');
        final chosenAccount = find.descendant(
          of: find.byType(BottomSheet),
          matching: find.text('Solarized Light'),
        );
        expect(chosenAccount, findsOneWidget);
        expect(
          tester.getRect(chosenAccount).bottom,
          lessThanOrEqualTo(tester.getRect(find.byType(BottomSheet)).bottom),
        );
        await _close(tester);

        unawaited(showTerminalThemes(_ctx(tester), models));
        await settle(tester);
        _expectAtMaxHeight(tester, size, 'showTerminalThemes');
        final chosenTerminal = find.descendant(
          of: find.byType(BottomSheet),
          matching: find.text('Solarized Light'),
        );
        expect(chosenTerminal, findsOneWidget);
        expect(
          tester.getRect(chosenTerminal).bottom,
          lessThanOrEqualTo(tester.getRect(find.byType(BottomSheet)).bottom),
        );
        await _close(tester);
      });

      testWidgets('showMachineIconSheet fits or fills max height', (
        tester,
      ) async {
        await _boot(tester, FakeCore(), size);
        unawaited(showMachineIconSheet(_ctx(tester), nas));
        await settle(tester);
        _expectFitsOrAtMax(tester, size, 'showMachineIconSheet');
        await _close(tester);
      });

      testWidgets('workspace switcher fits short lists and caps long lists', (
        tester,
      ) async {
        final core = FakeCore()
          ..workspaceItems = [personal, acme]
          ..savedAccounts = const [
            SavedAccount(id: 'a1', email: 'ada@example.test', current: true),
          ];
        await _boot(tester, core, size);
        await tester.tap(find.byTooltip('Open navigation menu'));
        await settle(tester);
        await tester.tap(find.byType(WorkspaceTile));
        await settle(tester);
        _expectFits(tester, size, 'workspace switcher short');
        await _close(tester);

        core.workspaceItems = [
          personal,
          for (var i = 0; i < 25; i++)
            Workspace(id: 'w-$i', name: 'Team $i', kind: 'team'),
        ];
        await tester.tap(find.byType(WorkspaceTile));
        await settle(tester);
        _expectAtMaxHeight(tester, size, 'workspace switcher long');
        await _close(tester);
      });

      testWidgets('showAccountSheet fits short lists', (tester) async {
        final core = FakeCore()
          ..savedAccounts = const [
            SavedAccount(id: 'a1', email: 'ada@example.test', current: true),
            SavedAccount(id: 'a2', email: 'grace@example.test'),
          ];
        await _boot(tester, core, size);
        unawaited(showAccountSheet(_ctx(tester)));
        await settle(tester);
        _expectFits(tester, size, 'showAccountSheet');
        await _close(tester);
      });

      testWidgets('extra keys picker fits or fills max height', (tester) async {
        await _boot(tester, FakeCore(), size);
        unawaited(
          Navigator.of(_ctx(tester)).push(
            MaterialPageRoute<void>(
              builder: (_) => const ExtraKeysEditorScreen(),
            ),
          ),
        );
        await settle(tester);
        await tester.tap(find.text('Add a key'));
        await settle(tester);
        _expectFitsOrAtMax(tester, size, 'extra keys picker');
        await _close(tester);
      });

      testWidgets('showTerminalLinks is not capped at 60% of the screen', (
        tester,
      ) async {
        await _boot(tester, FakeCore(), size);
        // 6 links exceed 60% of 740 dp while still fitting under the status bar: a link row
        // is at its three-line height, so 8 already reach it and scroll (the long case below,
        // measured in run 52356239398: 8 links still capped at the full 716 dp).
        unawaited(
          showTerminalLinks(_ctx(tester), [
            for (var i = 0; i < 6; i++) 'https://example.test/link/$i',
          ], (_) async {}),
        );
        await settle(tester);
        _expectFits(tester, size, 'showTerminalLinks medium');
        await _close(tester);

        unawaited(
          showTerminalLinks(_ctx(tester), [
            for (var i = 0; i < 30; i++) 'https://example.test/link/$i',
          ], (_) async {}),
        );
        await settle(tester);
        _expectAtMaxHeight(tester, size, 'showTerminalLinks long');
        await _close(tester);
      });

      testWidgets('showReason fits short card without stretching', (
        tester,
      ) async {
        await _boot(tester, FakeCore(), size);
        unawaited(
          showReason(
            _ctx(tester),
            const ReasonCard(
              icon: Icons.lock_outline,
              title: 'Not allowed',
              fix: 'Ask your team admin for access.',
            ),
          ),
        );
        await settle(tester);
        _expectFits(tester, size, 'showReason');
        await _close(tester);
      });

      testWidgets('pickFiles fits initial choices', (tester) async {
        await _boot(tester, FakeCore(), size);
        unawaited(pickFiles(_ctx(tester)));
        await settle(tester);
        _expectFits(tester, size, 'pickFiles');
        await _close(tester);
      });

      testWidgets('usage explain sheet fits', (tester) async {
        final core = FakeCore()..usageSummary = usageFixture();
        await _boot(tester, core, size);
        await openDrawerTo(tester, 'Usage');
        await tester.tap(find.byTooltip('About hosted traffic'));
        await settle(tester);
        _expectFits(tester, size, 'usage explain');
        await _close(tester);
      });

      testWidgets('vpn explain sheet fits', (tester) async {
        await _boot(tester, FakeCore(), size, stored: const {});
        await tester.tap(find.byKey(const ValueKey('vpn-card-toggle')));
        await settle(tester);
        _expectFits(tester, size, 'vpn explain');
        await _close(tester);
      });
    });
  }

  testWidgets('search field in showMachinePicker stays above the keyboard', (
    tester,
  ) async {
    final core = FakeCore()
      ..onMachines = () async => MachineList(_manyMachines(12));
    await _boot(tester, core, const Size(360, 740));
    tester.view.viewInsets = const FakeViewPadding(bottom: 300 * 3);
    unawaited(
      showMachinePicker(
        _ctx(tester),
        title: 'Pick machine',
        files: true,
        onChosen: (_) {},
      ),
    );
    await settle(tester);
    final search = find.descendant(
      of: find.byType(BottomSheet),
      matching: find.byType(TextField),
    );
    expect(search, findsOneWidget);
    expect(tester.getRect(search).bottom, lessThanOrEqualTo(740 - 300));
    await _close(tester);
  });

  testWidgets('a short list sheet closes when dragged down', (tester) async {
    final core = FakeCore()..onMachines = () async => MachineList([nas, pi]);
    await _boot(tester, core, const Size(360, 740));
    unawaited(
      showMachinePicker(
        _ctx(tester),
        title: 'Pick machine',
        files: true,
        onChosen: (_) {},
      ),
    );
    await settle(tester);
    await tester.drag(
      find.descendant(
        of: find.byType(BottomSheet),
        matching: find.text('Pick machine'),
      ),
      const Offset(0, 400),
    );
    await settle(tester);
    expect(find.byType(BottomSheet), findsNothing);
  });
}
