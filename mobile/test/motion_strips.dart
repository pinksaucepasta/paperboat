import 'dart:async';
import 'dart:io';
import 'dart:ui' as ui;

import 'package:flutter/rendering.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';
import 'package:paperboat/app.dart';
import 'package:paperboat/core/models.dart';
import 'package:paperboat/state/settings.dart';
import 'package:paperboat/state/app_models.dart';

import 'fake_core.dart';
import 'harness.dart' show FakeTerminalController, machineNamed;

/// Frame strips: the app is pumped at fixed times through each transition and loading state and the frames are laid
/// side by side in one PNG (`strip-<flow>-<mode>.png`, each frame labelled with its time in ms). Motion is judged
/// from these without an emulator: a hard cut shows as two frames with nothing between, a flash as one frame of
/// skeleton among rows, an overlap as two screens in one frame.
class Strips {
  Strips(this.tester, this.key, this.mode, this.dir, this.ratio);

  final WidgetTester tester;
  final GlobalKey key;
  final String mode;
  final Directory dir;
  final double ratio;

  Future<void> settle() async {
    for (var i = 0; i < 8; i++) {
      await tester.pump(const Duration(milliseconds: 100));
    }
    // Vector assets load on the real event loop: let them arrive before the frame is read.
    await tester.runAsync(
      () => Future<void>.delayed(const Duration(milliseconds: 30)),
    );
    await tester.pump();
  }

  Future<AppModels> boot(FakeCore core, {bool settleFirst = true}) async {
    // flutter_test paints every elevation shadow (the FAB's, the menu's) as a solid black block; a device draws them soft.
    // (the binding checks that the flag is back to its default, solid shadows, when the test ends)
    debugDisableShadows = false;
    addTearDown(() => debugDisableShadows = true);
    FocusManager.instance.highlightStrategy =
        FocusHighlightStrategy.alwaysTouch; // a phone is in touch mode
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
      terminalView: (context, request) {
        request.onCreated(FakeTerminalController()..request = request);
        return const SizedBox.expand();
      },
    );
    await tester.pumpWidget(
      RepaintBoundary(
        key: key,
        child: PaperboatApp(key: UniqueKey(), models: models),
      ),
    );
    if (settleFirst) await settle();
    return models;
  }

  Future<void> tap(Finder finder) async {
    await tester.ensureVisible(finder.first);
    await tester.tap(finder.first);
  }

  Future<void> tapAndSettle(Finder finder) async {
    await tap(finder);
    await settle();
  }

  /// Pumps to each time in [ms] (counted from now, in order) and lays the frames out in `strip-<name>-<mode>.png`.
  Future<void> strip(String name, List<int> ms) async {
    final boundary =
        key.currentContext!.findRenderObject()! as RenderRepaintBoundary;
    final frames = <ui.Image>[];
    var at = 0;
    for (final t in ms) {
      if (t > at) await tester.pump(Duration(milliseconds: t - at));
      at = t;
      frames.add(
        (await tester.runAsync(() => boundary.toImage(pixelRatio: ratio)))!,
      );
    }
    final bytes = await tester.runAsync(() async {
      const gap = 8.0;
      const label = 28.0;
      final w = frames.first.width.toDouble();
      final h = frames.first.height.toDouble();
      final recorder = ui.PictureRecorder();
      final canvas = Canvas(recorder);
      final width = frames.length * (w + gap) + gap;
      canvas.drawRect(
        Rect.fromLTWH(0, 0, width, h + label),
        Paint()..color = const Color(0xFF888888),
      );
      for (var i = 0; i < frames.length; i++) {
        final x = gap + i * (w + gap);
        canvas.drawImage(frames[i], Offset(x, label), Paint());
        final text = TextPainter(
          text: TextSpan(
            text: '${ms[i]} ms',
            style: const TextStyle(color: Color(0xFFFFFFFF), fontSize: 18),
          ),
          textDirection: TextDirection.ltr,
        )..layout();
        text.paint(canvas, Offset(x, 4));
      }
      final image = await recorder.endRecording().toImage(
        width.ceil(),
        (h + label).ceil(),
      );
      final data = await image.toByteData(format: ui.ImageByteFormat.png);
      return data!.buffer.asUint8List();
    });
    File('${dir.path}/strip-$name-$mode.png').writeAsBytesSync(bytes!);
  }
}

FakeCore _home() => FakeCore()
  ..terminals = [
    const TerminalRow(
      id: 'work',
      name: 'work',
      machineId: 'm1',
      machine: 'nas',
      state: 'running',
      folder: '/home/ada/projects',
    ),
    const TerminalRow(
      id: 'logs',
      name: 'logs',
      machineId: 'm1',
      machine: 'nas',
      state: 'running',
      folder: '/var/log',
    ),
  ];

/// The flows: a cold start, Home to a machine's terminal and to its page, the drawer and a tab switch, a sheet, and a list's first
/// load against its cached one.
Future<void> motionStrips(Strips s) async {
  // A cold start with the machines the device kept and a server that has not answered: the rows are there from the
  // first frames, with no skeleton; then the answer arrives and nothing moves.
  final slow = Completer<MachineList>();
  final cold = _home()
    ..kept = MachineList([nas, laptop])
    ..onMachines = () => slow.future;
  await s.boot(cold, settleFirst: false);
  await s.strip('cold-start-kept', [16, 100, 200, 350, 600]);
  slow.complete(MachineList([nas, laptop]));
  await s.strip('cold-start-answer', [16, 100, 200]);
  await s.settle();

  // Home -> the machine's page (a tap on the machine), then its New terminal.
  await s.boot(_home());
  await s.tap(machineNamed('nas'));
  await s.strip('home-to-machine', [16, 60, 120, 200, 300, 400]);
  await s.settle();
  await s.tap(find.text('New terminal'));
  await s.strip('machine-to-terminal', [16, 60, 120, 200, 300, 400]);

  // The drawer opens, and a destination is chosen: the page behind it changes while the drawer closes.
  await s.boot(_home());
  await s.tap(find.byTooltip('Open navigation menu'));
  await s.strip('drawer-open', [16, 60, 120, 200, 300]);
  await s.settle();
  await s.tap(
    find.descendant(of: find.byType(Drawer), matching: find.text('Terminals')),
  );
  await s.strip('tab-switch-terminals', [16, 80, 150, 250, 350, 450]);

  // A sheet: the terminal theme list.
  await s.boot(_home());
  await s.tapAndSettle(find.byTooltip('Account and settings'));
  await s.tapAndSettle(find.text('Terminal settings'));
  await s.tap(find.text('Theme'));
  await s.strip('sheet-theme', [16, 80, 160, 250, 350]);

  // A list's first load: nothing for 300 ms, then a skeleton fades in, then the rows cross-fade over it.
  final core = _home()..listGate = Completer<void>();
  await s.boot(core);
  await s.goTo('Terminals');
  await s.strip('list-first-load', [16, 150, 290, 340, 420, 500]);
  core.listGate!.complete();
  await s.strip('list-first-load-arrives', [16, 60, 120, 200, 300]);
  await s.settle();

  // The same list again: the rows it showed stay while it reads behind them, with no skeleton in any frame.
  core.listGate = Completer<void>();
  await s.goTo('Machines');
  await s.settle();
  await s.goTo('Terminals');
  await s.strip('list-cached-load', [16, 150, 290, 340, 420, 500]);
  core.listGate!.complete();
  await s.settle();
}

extension on Strips {
  /// Opens the drawer and taps [label]; the page change itself is left running for the strip.
  Future<void> goTo(String label) async {
    await tapAndSettle(find.byTooltip('Open navigation menu'));
    await tap(
      find.descendant(of: find.byType(Drawer), matching: find.text(label)),
    );
  }
}
