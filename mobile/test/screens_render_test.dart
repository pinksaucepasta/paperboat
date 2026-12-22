@Tags(['render'])
library;

import 'dart:convert';
import 'dart:io';
import 'dart:ui' as ui;

import 'package:flutter/foundation.dart';
import 'package:flutter/rendering.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';
import 'package:paperboat/app.dart';
import 'package:paperboat/core/events.dart';
import 'package:paperboat/core/models.dart';
import 'package:paperboat/state/app_models.dart';
import 'package:paperboat/state/settings.dart';
import 'package:paperboat/theme/app_theme.dart';

import 'app_icon_preview.dart';
import 'fake_core.dart';
import 'harness.dart' show placeholderTerminal, reach, settle;
import 'motion_strips.dart';
import 'screens_flow.dart';
import 'sizes_flow.dart';

/// Renders every redesigned screen to a PNG in light and dark, on the fake core, at a phone's size, with the app's own
/// fonts: a design round in minutes, without gomobile, the APK or an emulator. CI uploads `build/screens`
/// (`SCREENS_DIR` moves it). The emulator run (integration_test/screens_test.dart) is the final check on the APK.
const _phone = Size(412, 915);
const _ratio = 2.625;

/// `flutter test` draws every glyph as a block until fonts are loaded: the manifest's (the app's Figtree and
/// JetBrains Mono, the icons) and Roboto from the Flutter SDK, which Android's system font stands in for.
Future<void> loadFonts() async {
  final manifest = jsonDecode(
    await rootBundle.loadString('FontManifest.json'),
  ) as List<dynamic>;
  for (final entry in manifest) {
    final loader = FontLoader(entry['family'] as String);
    for (final font in entry['fonts'] as List<dynamic>) {
      loader.addFont(rootBundle.load(font['asset'] as String));
    }
    await loader.load();
  }
  final root = Platform.environment['FLUTTER_ROOT'];
  final family = buildTheme(brandScheme(Brightness.light))
      .textTheme
      .bodyMedium
      ?.fontFamily;
  if (root == null) {
    debugPrint('FLUTTER_ROOT is not set: text renders in the test font.');
    return;
  }
  // The theme asks for [family] (Roboto unless the typography names another); register Roboto under both.
  for (final name in {'Roboto', ?family}) {
    final loader = FontLoader(name);
    for (final file in ['Regular', 'Medium', 'Bold']) {
      final path = '$root/bin/cache/artifacts/material_fonts/Roboto-$file.ttf';
      if (File(path).existsSync()) {
        loader.addFont(
          Future.value(ByteData.sublistView(File(path).readAsBytesSync())),
        );
      }
    }
    await loader.load();
  }
}

final out = Directory(Platform.environment['SCREENS_DIR'] ?? 'build/screens')
  ..createSync(recursive: true);

/// Writes what [key]'s boundary shows to `<name>.png`.
Future<void> save(WidgetTester tester, GlobalKey key, String name) async {
  final boundary =
      key.currentContext!.findRenderObject()! as RenderRepaintBoundary;
  final bytes = await tester.runAsync(() async {
    final image = await boundary.toImage(pixelRatio: _ratio);
    final data = await image.toByteData(format: ui.ImageByteFormat.png);
    return data!.buffer.asUint8List();
  });
  File('${out.path}/$name.png').writeAsBytesSync(bytes!);
  // The shapes that cast a shadow, and the binding's focus and shadow switches, for the two renders that showed a ring.
  if (name.startsWith('09-machine-menu') ||
      name.startsWith('13-details-terminals')) {
    final tree = tester.binding.renderViews.first.toStringDeep();
    final physical = tree
        .split('\n')
        .where((l) => l.contains('Physical'))
        .join('\n');
    File('${out.path}/diag-$name.txt').writeAsStringSync(
      'highlightMode: ${FocusManager.instance.highlightMode}\n'
      'debugDisableShadows: $debugDisableShadows\n$physical\n',
    );
  }
}

/// The Usage screen's states on a small phone (360x800 with Android's bars). At normal text the whole of it is on
/// screen: nothing to scroll.
Future<void> usageShots(WidgetTester tester, String mode) async {
  const size = Size(360, 800);
  tester.view.physicalSize = size * _ratio;
  tester.view.devicePixelRatio = _ratio;
  const bars = FakeViewPadding(top: 24 * _ratio, bottom: 24 * _ratio);
  tester.view.padding = bars;
  tester.view.viewPadding = bars;
  addTearDown(tester.view.reset);
  addTearDown(tester.platformDispatcher.clearAllTestValues);
  debugDisableShadows = false;
  addTearDown(() => debugDisableShadows = true);
  final states = <(String, FakeCore, double)>[
    ('normal', FakeCore()..usageSummary = usageFixture(), 1),
    ('used-up', FakeCore()..usageSummary = usageFixture(usedUp: true), 1),
    (
      'offline',
      FakeCore()
        ..keptUsageSummary = usageFixture()
        ..usageError = failure(
          'network',
          'Paperboat could not load your usage. Check the connection and try again.',
        ),
      1,
    ),
    ('own-edges', FakeCore()..usageSummary = usageFixture(ownEdges: true), 1),
    ('large-text', FakeCore()..usageSummary = usageFixture(), 2),
  ];
  for (final (name, core, scale) in states) {
    tester.platformDispatcher.textScaleFactorTestValue = scale;
    core.onMachines = () async => MachineList([nas, laptop, desk, pi]);
    final key = GlobalKey();
    final models = AppModels(
      core: core,
      settings: await Settings.load(
        MemorySettingsStore({
          'themeMode': mode,
          'dynamicColor': 'off',
          'vpnExplained': 'yes',
        }),
      ),
      serverUrl: 'https://server.example.test',
      terminalView: placeholderTerminal,
    );
    await tester.pumpWidget(
      RepaintBoundary(
        key: key,
        child: PaperboatApp(key: UniqueKey(), models: models),
      ),
    );
    await settle(tester);
    await tester.tap(find.byTooltip('Open navigation menu'));
    await settle(tester);
    final entry = find.descendant(
      of: find.byType(Drawer),
      matching: find.text('Usage'),
    );
    await reach(tester, entry, within: find.byType(Drawer));
    await tester.tap(entry);
    await settle(tester);
    if (name == 'offline') core.emit(const NetworkEvent(false));
    await settle(tester);
    await save(tester, key, 'usage-$name-$mode');
    expect(tester.takeException(), isNull, reason: name);
    if (name == 'normal' || name == 'used-up' || name == 'own-edges') {
      final page = tester.state<ScrollableState>(
        find.descendant(
          of: find.byType(RefreshIndicator),
          matching: find.byType(Scrollable),
        ),
      );
      expect(page.position.maxScrollExtent, 0, reason: '$name scrolls');
    }
  }
}

void main() {
  setUpAll(loadFonts);

  for (final mode in ['light', 'dark']) {
    testWidgets('the usage screen renders in $mode', (tester) async {
      await usageShots(tester, mode);
    });
  }

  for (final mode in ['light', 'dark']) {
    testWidgets('every screen renders in $mode', (tester) async {
      tester.view.physicalSize = _phone * _ratio;
      tester.view.devicePixelRatio = _ratio;
      addTearDown(tester.view.reset);
      final key = GlobalKey();
      final failures = await screensFlow(
        tester,
        mode: mode,
        wallpaper: false,
        wrap: (app) => RepaintBoundary(key: key, child: app),
        capture: (name) async => save(tester, key, '$name-$mode'),
      );
      expect(failures, isEmpty);
    }, timeout: const Timeout(Duration(minutes: 10)));
  }

  for (final (name, size, scale) in [
    ('small', const Size(320, 568), 1.0),
    ('large-text', _phone, 2.0),
    ('side', const Size(800, 360), 1.0),
    ('tablet', const Size(1280, 800), 1.0),
  ]) {
    testWidgets('the main screens render at size $name', (tester) async {
      tester.view.physicalSize = size * _ratio;
      tester.view.devicePixelRatio = _ratio;
      // The status bar and Android's three buttons, which the app draws under.
      const bars = FakeViewPadding(top: 24 * _ratio, bottom: 48 * _ratio);
      tester.view.padding = bars;
      tester.view.viewPadding = bars;
      tester.platformDispatcher.textScaleFactorTestValue = scale;
      addTearDown(tester.view.reset);
      addTearDown(tester.platformDispatcher.clearAllTestValues);
      final key = GlobalKey();
      final failures = await sizesFlow(
        tester,
        wrap: (app) => RepaintBoundary(key: key, child: app),
        capture: (screen) => save(tester, key, 's-$name-$screen'),
      );
      expect(failures, isEmpty);
    }, timeout: const Timeout(Duration(minutes: 10)));
  }

  for (final mode in ['light', 'dark']) {
    testWidgets('the motion strips render in $mode', (tester) async {
      tester.view.physicalSize = _phone * _ratio;
      tester.view.devicePixelRatio = _ratio;
      addTearDown(tester.view.reset);
      await motionStrips(Strips(tester, GlobalKey(), mode, out, 0.8));
    }, timeout: const Timeout(Duration(minutes: 10)));
  }

  for (final mode in ['light', 'dark']) {
    testWidgets('the app icon renders in $mode', (tester) async {
      tester.view.physicalSize = _phone * _ratio;
      tester.view.devicePixelRatio = _ratio;
      addTearDown(tester.view.reset);
      final key = GlobalKey();
      final scheme = brandScheme(
        mode == 'dark' ? Brightness.dark : Brightness.light,
      );
      await tester.pumpWidget(
        RepaintBoundary(
          key: key,
          child: MaterialApp(
            theme: buildTheme(scheme),
            debugShowCheckedModeBanner: false,
            home: const IconSheet(),
          ),
        ),
      );
      await tester.pump();
      await save(tester, key, '30-app-icon-$mode');
    });
  }
}
