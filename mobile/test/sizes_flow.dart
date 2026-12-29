import 'dart:async';

import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';
import 'package:paperboat/app.dart';
import 'package:paperboat/core/events.dart';
import 'package:paperboat/core/models.dart';
import 'package:paperboat/state/app_models.dart';
import 'package:paperboat/state/settings.dart';

import 'fake_core.dart';
import 'harness.dart' show machineNamed, placeholderTerminal, reach;

const _long = 'build-server-in-the-basement-of-the-old-office';

/// The main screens with hard content (many machines, long names) at whatever size the caller set. Returns the layout
/// errors and the steps that broke.
Future<List<String>> sizesFlow(
  WidgetTester tester, {
  required Widget Function(Widget app) wrap,
  required Future<void> Function(String screen) capture,
}) async {
  final failures = <String>[];
  Future<void> settle() async {
    for (var i = 0; i < 8; i++) {
      await tester.pump(const Duration(milliseconds: 100));
    }
  }

  Future<void> boot(FakeCore core) async {
    debugDisableShadows = false;
    addTearDown(() => debugDisableShadows = true);
    final models = AppModels(
      core: core,
      settings: await Settings.load(
        MemorySettingsStore({'themeMode': 'light', 'vpnExplained': 'yes'}),
      ),
      serverUrl: 'https://server.example.test',
      terminalView: placeholderTerminal,
    );
    await tester.pumpWidget(
      wrap(PaperboatApp(key: UniqueKey(), models: models)),
    );
    await settle();
  }

  Future<void> shot(String name) async {
    await settle();
    await tester.runAsync(
      () => Future<void>.delayed(const Duration(milliseconds: 30)),
    );
    await tester.pump();
    final error = tester.takeException();
    if (error != null) failures.add('$name: $error');
    await capture(name);
  }

  Future<void> tap(Finder finder) async {
    await reach(tester, finder);
    await tester.tap(finder.first);
    await settle();
  }

  FakeCore home() => FakeCore()
    ..onAboutInfo = (() async => const AboutInfo(commit: longCommit))
    ..fingerprint = List.filled(32, 'A7').join(':')
    ..onMachines = () async {
      return MachineList([
        nas,
        const Machine(
          id: 'long',
          alias: _long,
          online: true,
          platform: 'linux',
          dnsName: '$_long.example.test',
          address: '100.127.0.9',
          terminalBlocked: Blocked.notAllowed,
        ),
        laptop,
        for (var i = 0; i < 40; i++)
          Machine(
            id: 'm-$i',
            alias: 'host-$i',
            ownerAccount: i > 30 ? 'a2' : 'a1',
          ),
      ]);
    }
    ..terminals = [
      for (var i = 0; i < 12; i++)
        TerminalRow(
          id: 's$i',
          name: i == 0 ? '$_long-shell' : 'session-$i',
          machineId: 'm1',
          machine: 'nas',
          state: i.isEven ? 'attached' : 'detached',
          folder: '/home/ada/projects/a/rather/deep/folder/$i',
          lastActiveAt: DateTime.now().subtract(Duration(minutes: i)),
        ),
    ]
    ..tunnels = [
      TunnelLink(
        id: 'p1',
        name: '',
        url: 'https://3000-$_long.tunnel.example.test',
        target: 'localhost:3000',
        state: 'active',
        status: 'origin_unreachable',
        access: 'peopleWebhooks',
        machineId: 'm1',
        endsAt: DateTime.now().add(const Duration(hours: 3, minutes: 5)),
      ),
    ]
    ..onInbox = () async =>
        InboxList([InboxFile(id: 'f1', name: '$_long.tar.gz', size: 1536000)]);

  Future<void> step(Future<void> Function() body) async {
    try {
      await body();
    } catch (e) {
      failures.add('$e');
    }
  }

  final pinned =
      tester.view.physicalSize.width / tester.view.devicePixelRatio >= 840 &&
      tester.view.physicalSize.height / tester.view.devicePixelRatio >= 600;
  Future<void> goTo(String label) async {
    if (!pinned) await tap(find.byTooltip('Open navigation menu'));
    final item = find.descendant(
      of: find.byType(Drawer),
      matching: find.text(label),
    );
    await reach(tester, item, within: find.byType(Drawer));
    await tap(item);
  }

  await step(() async {
    await boot(
      FakeCore()
        ..state = const CoreState(signedIn: false, vpn: VpnState.off)
        ..onSignInWait = () => Completer<Account>().future,
    );
    await shot('01-sign-in');
    await tap(find.text('Sign in'));
    await shot('02-sign-in-code');
  });
  await step(() async {
    final core = home();
    await boot(core);
    await shot('03-home');
    if (!pinned) {
      await tap(find.byTooltip('Open navigation menu'));
      await shot('04-drawer');
      await tester.binding.handlePopRoute();
      await settle();
    }
    await goTo('Terminals');
    await shot('05-terminals');
    await goTo('Tunnels');
    await shot('06-tunnels');
    await goTo('Files');
    await shot('07-files');
    await tap(find.text('Send files'));
    await tap(find.text('Choose files'));
    await shot('08-choose-machine');
    await tester.binding.handlePopRoute();
    await settle();
    await goTo('Machines');
    await tap(machineNamed(_long));
    await shot('09-machine-blocked');
    await tap(find.byTooltip('Details'));
    await shot('10-machine-details');
  });
  await step(() async {
    final core = home();
    await boot(core);
    await tap(find.byTooltip('Actions for nas'));
    await tap(find.text('Open terminal'));
    core.emit(
      const TerminalEvent(
        handle: 'h1',
        phase: TerminalPhase.attached,
        path: ConnectionPath.wss,
      ),
    );
    await shot('11-terminal');
    core.emit(
      const TerminalEvent(
        handle: 'h1',
        phase: TerminalPhase.failed,
        message: 'The machine stopped answering.',
      ),
    );
    await shot('12-terminal-lost');
  });
  await step(() async {
    await boot(home());
    await tap(find.byTooltip('Account and settings'));
    await shot('13-settings');
    await tap(find.text('Browser HTTPS'));
    await shot('14-certificate');
    await tester.pageBack();
    await settle();
    await tap(find.text('About Paperboat'));
    await shot('15-about');
  });
  await step(() async {
    await boot(home()..onMachines = () async => MachineList([studio]));
    await tap(find.byTooltip('Actions for studio-workstation'));
    await tap(find.text('Details'));
    await shot('16-machine-info');
    await tester.drag(find.byType(ListView).last, const Offset(0, -900));
    await shot('16b-machine-info-end');
  });
  return failures;
}
