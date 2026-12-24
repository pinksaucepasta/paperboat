import 'dart:math';

import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:paperboat/app.dart';
import 'package:paperboat/state/app_models.dart';
import 'package:paperboat/state/settings.dart';
import 'package:paperboat/ui/machine_row.dart';
import 'package:paperboat/ui/terminal/terminal_themes.dart';
import 'package:paperboat/ui/terminal/terminal_search.dart';
import 'package:paperboat/ui/terminal/terminal_view.dart';
import 'package:paperboat/widgets/copy.dart';
import 'package:paperboat/widgets/status_dot.dart';

import 'fake_core.dart';

/// Stands in for the native terminal: shows the handle and records the controller.
class FakeTerminalController implements TerminalSurfaceController {
  final calls = <String>[];
  late TerminalViewRequest request;

  /// What the view finds on the screen: the web links.
  List<String> linkList = [];

  @override
  Future<bool> copy() async {
    calls.add('copy');
    return true;
  }

  @override
  Future<void> paste() async => calls.add('paste');

  @override
  Future<void> selectAll() async => calls.add('selectAll');

  @override
  Future<void> focus() async => calls.add('focus');

  @override
  Future<void> setFontSize(double size) async => calls.add('size $size');

  @override
  Future<void> setTheme(TerminalTheme theme) async =>
      calls.add('theme ${theme.id}');

  @override
  Future<void> sendKey(String key) async => calls.add('key $key');

  @override
  Future<void> sendText(String text) async => calls.add('text $text');

  @override
  Future<void> submit(String text, {required bool enter}) async =>
      calls.add('submit $text${enter ? ' enter' : ''}');

  @override
  Future<TerminalMatches> search(String text, int step) async {
    calls.add('search $text $step');
    return text == 'gone' ? (total: 0, index: -1) : (total: 3, index: 0);
  }

  @override
  Future<List<String>> links() async {
    calls.add('links');
    return linkList;
  }

  @override
  Future<void> openLink(String url) async => calls.add('open $url');

  @override
  Future<void> setModifiers({
    required bool ctrl,
    required bool alt,
    bool ctrlLock = false,
    bool altLock = false,
  }) async => calls.add(
    'modifiers $ctrl $alt${ctrlLock ? ' lock ctrl' : ''}${altLock ? ' lock alt' : ''}',
  );
}

/// One controller per terminal handle, as the native view has one per terminal.
final terminalControllers = <String, FakeTerminalController>{};

Widget placeholderTerminal(BuildContext context, TerminalViewRequest request) {
  final controller = terminalControllers.putIfAbsent(
    request.handle,
    FakeTerminalController.new,
  )..request = request;
  request.onCreated(controller);
  return Center(child: Text('terminal ${request.handle}'));
}

const phone = Size(360, 800);
const tablet = Size(800, 600);

/// Starts the app on [core], at [size], and lets the first frames run.
Future<AppModels> pumpApp(
  WidgetTester tester,
  FakeCore core, {
  Size size = phone,
  double textScale = 1.0,
  Map<String, String> stored = const {},
}) async {
  tester.view.physicalSize = size * 3;
  tester.view.devicePixelRatio = 3;
  tester.platformDispatcher.textScaleFactorTestValue = textScale;
  addTearDown(tester.view.reset);
  addTearDown(tester.platformDispatcher.clearAllTestValues);
  terminalControllers.clear();
  final models = AppModels(
    core: core,
    settings: await Settings.load(MemorySettingsStore(stored)),
    serverUrl: 'https://server.example.test',
    terminalView: placeholderTerminal,
  );
  await tester.pumpWidget(PaperboatApp(models: models));
  await settle(tester);
  return models;
}

/// Runs the frames an animation or a load needs. Never waits for endless spinners.
Future<void> settle(WidgetTester tester) async {
  for (var i = 0; i < 6; i++) {
    await tester.pump(const Duration(milliseconds: 100));
  }
}

/// Opens the navigation drawer and picks [label], as a person does to reach Files or the global lists.
Future<void> openDrawerTo(WidgetTester tester, String label) async {
  await tester.tap(find.byTooltip('Open navigation menu'));
  await settle(tester);
  await tester.tap(
    find.descendant(of: find.byType(Drawer), matching: find.text(label)),
  );
  await settle(tester);
}

/// [name] in the machine list: the cards of its open terminals above the list say it too.
Finder machineNamed(String name) =>
    find.descendant(of: find.byType(MachineRow), matching: find.text(name));

/// The row that shows [value] and copies it whole: on screen a long one is shortened in the middle.
/// A name whose dot says [state].
Finder dotSaying(String state) => find.byWidgetPredicate(
  (w) => w is DotName && w.state == state,
  description: 'a dot saying $state',
);

Finder copyRow(String value) => find.byWidgetPredicate(
  (w) => w is CopyRow && w.value == value,
  description: 'copy row of $value',
);

/// Scrolls until [finder] is on screen: on a short screen, or with large text, a lazy list has not built it yet.
Future<void> reach(WidgetTester tester, Finder finder, {Finder? within}) async {
  if (finder.evaluate().isEmpty) {
    final lists = within == null
        ? find.byType(Scrollable)
        : find.descendant(of: within, matching: find.byType(Scrollable));
    final list = tester
        .stateList<ScrollableState>(lists)
        .where((s) => s.position.axis == Axis.vertical)
        .last
        .position;
    for (var at = 0.0; finder.evaluate().isEmpty; at += 200) {
      if (at > list.maxScrollExtent + 200) break;
      list.jumpTo(min(at, list.maxScrollExtent));
      await tester.pump();
    }
  }
  await tester.ensureVisible(finder.first);
  await tester.pump();
}
