import 'package:flutter/gestures.dart';
import 'package:flutter/services.dart';
import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:paperboat/core/events.dart';
import 'package:paperboat/state/app_models.dart';
import 'package:paperboat/state/settings.dart';
import 'package:paperboat/ui/terminal/extra_key_defs.dart';
import 'package:paperboat/ui/terminal/terminal_prefs.dart';

import 'fake_core.dart';
import 'harness.dart';

Future<AppModels> openTerminal(WidgetTester tester) async {
  final models = await pumpApp(tester, FakeCore());
  await tester.tap(find.text('nas'));
  await settle(tester);
  await tester.tap(find.text('New terminal'));
  await settle(tester);
  // It opened with the keyboard; the tests look at what comes after.
  terminalControllers['h1']!.calls.clear();
  return models;
}

Future<void> openMenu(WidgetTester tester, String item) async {
  await tester.tap(find.byTooltip('More'));
  await settle(tester);
  await tester.tap(find.text(item));
  await settle(tester);
}

List<String> ids(TerminalPrefs prefs) => [
  for (final k in prefs.extraKeys) k.custom ? 'custom:${k.label}' : k.id,
];

void main() {
  group('extra keys', () {
    test('the default keys are two rows', () {
      List<String> labels(List<ExtraKeyDef> r) => [for (final k in r) k.label];
      final rows = extraKeyRows(defaultExtraKeys);
      expect(rows.length, 2);
      expect(labels(rows[0]), ['Esc', '/', '-', 'Home', '↑', 'End', 'PgUp']);
      expect(labels(rows[1]), ['Tab', 'Ctrl', 'Alt', '←', '↓', '→', 'PgDn']);
      // The swipe-up key on the dash, and the tilde on the slash.
      expect(rows[0][2].popup!.label, '|');
      expect(rows[0][1].popup!.label, '~');
    });

    test('popups and row breaks survive being saved', () async {
      final store = MemorySettingsStore();
      TerminalPrefs(store).setExtraKeys(defaultExtraKeys);
      final loaded = await TerminalPrefs.load(store);
      expect(loaded.extraKeysAreDefault, isTrue);
      expect(extraKeyRows(loaded.extraKeys).length, 2);
      expect(extraKeyRows(loaded.extraKeys)[0][2].popup!.label, '|');
    });

    test('rows are bounded: no leading, doubled or fifth row', () {
      final prefs = TerminalPrefs(MemorySettingsStore());
      const k = ExtraKeyDef.custom('a', 'a');
      prefs.setExtraKeys([
        ExtraKeyDef.rowBreak,
        k,
        ExtraKeyDef.rowBreak,
        ExtraKeyDef.rowBreak,
        k,
        for (var i = 0; i < 6; i++) ...[ExtraKeyDef.rowBreak, k],
      ]);
      final rows = extraKeyRows(prefs.extraKeys);
      expect(rows.length, ExtraKeyDef.maxRows);
      expect(prefs.extraKeys.first.isRowBreak, isFalse);
    });

    test('custom key escapes become characters', () {
      expect(ExtraKeyDef.expandEscapes(r'\e[A'), '\u001b[A');
      expect(ExtraKeyDef.expandEscapes(r'a\tb\\c'), 'a\tb\\c');
      expect(ExtraKeyDef.expandEscapes(r'\x02c'), '\u0002c');
      expect(ExtraKeyDef.expandEscapes(r'\r\n'), '\r\r');
      // Not an escape: stays as typed, including a trailing backslash and a short hex.
      expect(ExtraKeyDef.expandEscapes(r'\q\x2'), r'\q\x2');
      // A sign is not a hex digit: no negative character code, no plus.
      expect(ExtraKeyDef.expandEscapes(r'\x-1'), r'\x-1');
      expect(ExtraKeyDef.expandEscapes(r'\x+4'), r'\x+4');
      expect(ExtraKeyDef.expandEscapes(r'ab\'), r'ab\');
    });

    test('the key height is saved and kept in range', () async {
      final store = MemorySettingsStore();
      TerminalPrefs(store).setKeyScale(1.25);
      expect((await TerminalPrefs.load(store)).keyScale, 1.25);
      final prefs = TerminalPrefs(MemorySettingsStore())..setKeyScale(9);
      expect(prefs.keyScale, TerminalPrefs.maxKeyScale);
    });

    test('a saved row comes back with custom keys intact', () async {
      final store = MemorySettingsStore();
      final prefs = TerminalPrefs(store);
      prefs.setExtraKeys([
        defaultExtraKeys.first,
        const ExtraKeyDef.custom('gs', 'git status', enter: true),
      ]);
      final loaded = await TerminalPrefs.load(store);
      expect(ids(loaded), ['esc', 'custom:gs']);
      expect(loaded.extraKeys.last.typed, 'git status\r');
      expect(loaded.extraKeysAreDefault, isFalse);
    });

    test(
      'nothing saved, or text that is not a row, is the default row',
      () async {
        expect(
          (await TerminalPrefs.load(MemorySettingsStore())).extraKeysAreDefault,
          isTrue,
        );
        final broken = await TerminalPrefs.load(
          MemorySettingsStore({'terminal.extraKeys': 'not json'}),
        );
        expect(broken.extraKeysAreDefault, isTrue);
        final wrongShape = await TerminalPrefs.load(
          MemorySettingsStore({'terminal.extraKeys': '{"a": 1}'}),
        );
        expect(wrongShape.extraKeysAreDefault, isTrue);
      },
    );

    test('a person may empty the row', () async {
      final loaded = await TerminalPrefs.load(
        MemorySettingsStore({'terminal.extraKeys': '[]'}),
      );
      expect(loaded.extraKeys, isEmpty);
    });

    test('entries the app does not know or cannot use are dropped', () async {
      final long = 'x' * (ExtraKeyDef.maxLabel + 1);
      final loaded = await TerminalPrefs.load(
        MemorySettingsStore({
          'terminal.extraKeys':
              '["esc","gone",5,{"l":"","t":"x"},{"l":"a","t":""},'
              '{"l":"$long","t":"x"},{"l":"ok","t":"ls","e":true}]',
        }),
      );
      expect(ids(loaded), ['esc', 'custom:ok']);
    });

    test('the row is bounded', () {
      final prefs = TerminalPrefs(MemorySettingsStore());
      prefs.setExtraKeys([
        for (var i = 0; i < ExtraKeyDef.maxKeys + 10; i++)
          ExtraKeyDef.custom('k$i', 'x'),
      ]);
      expect(prefs.extraKeys.length, ExtraKeyDef.maxKeys);
    });

    test('control characters and function keys are in the catalog', () {
      final all = {
        for (final g in extraKeyGroups.values)
          for (final k in g) k.id: k,
      };
      expect(all['ctrl:c']!.typed, '\u0003');
      expect(all['ctrl:d']!.typed, '\u0004');
      expect(all['f12']!.key, 'f12');
      expect(all['delete']!.key, 'delete');
      expect(all['sym:\\']!.typed, r'\');
      // Ids are what the saved row refers to: none may repeat.
      expect(all.length, [for (final g in extraKeyGroups.values) ...g].length);
    });
  });

  group('bell and volume keys', () {
    test('the defaults', () async {
      final prefs = await TerminalPrefs.load(MemorySettingsStore());
      expect(prefs.bell.vibrate, isTrue);
      expect(prefs.bell.sound, isFalse);
      expect(prefs.bell.notify, isFalse);
      expect(prefs.bell.volume, BellPrefs.defaultVolume);
      expect(prefs.volumeKeys, isTrue);
    });

    test('choices are saved and read back', () async {
      final store = MemorySettingsStore();
      final prefs = TerminalPrefs(store);
      prefs.setBell(
        const BellPrefs(sound: true, vibrate: false, notify: true, volume: 0.5),
      );
      prefs.setVolumeKeys(false);
      final loaded = await TerminalPrefs.load(store);
      expect(loaded.bell.sound, isTrue);
      expect(loaded.bell.vibrate, isFalse);
      expect(loaded.bell.notify, isTrue);
      expect(loaded.bell.volume, 0.5);
      expect(loaded.volumeKeys, isFalse);
    });

    test('a volume out of range is brought into it', () async {
      final loaded = await TerminalPrefs.load(
        MemorySettingsStore({'terminal.bellVolume': '7'}),
      );
      expect(loaded.bell.volume, 1.0);
    });
  });

  group('on the terminal screen', () {
    testWidgets('links on screen lists what the view found and opens one', (
      tester,
    ) async {
      await openTerminal(tester);
      terminalControllers['h1']!.linkList = [
        'https://a.test/new',
        'http://b.test/old',
      ];
      await openMenu(tester, 'Links on screen');
      expect(find.text('https://a.test/new'), findsOneWidget);
      expect(find.text('http://b.test/old'), findsOneWidget);

      await tester.tap(find.text('http://b.test/old'));
      await settle(tester);
      expect(terminalControllers['h1']!.calls, [
        'links',
        'open http://b.test/old',
      ]);
    });

    testWidgets('search marks matches, counts them and ends on close', (
      tester,
    ) async {
      await openTerminal(tester);
      await openMenu(tester, 'Search');
      await tester.enterText(find.byType(TextField), 'err');
      await settle(tester);
      expect(find.text('1 of 3'), findsOneWidget);
      await tester.tap(find.byTooltip('Previous match'));
      await tester.enterText(find.byType(TextField), 'gone');
      await settle(tester);
      expect(find.text('No matches'), findsOneWidget);
      await tester.tap(find.byTooltip('Close search'));
      await settle(tester);
      expect(find.byType(TextField), findsNothing);
      expect(
        terminalControllers['h1']!.calls,
        containsAllInOrder([
          'search err 0',
          'search err 1',
          'search gone 0',
          'search  0',
          'focus',
        ]),
      );
    });

    testWidgets('links on screen says so when there are none', (tester) async {
      await openTerminal(tester);
      await openMenu(tester, 'Links on screen');
      expect(find.textContaining('No web links'), findsOneWidget);
    });

    testWidgets('the keyboard button shows the keyboard and hides it', (
      tester,
    ) async {
      await openTerminal(tester);
      await tester.tap(find.byTooltip('Show keyboard'));
      tester.view.viewInsets = const FakeViewPadding(bottom: 900);
      addTearDown(tester.view.resetViewInsets);
      await settle(tester);
      await tester.tap(find.byTooltip('Hide keyboard'));
      expect(terminalControllers['h1']!.calls, ['focus', 'hideKeyboard']);
    });

    testWidgets('the row follows the person\'s keys', (tester) async {
      final models = await openTerminal(tester);
      expect(find.text('Tab'), findsOneWidget);
      models.terminalPrefs.setExtraKeys([
        defaultExtraKeys.first,
        const ExtraKeyDef.custom('gs', 'git status', enter: true),
      ]);
      await settle(tester);
      expect(find.text('Tab'), findsNothing);

      await tester.tap(find.text('gs'));
      await tester.tap(find.text('Esc'));
      await settle(tester);
      expect(terminalControllers['h1']!.calls, [
        'text git status\r',
        'key esc',
      ]);
    });

    testWidgets('the view is told the bell and the volume keys', (
      tester,
    ) async {
      final models = await openTerminal(tester);
      final view = terminalControllers['h1']!;
      expect(view.request.bell.sound, isFalse);
      expect(view.request.volumeKeys, isTrue);
      expect(view.request.label, 'nas');

      models.terminalPrefs.setBell(const BellPrefs(sound: true));
      models.terminalPrefs.setVolumeKeys(false);
      await settle(tester);
      expect(view.request.bell.sound, isTrue);
      expect(view.request.volumeKeys, isFalse);
    });
  });

  group('extra keys on the terminal screen', () {
    testWidgets('two rows of keys, side by side in each row', (tester) async {
      await openTerminal(tester);
      final top = tester.getCenter(find.text('Esc')).dy;
      final bottom = tester.getCenter(find.text('Tab')).dy;
      expect(bottom, greaterThan(top + 20));
      expect(tester.getCenter(find.text('Home')).dy, closeTo(top, 0.01));
    });

    testWidgets('a held arrow repeats until it is let go', (tester) async {
      await openTerminal(tester);
      final calls = terminalControllers['h1']!.calls;
      final g = await tester.startGesture(
        tester.getCenter(find.byIcon(Icons.arrow_upward)),
      );
      await tester.pump(kLongPressTimeout + const Duration(milliseconds: 10));
      await tester.pump(const Duration(milliseconds: 165));
      await g.up();
      await tester.pump();
      final ups = calls.where((c) => c == 'key up').length;
      expect(ups, greaterThanOrEqualTo(3));
      await tester.pump(const Duration(milliseconds: 400));
      expect(calls.where((c) => c == 'key up').length, ups);
    });

    testWidgets('a tap on an arrow sends it once', (tester) async {
      await openTerminal(tester);
      await tester.tap(find.byIcon(Icons.arrow_upward));
      await tester.pump(kLongPressTimeout * 2);
      expect(terminalControllers['h1']!.calls, ['key up']);
    });

    testWidgets('a swipe up on the dash sends its popup key', (tester) async {
      await openTerminal(tester);
      final calls = terminalControllers['h1']!.calls;
      final g = await tester.startGesture(tester.getCenter(find.text('-')));
      await g.moveBy(const Offset(0, -60));
      await tester.pump();
      await g.up();
      await settle(tester);
      expect(calls, ['text |']);
    });

    testWidgets('a drag across a key (scrolling the row) presses nothing', (
      tester,
    ) async {
      await openTerminal(tester);
      final g = await tester.startGesture(tester.getCenter(find.text('Esc')));
      await g.moveBy(const Offset(60, 0));
      await tester.pump(kLongPressTimeout * 2);
      await g.up();
      await settle(tester);
      expect(terminalControllers['h1']!.calls, isEmpty);
    });

    testWidgets('a tap on the dash sends the dash', (tester) async {
      await openTerminal(tester);
      await tester.tap(find.text('-'));
      await settle(tester);
      expect(terminalControllers['h1']!.calls, ['text -']);
    });

    testWidgets('Ctrl latches on a tap and locks on a long press', (
      tester,
    ) async {
      await openTerminal(tester);
      final calls = terminalControllers['h1']!.calls;
      await tester.tap(find.text('Ctrl'));
      await settle(tester);
      expect(calls.last, 'modifiers true false');

      await tester.tap(find.text('Ctrl')); // off again
      await settle(tester);
      expect(calls.last, 'modifiers false false');

      final g = await tester.startGesture(tester.getCenter(find.text('Ctrl')));
      await tester.pump(kLongPressTimeout + const Duration(milliseconds: 10));
      await g.up();
      await settle(tester);
      expect(calls.last, 'modifiers true false lock ctrl');
    });
  });

  group('bell notification tap', () {
    Future<void> tapNotification(WidgetTester tester, String handle) async {
      final call = const StandardMethodCodec().encodeMethodCall(
        MethodCall('open', {'handle': handle}),
      );
      await tester.binding.defaultBinaryMessenger.handlePlatformMessage(
        'paperboat/terminal',
        call,
        (_) {},
      );
      await settle(tester);
    }

    testWidgets('opens the terminal that rang, when it is not on screen', (
      tester,
    ) async {
      await openTerminal(tester);
      await tester.pageBack();
      await settle(tester);
      expect(find.text('terminal h1'), findsNothing);

      await tapNotification(tester, 'h1');
      expect(find.text('terminal h1'), findsOneWidget);
    });

    testWidgets('does not stack a second screen on the one showing', (
      tester,
    ) async {
      await openTerminal(tester);
      await tapNotification(tester, 'h1');
      await tester.pageBack();
      await settle(tester);
      expect(find.text('terminal h1'), findsNothing);
    });

    testWidgets('a terminal that is gone opens nothing', (tester) async {
      final models = await openTerminal(tester);
      await tester.pageBack();
      await settle(tester);
      expect(models.terminalOpener.open('gone'), isFalse);
      await tapNotification(tester, 'gone');
      expect(find.text('terminal h1'), findsNothing);
    });
  });

  group('text size', () {
    test('1 and 256 both stick; nothing clamps to 8 or 9', () async {
      final settings = await Settings.load(MemorySettingsStore());
      settings.setFontSize(1);
      expect(settings.fontSize, 1);
      settings.setFontSize(256);
      expect(settings.fontSize, 256);
      settings.setFontSize(0.2);
      expect(settings.fontSize, Settings.minFontSize);
      settings.setFontSize(900);
      expect(settings.fontSize, Settings.maxFontSize);
      final saved = MemorySettingsStore({'fontSize': '1.0'});
      expect((await Settings.load(saved)).fontSize, 1);
    });

    test('the step crosses the whole range and stays inside it', () {
      var size = Settings.defaultFontSize;
      for (var i = 0; i < 100 && size < Settings.maxFontSize; i++) {
        size = Settings.steppedFontSize(size, larger: true);
      }
      expect(size, Settings.maxFontSize);
      expect(Settings.steppedFontSize(size, larger: true), size);
      for (var i = 0; i < 100 && size > Settings.minFontSize; i++) {
        size = Settings.steppedFontSize(size, larger: false);
      }
      expect(size, Settings.minFontSize);
      expect(Settings.steppedFontSize(8, larger: false), 7);
    });

    testWidgets('the view gets the one range and the size as set', (
      tester,
    ) async {
      final models = await openTerminal(tester);
      final view = terminalControllers['h1']!;
      models.settings.setFontSize(1);
      await settle(tester);
      expect(view.request.fontSize, 1);
      models.settings.setFontSize(Settings.maxFontSize);
      await settle(tester);
      expect(view.request.fontSize, 256);
    });
  });

  group('settings screens', () {
    testWidgets('the bell and volume keys are changed in terminal settings', (
      tester,
    ) async {
      final models = await openTerminal(tester);
      await openMenu(tester, 'Terminal settings');
      expect(find.text('Bell volume'), findsNothing);

      await tester.tap(find.widgetWithText(SwitchListTile, 'Sound'));
      await settle(tester);
      expect(models.terminalPrefs.bell.sound, isTrue);
      expect(find.text('Bell volume'), findsOneWidget);

      await tester.tap(find.widgetWithText(SwitchListTile, 'Vibrate'));
      await tester.tap(find.widgetWithText(SwitchListTile, 'Notification'));
      final volume = find.widgetWithText(
        SwitchListTile,
        'Volume keys change text size',
      );
      await tester.scrollUntilVisible(volume, 200);
      await settle(tester);
      await tester.tap(volume);
      await settle(tester);
      expect(models.terminalPrefs.bell.vibrate, isFalse);
      expect(models.terminalPrefs.bell.notify, isTrue);
      expect(models.terminalPrefs.volumeKeys, isFalse);
    });

    testWidgets('terminal settings pick the account\'s theme', (tester) async {
      final models = await openTerminal(tester);
      final core = models.core as FakeCore;
      await openMenu(tester, 'Terminal settings');
      expect(find.text('Account default: Automatic'), findsOneWidget);
      await tester.tap(find.text('Theme'));
      await settle(tester);
      await tester.tap(find.text('Dracula'));
      await settle(tester);
      expect(core.calls, contains('terminal.setTheme dracula'));
      expect(models.terminalPrefs.themeId, 'dracula');
      expect(find.text('Account default: Dracula'), findsOneWidget);
      expect(find.text('Use account default'), findsNothing);

      // A theme of this phone's own is said there, with the way back.
      models.terminalPrefs.setOwnTheme('nord');
      await settle(tester);
      expect(find.text('This phone uses Nord'), findsOneWidget);
      await tester.tap(find.text('Use account default'));
      await settle(tester);
      expect(models.terminalPrefs.themeId, 'dracula');
    });

    testWidgets(
      'a theme picked in the terminal is this phone\'s until it is used everywhere',
      (tester) async {
        final models = await openTerminal(tester);
        final core = models.core as FakeCore;
        final prefs = models.terminalPrefs;
        await openMenu(tester, 'Theme');
        await tester.tap(find.text('Paperboat Dark'));
        await settle(tester);
        expect(prefs.ownTheme, 'paperboat-dark');
        expect(core.accountTheme, 'automatic');
        await tester.tap(find.text('Use account default'));
        await settle(tester);
        expect(prefs.ownTheme, isNull);

        await tester.tap(find.text('Paperboat Dark'));
        await settle(tester);
        await tester.tap(find.text('Use everywhere'));
        await settle(tester);
        expect(core.accountTheme, 'paperboat-dark');
        expect(prefs.ownTheme, isNull);
        expect(prefs.themeId, 'paperboat-dark');
      },
    );

    testWidgets('a theme changed in the console shows here at once', (
      tester,
    ) async {
      final models = await openTerminal(tester);
      final core = models.core as FakeCore..accountTheme = 'nord';
      core.emit(const DataChangedEvent({'preferences'}));
      await settle(tester);
      expect(models.terminalPrefs.themeId, 'nord');
    });

    testWidgets('the theme list opens at full height on the chosen theme', (
      tester,
    ) async {
      final models = await openTerminal(tester);
      models.terminalPrefs.setAccountTheme(
        'solarized-light',
      ); // far down the list
      await openMenu(tester, 'Terminal settings');
      await tester.tap(find.text('Theme'));
      await settle(tester);
      final screen =
          tester.view.physicalSize.height / tester.view.devicePixelRatio;
      expect(find.byType(DraggableScrollableSheet), findsNothing);
      final sheet = find.byType(BottomSheet);
      // Taller than the screen: fills up to the top safe area, with the title and chosen theme in view.
      expect(tester.getSize(sheet).height / screen, greaterThan(0.85));
      expect(tester.getTopLeft(sheet).dy, greaterThanOrEqualTo(0));
      expect(
        find.descendant(of: sheet, matching: find.text('Theme')),
        findsOneWidget,
      );
      final row = find.descendant(
        of: sheet,
        matching: find.text('Solarized Light'),
      );
      expect(row, findsOneWidget);
      expect(
        tester.getRect(row).bottom,
        lessThanOrEqualTo(tester.getRect(sheet).bottom),
      );
      // Dragging down on the title closes the sheet.
      await tester.drag(
        find.descendant(of: sheet, matching: find.text('Theme')),
        const Offset(0, 700),
      );
      await settle(tester);
      expect(sheet, findsNothing);
    });

    testWidgets('the key height is a slider in terminal settings', (
      tester,
    ) async {
      final models = await openTerminal(tester);
      await openMenu(tester, 'Terminal settings');
      await tester.scrollUntilVisible(find.text('Key height'), 200);
      await tester.ensureVisible(find.byType(Slider).last);
      await settle(tester);
      await tester.drag(find.byType(Slider).last, const Offset(400, 0));
      await settle(tester);
      expect(models.terminalPrefs.keyScale, TerminalPrefs.maxKeyScale);
    });

    testWidgets('keys are removed, added, made and restored', (tester) async {
      final models = await openTerminal(tester);
      final prefs = models.terminalPrefs;
      await openMenu(tester, 'Terminal settings');
      await tester.scrollUntilVisible(find.text('Extra keys'), 200);
      await tester.tap(find.text('Extra keys'));
      await settle(tester);

      await tester.tap(find.byTooltip('Remove Tab'));
      await settle(tester);
      expect(ids(prefs), isNot(contains('tab')));
      expect(find.byTooltip('Remove Tab'), findsNothing);

      await tester.tap(find.text('Add a key'));
      await settle(tester);
      await tester.tap(find.widgetWithText(ActionChip, 'Ins'));
      await settle(tester);
      expect(ids(prefs).last, 'insert');

      await tester.tap(find.text('Add a key'));
      await settle(tester);
      await tester.tap(find.text('Your own key'));
      await settle(tester);
      await tester.enterText(
        find.widgetWithText(TextField, 'Name on the key'),
        'gs',
      );
      await tester.enterText(
        find.widgetWithText(TextField, 'Types'),
        'git status',
      );
      await tester.pump(); // Save is enabled by the rebuild the typing caused
      await tester.tap(find.text('Press Enter after'));
      await tester.tap(find.text('Save'));
      await settle(tester);
      final own = prefs.extraKeys.last;
      expect([own.custom, own.label, own.typed], [true, 'gs', 'git status\r']);

      await tester.tap(find.text('Add a key'));
      await settle(tester);
      await tester.tap(find.widgetWithText(ListTile, 'New row').last);
      await settle(tester);
      // The break waits at the end until a key follows it (an empty row is not shown).
      expect(prefs.extraKeys.last.isRowBreak, isTrue);
      expect(extraKeyRows(prefs.extraKeys).length, 2);

      await tester.tap(find.byTooltip('Restore the default keys'));
      await settle(tester);
      expect(prefs.extraKeysAreDefault, isTrue);
    });
  });
}
