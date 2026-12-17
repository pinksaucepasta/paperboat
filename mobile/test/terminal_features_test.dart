import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';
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
    test('the default row is the one the app always had', () {
      expect(
        [for (final k in defaultExtraKeys) k.label],
        [
          'Esc',
          'Tab',
          'Ctrl',
          'Alt',
          '←',
          '↑',
          '↓',
          '→',
          '|',
          '~',
          '/',
          'Home',
          'End',
          'PgUp',
          'PgDn',
        ],
      );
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

    testWidgets('links on screen says so when there are none', (tester) async {
      await openTerminal(tester);
      await openMenu(tester, 'Links on screen');
      expect(find.textContaining('No web links'), findsOneWidget);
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
      await tester.tap(
        find.widgetWithText(SwitchListTile, 'Volume keys change text size'),
      );
      await settle(tester);
      expect(models.terminalPrefs.bell.vibrate, isFalse);
      expect(models.terminalPrefs.bell.notify, isTrue);
      expect(models.terminalPrefs.volumeKeys, isFalse);
    });

    testWidgets('keys are removed, added, made and restored', (tester) async {
      final models = await openTerminal(tester);
      final prefs = models.terminalPrefs;
      await openMenu(tester, 'Terminal settings');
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

      await tester.tap(find.byTooltip('Restore the default keys'));
      await settle(tester);
      expect(prefs.extraKeysAreDefault, isTrue);
    });
  });
}
