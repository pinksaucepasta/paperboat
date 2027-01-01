import 'dart:async';

import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';
import 'package:paperboat/app.dart';
import 'package:paperboat/core/events.dart';
import 'package:paperboat/core/files_models.dart';
import 'package:paperboat/core/models.dart';
import 'package:paperboat/state/app_models.dart';
import 'package:paperboat/ui/exit_node.dart';
import 'package:paperboat/ui/workspace_switcher.dart';
import 'package:paperboat/state/settings.dart';
import 'package:paperboat/ui/terminal/terminal_prefs.dart';
import 'package:paperboat/ui/terminal/terminal_themes.dart';
import 'package:paperboat/ui/terminal/terminal_view.dart';

import 'fake_core.dart';
import 'harness.dart' show FakeTerminalController, machineNamed, reach;

/// Every redesigned screen, in the order a person meets them, on the fake core. [capture] stores one picture; the same
/// flow feeds the emulator screenshots (integration_test/screens_test.dart) and the fast widget renders
/// (test/screens_render_test.dart). Returns what failed: one broken step does not cost the screens after it.
Future<List<String>> screensFlow(
  WidgetTester tester, {
  required String mode,
  required bool wallpaper,
  required Future<void> Function(String name) capture,
  Widget Function(Widget app) wrap = _same,
}) async {
  Future<void> settle() async {
    for (var i = 0; i < 8; i++) {
      await tester.pump(const Duration(milliseconds: 100));
    }
  }

  Future<AppModels> boot(
    FakeCore core, {
    Map<String, String> stored = const {},
  }) async {
    // A phone is in touch mode: no keyboard focus highlight (the tests default to traditional mode, which draws it).
    // flutter_test paints every elevation shadow (the FAB's, the menu's) as a solid black block; a device draws them soft.
    // (the binding checks that the flag is back to its default, solid shadows, when the test ends)
    debugDisableShadows = false;
    addTearDown(() => debugDisableShadows = true);
    FocusManager.instance.highlightStrategy =
        FocusHighlightStrategy.alwaysTouch;
    final store = MemorySettingsStore({
      'themeMode': mode,
      'dynamicColor': wallpaper ? 'on' : 'off',
      'vpnExplained': 'yes',
      ...stored,
    });
    final models = AppModels(
      core: core,
      settings: await Settings.load(store),
      terminalPrefs: await TerminalPrefs.load(store),
      serverUrl: 'https://server.example.test',
      terminalView: _blankTerminal,
    );
    await tester.pumpWidget(
      wrap(PaperboatApp(key: UniqueKey(), models: models)),
    );
    await settle();
    return models;
  }

  Future<void> shot(String name) async {
    await settle();
    // Vector assets load on the real event loop: let them arrive before the frame is read.
    await tester.runAsync(
      () => Future<void>.delayed(const Duration(milliseconds: 30)),
    );
    await tester.pump();
    await capture(name);
  }

  Future<void> tap(Finder finder) async {
    // Scrollable tab bars keep some tabs off screen until a swipe: bring the target into view first.
    await reach(tester, finder);
    await tester.tap(finder.first);
    await settle();
  }

  Future<void> openDrawer() => tap(find.byTooltip('Open navigation menu'));
  Future<void> goTo(String label) async {
    await openDrawer();
    await tap(
      find.descendant(of: find.byType(Drawer), matching: find.text(label)),
    );
  }

  FakeCore signedOut() =>
      FakeCore()..state = const CoreState(signedIn: false, vpn: VpnState.off);
  FakeCore home() {
    final core = FakeCore()
      ..onAboutInfo = (() async => const AboutInfo(
        commit: longCommit,
        privacyUrl: 'https://site.example.test/legal/privacy/',
      ))
      ..fingerprint = List.filled(32, 'A7').join(':');
    core.onMachines = () async =>
        MachineList([nas, laptop, desk, pi], localDomain: 'example.test');
    core.terminals = [
      TerminalRow(
        id: 'work',
        name: 'work',
        machineId: 'm1',
        machine: 'nas',
        state: 'attached',
        folder: '/home/ada/projects',
        running: 'vim notes.md',
        lastActiveAt: DateTime.now().subtract(const Duration(minutes: 4)),
      ),
      const TerminalRow(
        id: 'logs',
        name: 'logs',
        machineId: 'm1',
        machine: 'nas',
        state: 'detached',
        folder: '/var/log',
      ),
      const TerminalRow(
        id: 'claude',
        name: 'sail-otter',
        machineId: 'm1',
        machine: 'nas',
        state: 'detached',
        folder: '/home/ada/projects/api',
        title: 'Fix the sign-in test',
        running: 'claude',
        status: ProgramStatus(
          ProgramState.needsYou,
          'Allow running the tests?',
        ),
      ),
      const TerminalRow(
        id: 'codex',
        name: 'calm-heron',
        machineId: 'm2',
        machine: 'laptop',
        state: 'attached',
        folder: '/home/ada/app',
        running: 'codex',
        status: ProgramStatus(ProgramState.working),
      ),
      const TerminalRow(
        id: 'done',
        name: 'brave-finch',
        machineId: 'm1',
        machine: 'nas',
        state: 'detached',
        folder: '/home/ada/site',
        title: 'Upgrade every package of the site and run its checks',
        running: 'pi',
        status: ProgramStatus(ProgramState.done, 'Upgraded 12 packages'),
      ),
      const TerminalRow(
        id: 'failed',
        name: 'deploy',
        machineId: 'm1',
        machine: 'nas',
        state: 'detached',
        folder: '/home/ada/site',
        status: ProgramStatus(ProgramState.failed),
      ),
      TerminalRow(
        id: 'old',
        name: 'build',
        machineId: 'm2',
        machine: 'laptop',
        state: 'closed',
        folder: '/home/ada/app',
        lastActiveAt: DateTime.now().subtract(const Duration(days: 2)),
      ),
    ];
    core.tunnels = [
      const TunnelLink(
        id: 'p1',
        name: '',
        url: 'https://3000-nas.tunnel.example.test',
        target: 'localhost:3000',
        state: 'active',
        status: 'ready',
        machineId: 'm1',
        access: 'me',
      ),
      const TunnelLink(
        id: 't1',
        name: 'api',
        url: 'https://api.tunnel.example.test',
        state: 'active',
        status: 'ready',
      ),
      const TunnelLink(
        id: 't2',
        name: 'grafana',
        url: 'https://grafana.tunnel.example.test',
        state: 'paused',
        status: 'paused',
      ),
    ];
    return core;
  }

  late FakeCore core;

  // One broken step must not cost the screens after it: it is recorded and the next one runs.
  final failures = <String>[];
  Future<void> step(Future<void> Function() body) async {
    try {
      await body();
    } catch (e) {
      failures.add('$e');
    }
  }

  const vpnOn = VpnEvent(VpnState(VpnPhase.on, address: '100.127.0.1'));

  // Sign-in: start, the code, a different server, a failure.
  await step(() async {
    core = signedOut();
    await boot(core);
    await shot('02-sign-in');
    await tap(find.text('Use a different server'));
    await shot('03-sign-in-server');
    await tap(find.text('Cancel'));
  });

  await step(() async {
    core = signedOut()..onSignInWait = () => Completer<Account>().future;
    await boot(core);
    await tap(find.text('Sign in'));
    await shot('04-sign-in-code');
    await tap(find.text('Use another device'));
    await shot('04b-sign-in-other-device');
  });

  await step(() async {
    core = signedOut()
      ..onSignInWait = () async => throw failure(
        'expired',
        'The sign-in code expired before it was approved. Start again for a new code.',
      );
    await boot(core);
    await tap(find.text('Sign in'));
    await shot('05-sign-in-failed');

    // Home: the VPN switch, machines, the menu.
  });

  await step(() async {
    core = home();
    await boot(core);
    await shot('06-home');
    await tester.dragFrom(const Offset(80, 600), const Offset(200, 0));
    await shot('06d-home-after-swipe-right');
    if (find.byType(Drawer).evaluate().isNotEmpty) {
      await tester.tapAt(const Offset(350, 400));
      await settle();
    }
    await openDrawer();
    await shot('06b-home-drawer');
    await tester.tapAt(const Offset(350, 400)); // the scrim closes it
    await settle();
    await tester.enterText(find.byType(TextField), 'na');
    await settle();
    await shot('06c-home-search');
    await tester.enterText(find.byType(TextField), '');
    await settle();
    core.emit(vpnOn);
    await shot('07-home-vpn-on');
    // The exit node sheet: each machine's dot behind its name.
    core.exits = const ExitNodes([
      ExitNode(id: 'm1', alias: 'homelab', online: true),
      ExitNode(id: 'm2', alias: 'laptop'),
    ]);
    await tap(find.byType(ExitNodeRow));
    await shot('07b-exit-node');
    await tester.tapAt(const Offset(20, 20));
    await settle();
    core.emit(
      const VpnEvent(
        VpnState(
          VpnPhase.error,
          message:
              'Android did not allow the VPN. Turn it on again from Paperboat.',
        ),
      ),
    );
    await shot('08-home-vpn-error');
    core.emit(vpnOn);
    core.emit(
      MaintenanceEvent(
        on: true,
        text: 'We are moving the database. Nothing is lost.',
        expectedEnd: DateTime.now().add(const Duration(hours: 2)),
      ),
    );
    await shot('08b-home-maintenance');
    core.emit(const MaintenanceEvent(on: false));
    await settle();
    // The company sign-in of the team in use has run out, and its dialog.
    core
      ..workspaceItems = [personal, acme, globex]
      ..workspaceCurrent = globex.id
      ..emit(const DataChangedEvent({'workspaces'}));
    await shot('08c-home-company-sign-in');
    await tap(find.text('Sign in'));
    await shot('08d-company-sign-in-waiting');
    await tap(find.text('Cancel'));
    core
      ..workspaceCurrent = personal.id
      ..emit(const DataChangedEvent({'workspaces'}));
    await settle();
    await openDrawer();
    await tap(find.byType(WorkspaceTile));
    await shot('08e-workspaces');
    await tap(find.text('Globex'));
    await shot('08f-company-sign-in-asks');
    await tap(find.text('Cancel'));
    await tester.tapAt(const Offset(200, 40)); // the scrim closes the list
    await settle();
    await tester.tapAt(const Offset(350, 400));
    await settle();
    await tap(find.byTooltip('Actions for nas'));
    await shot('09-machine-menu');
    await tap(find.text('Details'));
    await shot('09a-machine-details');
    await tap(find.text('Change icon'));
    await shot('09b-machine-icon-picker');
    await tester.tapAt(const Offset(10, 10)); // the scrim closes it
    await settle();
    await tap(find.text('Rename'));
    await shot('09c-machine-rename');
    core.renameError = failure(
      'refused',
      'A machine named pi already exists. Choose another name.',
    );
    await tester.enterText(find.byType(TextField).last, 'pi');
    await tap(find.text('Save'));
    await shot('09d-machine-rename-taken');
    await tap(find.text('Cancel'));
  });

  await step(() async {
    core = home();
    await boot(core);
    await tap(find.byTooltip('Actions for nas'));
    await tap(find.text('Details'));
    await shot('10-details-vpn-off');
    await tap(find.text('Open in browser'));
    await shot('12-open-in-browser-vpn-off');
  });

  await step(() async {
    core = home();
    await boot(core);
    core.emit(vpnOn);
    await tap(find.byTooltip('Actions for nas'));
    await tap(find.text('Details'));
    await shot('11-details-open-in-browser');

    // Machine details, and why something is not available.
  });

  await step(() async {
    core = home()..onMachines = () async => const MachineList([]);
    await boot(core);
    await shot('06e-home-no-machines');
  });

  await step(() async {
    core = home();
    await boot(core);
    core.emit(vpnOn);
    await tap(find.byTooltip('Actions for Pixel 9'));
    await shot('09e-own-phone-menu');
    await tap(find.text('Details'));
    await shot('09f-own-phone-details');
  });

  await step(() async {
    core = home()..onMachines = () async => MachineList([studio]);
    await boot(core);
    await tap(find.byTooltip('Actions for studio-workstation'));
    await tap(find.text('Details'));
    await shot('13g-machine-info-long-values');
    await tester.drag(find.byType(ListView).last, const Offset(0, -900));
    await shot('13h-machine-info-long-values-end');
  });

  await step(() async {
    core = home();
    await boot(core);
    await tap(machineNamed('nas'));
    await shot('13-details-terminals');
    await tap(find.textContaining('Tunnels').first);
    await shot('13c-details-tunnels');
    await tap(find.byTooltip('Details'));
    await shot('13d-machine-info-addresses-vpn-off');
    core.emit(vpnOn);
    await shot('13f-machine-info-addresses-vpn-on');
    await tester.tapAt(const Offset(10, 10)); // the scrim closes it
    await settle();
    await tap(find.textContaining('Files').first);
    await shot('13e-details-files');
    await tester.pageBack();
    await settle();
    await tap(machineNamed('desk'));
    await shot('14-details-not-allowed');
    await tester.pageBack();
    await settle();
    await tap(machineNamed('pi'));
    await shot('15-details-not-set-up');
    await tap(find.textContaining('Tunnels').first);
    await shot('15b-details-tunnels-empty');
    await tester.pageBack();
    await settle();
    await tap(machineNamed('laptop'));
    await shot('16-details-offline');
  });

  await step(() async {
    core = signedOut();
    await boot(core);
    core.emit(const ServerLinkEvent('https://paperboat.example.test'));
    await shot('03b-sign-in-server-link');
  });

  // Server transfers and an installed certificate: their state is a dot behind the name.
  await step(() async {
    core = home()
      ..serverTransfers = [
        const ServerTransfer(
          id: 's1',
          files: [(name: 'big.iso', size: 4096)],
          destinationName: 'nas',
          committedBytes: 1024,
          totalBytes: 4096,
          state: ServerTransferState.sending,
        ),
        const ServerTransfer(
          id: 's2',
          files: [(name: 'photos.zip', size: 4096)],
          destinationName: 'nas',
          committedBytes: 1024,
          totalBytes: 4096,
          state: ServerTransferState.paused,
        ),
        const ServerTransfer(
          id: 's3',
          files: [(name: 'old.zip', size: 1)],
          totalBytes: 1,
          sourceName: 'laptop',
          destinationName: 'nas',
          state: ServerTransferState.failed,
        ),
      ];
    await boot(core);
    await goTo('Files');
    await shot('37-files-server-transfers');
  });
  await step(() async {
    core = home()..caInstalled = true;
    await boot(core);
    await tap(find.byTooltip('Account and settings'));
    await reach(tester, find.text('Browser HTTPS'));
    await shot('38-settings-certificate');
  });

  // A device's details in each state of Wake, once on a small phone, and the list with the machine offline.
  const card = '3c:5a:b4:12:9f:01';
  for (final (name, state, mac, named, online, open, width) in const [
    ('36d-services-device', '', card, true, true, true, null),
    ('36e-wake-checking', 'waiting', card, true, true, true, null),
    ('36f-wake-did-not', 'no_answer', card, true, true, true, null),
    ('36h-wake-unknown-card', '', '', true, true, true, null),
    ('36i-wake-only', '', card, false, true, true, null),
    ('36j-wake-360', '', card, true, true, true, 360.0),
    ('36g-services-offline', '', card, true, false, false, null),
  ]) {
    await step(() async {
      core = home()
        ..services = [
          PublishedService(
            id: 's1',
            name: 'desk-pc',
            target: '192.168.1.30',
            ports: '22,3389',
            host: named ? 'desk-pc.nas.example.test' : '',
            localAddress: '127.100.128.7',
            address: '100.127.128.7',
            mac: mac,
            wakeState: state,
          ),
          const PublishedService(
            id: 's2',
            name: 'printer',
            target: '192.168.1.20',
            ports: '80',
          ),
        ]
        ..onMachines = () async => MachineList([
          Machine.fromJson({
            'id': 'm1',
            'alias': 'nas',
            'online': online,
            'platform': 'linux',
            'deviceType': 'server',
            'canTerminal': true,
          }),
        ], localDomain: 'example.test');
      final phone = tester.view.physicalSize;
      if (width != null) {
        tester.view.physicalSize =
            Size(width, 800) * tester.view.devicePixelRatio;
      }
      await boot(core);
      await tap(machineNamed('nas'));
      await tap(find.textContaining('Services').first);
      if (open) {
        await tap(find.text('desk-pc'));
        // The sheet drags up, then scrolls to its actions, as a thumb does.
        await tester.drag(find.text('Name'), const Offset(0, -900));
        await settle();
      }
      await shot(name);
      tester.view.physicalSize = phone;
    });
  }

  // Usage, the whole page: a self-hosted server first, then Paperboat's own with what it can say.
  for (final (name, fixture) in [
    ('39a-usage-self-hosted', usageFixture(selfHosted: true, sparse: true)),
    (
      '39b-usage-self-hosted-own-nodes',
      usageFixture(selfHosted: true, ownNodes: true),
    ),
    ('39c-usage-managed', usageFixture()),
    ('39d-usage-managed-own-nodes', usageFixture(ownNodes: true)),
    ('39e-usage-slowed', usageFixture(usedUp: true)),
    ('39f-usage-empty', usageFixture(empty: true)),
  ]) {
    await step(() async {
      core = home()
        ..onUsage = ((period, machine) => machine == null
            ? fixture
            : usageFixture(
                selfHosted: fixture.noBilling,
                sparse: name == '39a-usage-self-hosted',
                machine: machine,
              ))
        ..features = fixture.noBilling ? {} : {'billing'};
      final phone = tester.view.physicalSize;
      tester.view.physicalSize = Size(412, 1400) * tester.view.devicePixelRatio;
      await boot(core);
      await goTo('Usage');
      await shot(name);
      if (name == '39a-usage-self-hosted') {
        await tap(find.text('nas'));
        await shot('39g-usage-machine');
      }
      tester.view.physicalSize = phone;
    });
  }

  // What a machine publishes, and a machine that publishes nothing.
  await step(() async {
    const mac = '3c:5a:b4:12:9f:01';
    core = home()
      ..services = const [
        PublishedService(
          id: 'a1',
          name: 'jellyfin',
          kind: 'port',
          ports: '8096',
          host: 'jellyfin.nas.example.test',
          address: '100.127.0.5:8096',
          localAddress: '127.100.0.5:8096',
        ),
        PublishedService(
          id: 's1',
          name: 'printer',
          target: '192.168.1.20',
          ports: '80',
          address: '100.127.128.5',
          host: 'printer.nas.example.test',
          mac: mac,
        ),
        PublishedService(
          id: 'n1',
          name: 'office',
          kind: 'subnet',
          target: '192.168.1.0/24',
          hostCount: 2,
          host: 'office.nas.example.test',
          noAccess: true,
        ),
        PublishedService(
          id: 'exit:m1',
          name: 'nas',
          kind: 'exit',
          command: 'pb exit use nas',
        ),
      ]
      ..onMachines = () async => MachineList([
        Machine.fromJson({
          'id': 'm1',
          'alias': 'nas',
          'online': true,
          'platform': 'linux',
          'deviceType': 'server',
          'canManage': true,
          'canTerminal': true,
        }),
        laptop,
      ], localDomain: 'example.test');
    await boot(core);
    await tap(machineNamed('nas'));
    await tap(find.textContaining('Services').first);
    await shot('36-services');
    await tester.pageBack();
    await settle();
    core.services = const [];
    await tap(machineNamed('laptop'));
    await tap(find.textContaining('Services').first);
    await shot('36b-services-empty');
  });

  await step(() async {
    core = home()
      ..listError = failure(
        'network',
        'Paperboat could not list your tunnels. Check the connection. Support reference: support_ab12.',
      );
    await boot(core);
    await tap(machineNamed('nas'));
    await tap(find.textContaining('Tunnels').first);
    await shot('16b-details-tunnels-error');
  });

  await step(() async {
    core = home()
      ..tunnels = [
        for (var i = 0; i < 120; i++)
          TunnelLink(
            id: 't$i',
            name: 'service-$i',
            url: 'https://service-$i.tunnel.example.test',
            state: i % 3 == 0 ? 'paused' : 'active',
            status: i % 3 == 0 ? 'paused' : 'ready',
          ),
      ];
    await boot(core);
    await tap(machineNamed('nas'));
    await tap(find.textContaining('Tunnels').first);
    await shot('16c-details-tunnels-many');
    await tester.enterText(find.byType(TextField), 'service-11');
    await tester.pump(const Duration(milliseconds: 400));
    await settle();
    await shot('16d-details-tunnels-search');
  });

  await step(() async {
    core = home()
      ..terminals = [
        for (var i = 0; i < 120; i++)
          TerminalRow(
            id: 's$i',
            name: 'session-$i',
            machineId: 'm1',
            machine: 'nas',
            state: 'detached',
            folder: '/home/ada/project-$i',
            lastActiveAt: DateTime.now().subtract(Duration(minutes: i)),
          ),
      ];
    await boot(core);
    await tap(machineNamed('nas'));
    await shot('16e-details-terminals-50');

    // Files.
  });

  await step(() async {
    core = home()
      ..otherPhones = [
        const Phone(id: 'p1', name: 'Pixel 9', online: true),
        Phone(
          id: 'p2',
          name: 'Galaxy Tab',
          lastSeenAt: DateTime.now().subtract(const Duration(hours: 2)),
        ),
      ]
      ..onInbox = () async => InboxList([
        InboxFile(
          id: 'f1',
          name: 'report.pdf',
          size: 1536000,
          receivedAt: DateTime.now().subtract(const Duration(minutes: 5)),
          folder: 'Downloads/Paperboat',
        ),
        InboxFile(
          id: 'f2',
          name: 'backup.tar.gz',
          size: 84000000,
          receivedAt: DateTime.now().subtract(const Duration(hours: 3)),
          folder: 'Downloads/Paperboat',
        ),
      ]);
    await boot(core);
    await goTo('Files');
    await shot('17-files');
    core.emit(
      const TransferEvent(
        Transfer(
          id: 't1',
          machineId: 'm1',
          name: 'photo.jpg',
          sent: 1024,
          size: 2048,
          phase: TransferPhase.sending,
        ),
      ),
    );
    await shot('18-files-sending');
    await tap(find.text('Send files'));
    await shot('19-files-choose-what');
    await tap(find.text('Choose files'));
    await shot('19-files-choose-machine');
    await tap(find.widgetWithText(FilterChip, 'home'));
    await shot('19-files-choose-tag-on');
    await tap(find.widgetWithText(FilterChip, 'home'));
    await tap(find.text('Add all 5'));
    await shot('19a-files-chosen');
    await tap(find.byTooltip('Remove nas'));
    await tap(find.byTooltip('Remove laptop'));
    await tap(find.byTooltip('Remove pi'));
    await tap(find.byTooltip('Remove Pixel 9'));
    await tap(find.text('Send to Galaxy Tab'));
    core.emit(
      const TransferEvent(
        Transfer(
          id: 't2',
          phoneId: 'p2',
          name: 'photo.jpg',
          sent: 2048,
          size: 2048,
          phase: TransferPhase.done,
          message: 'Waiting on nas. Open Paperboat on Galaxy Tab to receive; nas must be online then.',
        ),
      ),
    );
    await shot('19b-files-sent-to-phone');
  });

  // A folder received on this phone: in the Inbox, opened, and ticked in both.
  await step(() async {
    core = home()
      ..onInbox = (() async => InboxList([
        InboxFile(
          id: 'd1',
          name: 'project',
          isFolder: true,
          items: 2,
          receivedAt: DateTime.now().subtract(const Duration(minutes: 3)),
          fromMachine: 'nas',
          folder: 'Downloads/Paperboat',
        ),
        InboxFile(
          id: 'f1',
          name: 'report.pdf',
          size: 1536000,
          receivedAt: DateTime.now().subtract(const Duration(hours: 1)),
          folder: 'Downloads/Paperboat',
        ),
      ]))
      ..receivedFolders = {
        'd1': const [
          InboxFile(id: 'd2', name: 'src', isFolder: true, items: 4),
          InboxFile(id: 'f2', name: 'readme.md', size: 4300),
        ],
      };
    await boot(core);
    await goTo('Files');
    await shot('17b-files-received-folder');
    await tap(find.text('project'));
    await shot('17c-received-folder');
    await tester.longPress(find.text('src'));
    await settle();
    await tap(find.text('readme.md'));
    await shot('17d-received-folder-selected');
    await tap(find.byTooltip('Clear selection'));
    await tester.pageBack();
    await settle();
    await tester.longPress(find.text('project'));
    await settle();
    await tap(find.text('report.pdf'));
    await shot('17e-files-received-selected');
  });

  // Many machines and tags: the tags leave the list its room.
  await step(() async {
    const tags = [
      'backup', 'build', 'ci', 'db', 'edge', 'gpu', //
      'home', 'office', 'prod', 'staging', 'test', 'web',
    ];
    core = home()
      ..onMachines = () async => MachineList([
        for (var i = 0; i < 40; i++)
          Machine(
            id: 'many$i',
            alias: '${tags[i % 12]}-${i ~/ 12 + 1}',
            online: i % 5 != 4,
            platform: 'linux',
            deviceType: 'server',
            canReceiveFiles: i % 5 != 4,
            canReceiveLater: i % 5 == 4,
            lastSeenAt: DateTime.now().subtract(Duration(hours: i + 1)),
            tags: ['tag:${tags[i % 12]}', 'tag:${tags[(i + 5) % 12]}'],
          ),
      ]);
    await boot(core);
    await goTo('Files');
    await tap(find.text('Send files'));
    await tap(find.text('Choose files'));
    await shot('19d-files-choose-of-40');
    await tap(find.widgetWithText(FilterChip, 'backup'));
    await tap(find.textContaining('Add all'));
    await shot('19d-files-chosen-of-40');
  });

  await step(() async {
    core = home()
      ..onInbox = () async => InboxList(
        [
          InboxFile(
            id: 'report.pdf',
            name: 'report.pdf',
            size: 1536000,
            receivedAt: DateTime.now().subtract(const Duration(minutes: 5)),
          ),
        ],
        unsaved: (
          count: 1,
          message: 'Paperboat can no longer write to the folder chosen for received files. Choose a folder again.',
          fix: 'folder',
        ),
      );
    await boot(core);
    await goTo('Files');
    await shot('19c-files-not-saved');
  });

  await step(() async {
    core = FakeCore()..onMachines = () async => MachineList([laptop, desk, pi]);
    await boot(core);
    await goTo('Files');
    await shot('20-files-cannot-receive');

    // Settings and the certificate.
  });

  await step(() async {
    core = home();
    await boot(core);
    core.emit(vpnOn);
    await tap(find.byTooltip('Account and settings'));
    await shot('21-settings');
    await tester.drag(find.byType(ListView).first, const Offset(0, -700));
    await shot('22-settings-bottom');
    await tester.drag(find.byType(ListView).first, const Offset(0, 700));
    await tap(find.text('Browser HTTPS'));
    await shot('23-certificate-not-installed');
    await tap(find.text('Save certificate'));
    await shot('23b-certificate-saved');
  });

  // Help: permissions, report a problem, About.
  await step(() async {
    core = home()
      ..systemPermissions = const SystemPermissions(
        notifications: false,
        batteryUnrestricted: false,
      );
    await boot(core);
    await tap(find.byTooltip('Account and settings'));
    await tester.drag(find.byType(ListView).first, const Offset(0, -900));
    await shot('h1-settings-help');
    await tap(find.text('Permissions'));
    await shot('h2-permissions');
    await tester.pageBack();
    await settle();
    await tap(find.text('Report a problem'));
    await shot('h3-report-problem');
    await tap(find.text('Send report'));
    await shot('h4-report-sent');
    await tester.pageBack();
    await settle();
    await tap(find.text('About Paperboat'));
    await shot('h5-about');
  });

  await step(() async {
    core = home()..caInstalled = true;
    await boot(core);
    await tap(find.byTooltip('Account and settings'));
    await tap(find.text('Browser HTTPS'));
    await shot('24-certificate-installed');

    // The console's global pages, and the new terminal.
  });

  await step(() async {
    core = home();
    await boot(core);
    await goTo('Terminals');
    await shot('25-terminals');
    await tap(find.text('New terminal'));
    await shot('25c-terminals-choose-machine');
    await tester.tapAt(const Offset(10, 10)); // the scrim closes it
    await settle();
    await tap(find.widgetWithText(ChoiceChip, 'Closed'));
    await shot('25b-terminals-closed');
    await goTo('Tunnels');
    await shot('27-tunnels');
  });

  await step(() async {
    core = home()
      ..terminals = [
        for (var i = 0; i < 120; i++)
          TerminalRow(
            id: 's$i',
            name: 'session-$i',
            machineId: 'm1',
            machine: 'nas',
            state: 'detached',
            folder: '/home/ada/project-$i',
          ),
      ];
    await boot(core);
    await goTo('Terminals');
    await shot('28-terminals-many');
  });

  await step(() async {
    core = home();
    await boot(core);
    await tap(machineNamed('nas'));
    await tap(find.text('New terminal'));
    await shot('29-new-terminal');
    void phase(TerminalPhase phase, [String? message]) =>
        core.emit(TerminalEvent(handle: 'h1', phase: phase, message: message));
    phase(TerminalPhase.attached);
    void shows(TerminalDetails details) =>
        core.emit(TerminalDetailsEvent('h1', details));
    shows(
      const TerminalDetails(
        title: 'Fix the sign-in test of the console',
        running: 'claude',
        status: ProgramStatus(ProgramState.needsYou, 'Run the tests?'),
      ),
    );
    await shot('29a-terminal-needs-you');
    shows(const TerminalDetails());
    await tap(find.byTooltip('More'));
    await shot('29b-terminal-menu');
    await tap(find.text('Search'));
    await tester.enterText(find.byType(TextField), 'error');
    await shot('29b2-terminal-search');
    await tap(find.byTooltip('Close search'));
    await tap(find.byTooltip('More'));
    await tap(find.text('Close terminal'));
    await shot('29c-terminal-close');
    await tap(find.text('Cancel'));
    phase(TerminalPhase.reconnecting, 'timeout');
    await shot('29d-terminal-reconnecting');
    phase(TerminalPhase.failed, 'The machine stopped answering.');
    await shot('29e-terminal-lost');
  });

  // The app-polish batch: Private DNS, the account sheet, the terminal theme, a remote file's share link.
  await step(() async {
    core = home();
    await boot(core);
    core.emit(
      const VpnEvent(VpnState(VpnPhase.off, privateDns: 'dns.example.test')),
    );
    await shot('30-private-dns-notice');
  });

  await step(() async {
    core = home()
      ..savedAccounts = [
        const SavedAccount(
          id: 'slot-ada',
          email: 'ada@example.test',
          displayName: 'Ada',
          current: true,
        ),
        const SavedAccount(id: 'slot-grace', email: 'grace@example.test'),
      ];
    await boot(core);
    await tap(find.byTooltip('Account and settings'));
    await tap(find.text('ada@example.test').first);
    await shot('31-settings-account-sheet');
  });

  await step(() async {
    core = home();
    await boot(core);
    await tap(find.byTooltip('Account and settings'));
    await tap(find.text('Terminal settings'));
    await shot('32-terminal-settings-theme');
    await tap(find.text('Theme'));
    await shot('32b-terminal-theme-picker');
  });

  // The list opens on the theme in use, far down: Solarized Light.
  await step(() async {
    core = home();
    core.accountTheme = 'solarized-light';
    await boot(core);
    await tap(find.byTooltip('Account and settings'));
    await tap(find.text('Terminal settings'));
    await tap(find.text('Theme'));
    await shot('32c-terminal-theme-picker-selected-visible');
  });

  // A terminal's own theme menu, after a pick for this phone, and what the settings then say.
  await step(() async {
    core = home();
    await boot(core);
    await tap(machineNamed('nas'));
    await tap(find.text('New terminal'));
    core.emit(const TerminalEvent(handle: 'h1', phase: TerminalPhase.attached));
    await tap(find.byTooltip('More'));
    await tap(find.text('Theme'));
    await tap(find.text('Paperboat Dark'));
    await shot('32d-terminal-theme-this-phone');
    Navigator.of(tester.element(find.byType(BottomSheet))).pop();
    await settle();
    await tap(find.byTooltip('More'));
    await tap(find.text('Terminal settings'));
    await shot('32e-terminal-settings-own-theme');
  });

  await step(() async {
    core = home()
      ..remoteFiles = [
        RemoteFile(
          id: 'f1',
          name: 'backup.tar',
          size: 2048,
          receivedAt: DateTime.now().subtract(const Duration(hours: 2)),
        ),
        const RemoteFile(id: 'f2', name: 'notes.txt', size: 12),
      ];
    await boot(core);
    await goTo('Files');
    await tap(find.byTooltip('Show another Inbox'));
    await tap(
      find.descendant(of: find.byType(BottomSheet), matching: find.text('nas')),
    );
    await shot('33-remote-inbox');
    await tap(find.byTooltip('Actions for backup.tar'));
    await tap(find.text('Share link'));
    await tap(find.text('Create link'));
    await shot('33b-share-link-dialog');
  });

  // Something new under a link: the choices, the upload, a link that failed after it, and the finished one.
  await step(() async {
    core = home();
    await boot(core);
    await goTo('Files');
    await tap(find.byTooltip('Share files'));
    await tap(find.text('Choose files'));
    if (find.byType(AlertDialog).evaluate().isEmpty) {
      await tap(
        find.descendant(
          of: find.byType(BottomSheet),
          matching: find.text('nas'),
        ),
      );
    }
    await shot('33c-share-new');
    Future<void> now(Transfer t) async {
      core.emit(TransferEvent(t));
      await settle();
    }

    await tap(find.text('Create link'));
    await now(
      const Transfer(
        id: 't1',
        machineId: 'm1',
        name: 'photo.jpg',
        sent: 1024,
        size: 2048,
        phase: TransferPhase.sending,
        share: true,
      ),
    );
    await shot('33d-share-new-sending');
    await now(
      const Transfer(
        id: 't1',
        machineId: 'm1',
        name: 'photo.jpg',
        sent: 2048,
        size: 2048,
        phase: TransferPhase.failed,
        share: true,
        message: 'The files arrived, but there is no link yet. Paperboat could not make a share link: nas is offline. Try again when it is back.',
      ),
    );
    await shot('33e-share-new-no-link');
    await now(
      Transfer(
        id: 't1',
        machineId: 'm1',
        name: 'photo.jpg',
        sent: 2048,
        size: 2048,
        phase: TransferPhase.done,
        share: true,
        link: ShareLink(
          id: 'prv_01',
          url: 'https://quiet-river-7.tunnel.example.test',
          expiresAt: DateTime.now().add(const Duration(hours: 24)),
          access: 'anyone',
        ),
      ),
    );
    await shot('33f-share-new-link');
    await tester.tapAt(const Offset(4, 4));
    await settle();
    await shot('33g-share-new-under-files');
  });

  // A machine's Inbox with folders, an opened one, a selection, and where it can be sent.
  await step(() async {
    core = home()
      ..otherPhones = [
        const Phone(id: 'p1', name: 'Pixel 9', online: true),
        Phone(
          id: 'p2',
          name: 'Galaxy Tab',
          lastSeenAt: DateTime.now().subtract(const Duration(hours: 2)),
        ),
      ]
      ..remoteFiles = [
        const RemoteFile(id: 'd1', name: 'project', folder: true, items: 3),
        const RemoteFile(id: 'd2', name: 'photos', folder: true, items: 1000),
        RemoteFile(
          id: 'f1',
          name: 'backup.tar',
          size: 2048,
          receivedAt: DateTime.now().subtract(const Duration(hours: 2)),
        ),
        const RemoteFile(id: 'f2', name: 'notes.txt', size: 12),
      ]
      ..folderLeftOut = true
      ..remoteFolders = {
        'd1': const [
          RemoteFile(id: 'd3', name: 'src', folder: true, items: 4),
          RemoteFile(id: 'f3', name: 'readme.md', size: 4300),
          RemoteFile(id: 'f4', name: 'go.mod', size: 210),
        ],
      };
    await boot(core);
    await goTo('Files');
    Finder inSheet(String text) => find.descendant(
      of: find.byType(BottomSheet),
      matching: find.text(text),
    );
    await tap(find.byTooltip('Show another Inbox'));
    await tap(inSheet('nas'));
    await shot('33c-remote-inbox-folders');
    await tap(find.text('project'));
    await shot('33d-remote-folder');
    await tester.longPress(find.text('src'));
    await settle();
    await tap(find.text('readme.md'));
    await shot('33d2-remote-folder-selected');
    await tap(find.byTooltip('Clear selection'));
    await tester.pageBack();
    await settle();
    await tester.longPress(find.text('backup.tar'));
    await settle();
    await tap(find.text('notes.txt'));
    await shot('33e-remote-inbox-selected');
    await tap(find.byTooltip('Send selected files'));
    await tap(inSheet('laptop'));
    await tap(inSheet('Galaxy Tab'));
    await shot('33f-remote-inbox-send');
  });
  return failures;
}

Widget _same(Widget app) => app;

/// The native terminal is not here: a few rows stand in, drawn as the view draws a search (the marked match on the
/// selection colour, the other matches underlined), so the pictures of what lies over a terminal can be judged.
Widget _blankTerminal(BuildContext context, TerminalViewRequest request) {
  final controller = _StandInController()..request = request;
  request.onCreated(controller);
  return _StandIn(controller, request.theme);
}

class _StandInController extends FakeTerminalController {
  final searched = ValueNotifier('');

  @override
  Future<({int total, int index})> search(String text, int step) async {
    searched.value = text;
    return (total: 41, index: 2);
  }
}

const _rows = [
  r'~/api $ go test ./...',
  'ok    api/auth      0.412s',
  'ok    api/billing   1.038s',
  '--- FAIL: TestRetry (0.02s)',
  '    retry.go:41: error: timeout',
  '    retry.go:52: error: no route',
  'FAIL  api/store     2.114s',
  r'~/api $ grep -c error build.log',
  '41',
  r'~/api $ ',
];

class _StandIn extends StatelessWidget {
  const _StandIn(this.controller, this.theme);

  final _StandInController controller;
  final TerminalTheme theme;

  @override
  Widget build(BuildContext context) {
    final style = TextStyle(
      fontFamily: 'JetBrainsMono',
      fontSize: 12,
      height: 1.5,
      color: theme.foregroundColor,
    );
    return ColoredBox(
      color: theme.backgroundColor,
      child: ValueListenableBuilder(
        valueListenable: controller.searched,
        builder: (context, needle, _) {
          // The newest match is at the bottom; the third newest is the marked one, as the count says.
          final total = needle.isEmpty
              ? 0
              : _rows.fold(0, (n, row) => n + row.split(needle).length - 1);
          var seen = 0;
          TextSpan line(String row) {
            if (needle.isEmpty) return TextSpan(text: '$row\n');
            final parts = row.split(needle);
            return TextSpan(
              children: [
                for (var i = 0; i < parts.length; i++) ...[
                  TextSpan(text: parts[i]),
                  if (i < parts.length - 1)
                    TextSpan(
                      text: needle,
                      style: ++seen == total - 2
                          ? TextStyle(
                              backgroundColor: Color(
                                0xFF000000 | theme.selection,
                              ),
                            )
                          : const TextStyle(
                              decoration: TextDecoration.underline,
                            ),
                    ),
                ],
                const TextSpan(text: '\n'),
              ],
            );
          }

          return Padding(
            padding: const EdgeInsets.all(8),
            child: Text.rich(
              TextSpan(children: [for (final row in _rows) line(row)]),
              style: style,
              softWrap: false,
              overflow: TextOverflow.clip,
            ),
          );
        },
      ),
    );
  }
}
