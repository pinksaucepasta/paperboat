import 'dart:async';

import 'package:material_ui/material_ui.dart';
import 'package:flutter/rendering.dart';
import 'package:flutter_svg/flutter_svg.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:paperboat/widgets/status_dot.dart';
import 'package:paperboat/core/events.dart';
import 'package:paperboat/core/files_models.dart';
import 'package:paperboat/core/models.dart';
import 'package:paperboat/theme/motion.dart';
import 'package:paperboat/ui/lists.dart';
import 'package:paperboat/widgets/skeleton.dart';
import 'package:paperboat/widgets/tap_row.dart';

import 'fake_core.dart';
import 'harness.dart';

Finder osMark(String name) => find.byWidgetPredicate(
  (w) =>
      w is SvgPicture &&
      (w.bytesLoader as SvgAssetLoader).assetName == 'assets/icons/$name.svg',
);

void main() {
  testWidgets('lists machines with status words, names and addresses', (
    tester,
  ) async {
    await pumpApp(tester, FakeCore());
    expect(find.text('nas'), findsOneWidget);
    expect(find.text('nas.example.test'), findsOneWidget);
    // One line under a name: the address, or when an offline machine was last seen. The IP is in Details.
    expect(find.text('100.127.0.5'), findsNothing);
    expect(find.text('laptop'), findsOneWidget);
    expect(find.text('Last seen 3 hours ago'), findsOneWidget);
    // The status and the system are no words on the row: a dot after the name and an icon for the device type.
    expect(find.text('Connected'), findsNothing);
    expect(find.text('Linux'), findsNothing);
    expect(find.byIcon(Icons.dns_outlined), findsOneWidget); // nas, a server
    expect(osMark('apple'), findsOneWidget); // laptop, set to the macOS logo
  });

  group('device type icons', () {
    Machine typed(String id, String type) =>
        Machine(id: id, alias: id, deviceType: type, canManage: true);

    // A few machines at a time: the list builds only the rows on screen.
    for (final (icons, types) in [
      (
        [Icons.laptop, Icons.desktop_windows_outlined, Icons.cloud_outlined],
        ['laptop', 'desktop', 'cloud'],
      ),
      (
        [Icons.smartphone, Icons.developer_board, Icons.dns_outlined],
        ['phone', 'raspberry-pi', 'server'],
      ),
      (
        [Icons.desktop_mac_outlined, Icons.computer_outlined],
        ['mac-mini', 'mac-studio'],
      ),
    ]) {
      testWidgets('device kinds $types show their icons', (tester) async {
        final core = FakeCore()
          ..onMachines = () async =>
              MachineList([for (final t in types) typed(t, t)]);
        await pumpApp(tester, core);
        for (final icon in icons) {
          // The phone in hand is in the list too.
          final rows = icon == Icons.smartphone ? 2 : 1;
          expect(find.byIcon(icon), findsNWidgets(rows), reason: '$icon');
        }
      });
    }

    testWidgets('an unknown or missing type shows a computer', (tester) async {
      final core = FakeCore()
        ..onMachines = () async =>
            MachineList([typed('a', ''), typed('b', 'toaster')]);
      await pumpApp(tester, core);
      expect(find.byIcon(Icons.computer_outlined), findsNWidgets(2));
    });

    testWidgets('an operating-system logo shows its mark', (tester) async {
      final core = FakeCore()
        ..onMachines = () async => MachineList([
          typed('a', 'linux'),
          typed('b', 'windows'),
          typed('c', 'android'),
          typed('d', 'macos'),
        ]);
      await pumpApp(tester, core);
      for (final mark in ['linux', 'windows', 'android', 'apple']) {
        expect(osMark(mark), findsOneWidget, reason: mark);
      }
    });

    Future<void> openPicker(WidgetTester tester, String alias) async {
      await tester.tap(find.byTooltip('Actions for $alias'));
      await settle(tester);
      await tester.tap(find.text('Details'));
      await settle(tester);
      await tester.tap(find.text('Change icon'));
      await settle(tester);
    }

    testWidgets('the picker lists Automatic, the kinds, then the logos', (
      tester,
    ) async {
      final core = FakeCore()..onMachines = () async => MachineList([nas]);
      await pumpApp(tester, core);
      await openPicker(tester, 'nas');
      expect(find.text('Icon for nas'), findsOneWidget);
      expect(find.text('Automatic (Server)'), findsOneWidget);
      // The picker is the last sheet: the details under it name the OS too.
      double top(String t) => tester.getTopLeft(find.text(t).last).dy;
      expect(top('Automatic (Server)'), lessThan(top('Laptop')));
      expect(top('Laptop'), lessThan(top('Phone')));
      expect(top('Phone'), lessThan(top('Operating system')));
      expect(top('Operating system'), lessThan(top('Linux')));
      // Nothing was chosen: Automatic carries the check.
      expect(find.byIcon(Icons.check), findsOneWidget);
      expect(
        find.descendant(
          of: find.widgetWithText(Row, 'Automatic (Server)'),
          matching: find.byIcon(Icons.check),
        ),
        findsOneWidget,
      );
    });

    testWidgets('the picker checks the current choice', (tester) async {
      final core = FakeCore()..onMachines = () async => MachineList([laptop]);
      await pumpApp(tester, core);
      await openPicker(tester, 'laptop');
      expect(find.text('Automatic (Laptop)'), findsOneWidget);
      expect(
        find.descendant(
          of: find.widgetWithText(Row, 'macOS'),
          matching: find.byIcon(Icons.check),
        ),
        findsOneWidget,
      );
      expect(find.byIcon(Icons.check), findsOneWidget);
    });

    testWidgets(
      'picking a type saves it and the row follows after the reload',
      (tester) async {
        var current = 'server';
        final core = FakeCore()
          ..onMachines = () async => MachineList([
            Machine(
              id: 'm1',
              alias: 'nas',
              deviceType: current,
              deviceTypeDetected: 'server',
              deviceTypeOverride: current == 'server' ? null : current,
              canManage: true,
            ),
          ]);
        await pumpApp(tester, core);
        expect(find.byIcon(Icons.dns_outlined), findsOneWidget);
        await openPicker(tester, 'nas');
        current = 'raspberry-pi'; // what the server answers once it has saved
        await tester.tap(find.text('Raspberry Pi'));
        await settle(tester);
        expect(core.calls, contains('machine.setDeviceType m1 raspberry-pi'));
        expect(find.text('Icon for nas'), findsNothing); // the sheet closed
        expect(find.byIcon(Icons.developer_board), findsOneWidget);
        expect(find.byIcon(Icons.dns_outlined), findsNothing);
      },
    );

    testWidgets('picking Automatic sends an empty type', (tester) async {
      final core = FakeCore()..onMachines = () async => MachineList([laptop]);
      await pumpApp(tester, core);
      await openPicker(tester, 'laptop');
      await tester.tap(find.text('Automatic (Laptop)'));
      await settle(tester);
      expect(core.calls, contains('machine.setDeviceType m2 '));
    });

    testWidgets('a refusal is said and the icon stays', (tester) async {
      final core = FakeCore()
        ..deviceTypeError = failure(
          'forbidden',
          'Only an owner can change this machine.',
        )
        ..onMachines = () async => MachineList([nas]);
      await pumpApp(tester, core);
      await openPicker(tester, 'nas');
      await tester.tap(find.text('Laptop'));
      await settle(tester);
      expect(
        find.text('Only an owner can change this machine.'),
        findsOneWidget,
      );
      expect(find.byIcon(Icons.dns_outlined), findsOneWidget);
    });

    testWidgets(
      'a machine the person cannot manage has no Rename or Change icon',
      (tester) async {
        final core = FakeCore()
          ..onMachines = () async =>
              MachineList([const Machine(id: 'm9', alias: 'shared-box')]);
        await pumpApp(tester, core);
        await tester.tap(find.byTooltip('Actions for shared-box'));
        await settle(tester);
        await tester.tap(find.text('Details'));
        await settle(tester);
        expect(find.text('Machine ID'), findsOneWidget);
        expect(find.text('Rename'), findsNothing);
        expect(find.text('Change icon'), findsNothing);
      },
    );
  });

  testWidgets(
    'the dot after the name says Connected or Offline, and when it was seen',
    (tester) async {
      final handle = tester.ensureSemantics();
      await pumpApp(tester, FakeCore());
      // nas and the phone in hand.
      expect(find.bySemanticsLabel(RegExp('Connected')), findsNWidgets(2));
      expect(find.bySemanticsLabel(RegExp('Offline')), findsOneWidget);
      expect(find.byTooltip('Connected'), findsNWidgets(2));
      expect(find.byTooltip('Last seen 3 hours ago'), findsOneWidget);
      handle.dispose();
    },
  );

  testWidgets('online machines come first, then by name', (tester) async {
    final core = FakeCore()
      ..onMachines = () async => MachineList([laptop, desk, nas, pi]);
    await pumpApp(tester, core);
    double top(String name) => tester.getTopLeft(find.text(name)).dy;
    expect(top('desk'), lessThan(top('nas')));
    expect(top('nas'), lessThan(top('pi')));
    expect(
      top('pi'),
      lessThan(top('laptop')),
    ); // offline last, though "laptop" sorts before "nas"
  });

  testWidgets('shows placeholders while the list loads', (tester) async {
    final core = FakeCore()..onMachines = () => Completer<MachineList>().future;
    await pumpApp(tester, core);
    // pumpApp ran past the delay: the placeholders are up (that none show before it is polish_system_test's).
    expect(find.byType(Skeleton), findsWidgets);
    expect(find.text('nas'), findsNothing);
  });

  testWidgets('an empty account is told how to add a machine', (tester) async {
    final core = FakeCore()..onMachines = () async => const MachineList([]);
    await pumpApp(tester, core);
    expect(find.text('Add your first machine'), findsOneWidget);
    expect(
      find.textContaining('choose Add machine. It shows up here by itself.'),
      findsOneWidget,
    );
    await tester.tap(find.text('Open console'));
    await settle(tester);
    expect(core.calls, contains('browser.open https://console.example.test/'));
  });

  testWidgets('a failed load shows the message and Retry loads again', (
    tester,
  ) async {
    const message =
        'Paperboat could not reach the server. Check the connection.';
    final core = FakeCore()
      ..onMachines = () async => throw failure('network', message);
    await pumpApp(tester, core);
    expect(find.text('Couldn’t load machines.'), findsOneWidget);
    expect(find.text(message), findsOneWidget);

    core.onMachines = () async => MachineList([nas]);
    await tester.tap(find.text('Retry'));
    await settle(tester);
    expect(find.text('nas'), findsOneWidget);
    expect(find.text('Couldn’t load machines.'), findsNothing);
  });

  testWidgets(
    'opens on the machines the device kept while the server is slow',
    (tester) async {
      final core = FakeCore()
        ..kept = MachineList([nas])
        ..onMachines = () => Completer<MachineList>().future;
      await pumpApp(tester, core);
      expect(find.text('nas'), findsOneWidget);
      await tester.pump(
        Motion.skeletonDelay + const Duration(milliseconds: 50),
      );
      expect(find.byType(Skeleton), findsNothing);
    },
  );

  testWidgets(
    'the machines the device kept stay when the server cannot be reached',
    (tester) async {
      final core = FakeCore()
        ..kept = MachineList([nas])
        ..onMachines = () async => throw failure('network', 'offline');
      await pumpApp(tester, core);
      await settle(tester);
      expect(find.text('nas'), findsOneWidget);
      expect(find.text('Couldn’t load machines.'), findsNothing);
    },
  );

  testWidgets('the offline banner follows network events', (tester) async {
    final core = FakeCore();
    await pumpApp(tester, core);
    expect(find.text('You are offline.'), findsNothing);

    core.emit(const NetworkEvent(false));
    await settle(tester);
    expect(find.text('You are offline.'), findsOneWidget);
    expect(find.text('nas'), findsOneWidget);

    core.emit(const NetworkEvent(true));
    await settle(tester);
    expect(find.text('You are offline.'), findsNothing);
  });

  testWidgets('maintenance is said across the top and the machines stay', (
    tester,
  ) async {
    final core = FakeCore();
    await pumpApp(tester, core);

    core.emit(
      const MaintenanceEvent(on: true, text: 'We are moving the database.'),
    );
    await settle(tester);
    expect(find.text('Paperboat is under maintenance.'), findsOneWidget);
    expect(find.text('We are moving the database.'), findsOneWidget);
    expect(find.text('nas'), findsOneWidget);
    expect(find.byType(Dialog), findsNothing);
    expect(find.byType(SnackBar), findsNothing);

    core.emit(const MaintenanceEvent(on: false));
    await settle(tester);
    expect(find.text('Paperboat is under maintenance.'), findsNothing);
  });

  testWidgets('search filters by name and says when nothing matches', (
    tester,
  ) async {
    await pumpApp(tester, FakeCore());
    await tester.enterText(find.byType(TextField), 'lap');
    await settle(tester);
    expect(find.text('laptop'), findsOneWidget);
    expect(find.text('nas'), findsNothing);

    await tester.enterText(find.byType(TextField), 'zzz');
    await settle(tester);
    expect(find.text('No machines match “zzz”'), findsOneWidget);

    await tester.tap(find.byTooltip('Clear search'));
    await settle(tester);
    expect(find.text('nas'), findsOneWidget);
    expect(find.text('laptop'), findsOneWidget);
  });

  testWidgets('machines are by name, shared ones under their own heading', (
    tester,
  ) async {
    final core = FakeCore()
      ..onMachines = () async => MachineList([
        const Machine(id: 's1', alias: 'build', ownerAccount: 'a2'),
        const Machine(id: 'b', alias: 'Zed'),
        const Machine(id: 'a', alias: 'alpha'),
      ]);
    await pumpApp(tester, core);
    double top(String t) => tester.getTopLeft(find.text(t)).dy;
    expect(top('alpha'), lessThan(top('Zed')));
    expect(top('Zed'), lessThan(top('Shared with you')));
    expect(top('Shared with you'), lessThan(top('build')));
    expect(find.text('Your machines'), findsOneWidget);
  });

  testWidgets(
    'my machine shared into a team sits with mine in Personal, another’s under Shared with you',
    (tester) async {
      // Signed in as a1 (FakeCore's ada). The row the core sends for my machine that is in a team: mine as
      // owner, no team owns it — in Personal the server's shared said only "in some team".
      final core = FakeCore()
        ..onMachines = () async => MachineList([
          const Machine(id: 's1', alias: 'build', ownerAccount: 'a2'),
          const Machine(id: 't1', alias: 'shared-in', ownerAccount: 'a1'),
          const Machine(id: 'b', alias: 'Zed', ownerAccount: 'a1'),
        ]);
      await pumpApp(tester, core);
      double top(String t) => tester.getTopLeft(find.text(t)).dy;
      expect(top('shared-in'), lessThan(top('Shared with you')));
      expect(top('Zed'), lessThan(top('Shared with you')));
      expect(top('Shared with you'), lessThan(top('build')));
      expect(find.text('Your machines'), findsOneWidget);
    },
  );

  testWidgets(
    'in the team, my shared machine is mine, a teammate’s is shared with you, a team’s is the team’s',
    (tester) async {
      final core = FakeCore()
        ..workspaceCurrent = acme.id
        ..onMachines = () async => MachineList([
          const Machine(id: 's1', alias: 'build', ownerAccount: 'a2'),
          const Machine(id: 't1', alias: 'shared-in', ownerAccount: 'a1'),
          const Machine(id: 'g1', alias: 'teambox', teamOwned: true),
        ]);
      await pumpApp(tester, core);
      double top(String t) => tester.getTopLeft(find.text(t)).dy;
      expect(top('shared-in'), lessThan(top('Shared with you')));
      expect(top('teambox'), lessThan(top('Shared with you')));
      expect(top('Shared with you'), lessThan(top('build')));
    },
  );

  testWidgets('a long list has status filters and a count', (tester) async {
    final core = FakeCore()
      ..onMachines = () async => MachineList([
        for (var i = 0; i < 12; i++)
          Machine(id: 'm$i', alias: 'host-$i', online: i < 3),
      ]);
    await pumpApp(tester, core);
    // With the phone in hand.
    expect(find.text('13 machines'), findsOneWidget);
    await tester.ensureVisible(find.widgetWithText(ChoiceChip, 'Online'));
    await tester.tap(find.widgetWithText(ChoiceChip, 'Online'));
    await settle(tester);
    expect(find.text('Showing 4 of 13 machines'), findsOneWidget);
    expect(find.text('host-0'), findsOneWidget);
    expect(find.text('host-5'), findsNothing);
  });

  testWidgets('pulling down refreshes the list', (tester) async {
    final core = FakeCore();
    await pumpApp(tester, core);
    expect(core.calls.where((c) => c == 'machines.list').length, 1);

    await tester.fling(find.text('nas'), const Offset(0, 400), 1000);
    await settle(tester);
    await tester.pump(const Duration(seconds: 2));
    expect(core.calls.where((c) => c == 'machines.list').length, 2);
  });

  testWidgets('a machine that disappears leaves the list', (tester) async {
    final core = FakeCore();
    await pumpApp(tester, core);
    core.onMachines = () async => MachineList([nas]);
    await tester.fling(find.text('nas'), const Offset(0, 400), 1000);
    await settle(tester);
    await tester.pump(const Duration(seconds: 2));
    await settle(tester);
    expect(find.text('laptop'), findsNothing);
    expect(find.text('nas'), findsOneWidget);
  });

  testWidgets('2.0 text scale does not overflow the Machines list', (
    tester,
  ) async {
    await pumpApp(tester, FakeCore(), textScale: 2.0);
    expect(find.text('nas'), findsOneWidget);
    expect(tester.takeException(), isNull);
  });

  testWidgets('every control on the list is at least 48dp', (tester) async {
    final handle = tester.ensureSemantics();
    await pumpApp(tester, FakeCore());
    await expectLater(tester, meetsGuideline(androidTapTargetGuideline));
    handle.dispose();
  });

  testWidgets('home is one screen: menu, search in the bar, account', (
    tester,
  ) async {
    await pumpApp(tester, FakeCore());
    expect(find.byType(NavigationBar), findsNothing);
    expect(find.byType(NavigationRail), findsNothing);
    expect(find.byTooltip('Open navigation menu'), findsOneWidget);
    expect(find.byTooltip('Account and settings'), findsOneWidget);
    // One M3 search bar holds the menu button, the hint and the avatar.
    final bar = find.byType(SearchBar);
    expect(bar, findsOneWidget);
    expect(find.byType(AppBar), findsNothing);
    for (final tip in ['Open navigation menu', 'Account and settings']) {
      expect(
        find.descendant(of: bar, matching: find.byTooltip(tip)),
        findsOneWidget,
      );
    }
    expect(find.text('Search machines'), findsOneWidget);
    // The phone's own address is not on the home screen (Settings holds it).
    expect(find.text('100.127.0.1'), findsNothing);
  });

  testWidgets('search filters, clearing restores, back closes the search', (
    tester,
  ) async {
    await pumpApp(tester, FakeCore());
    await tester.enterText(find.byType(TextField), 'lap');
    await settle(tester);
    expect(find.text('laptop'), findsOneWidget);
    expect(find.text('nas'), findsNothing);

    await tester.tap(find.byTooltip('Clear search'));
    await settle(tester);
    expect(find.text('nas'), findsOneWidget);
    expect(find.text('laptop'), findsOneWidget);

    await tester.enterText(find.byType(TextField), 'lap');
    await settle(tester);
    await tester.binding.handlePopRoute(); // the system Back
    await settle(tester);
    expect(
      tester.widget<TextField>(find.byType(TextField)).controller!.text,
      '',
    );
    expect(find.text('nas'), findsOneWidget);
    expect(find.byTooltip('Clear search'), findsNothing);
  });

  testWidgets('typing in the search bar filters the machines', (tester) async {
    await pumpApp(tester, FakeCore());
    await tester.enterText(find.byType(TextField), 'nas');
    await settle(tester);
    expect(find.byTooltip('Actions for nas'), findsOneWidget);
    expect(find.byTooltip('Actions for laptop'), findsNothing);
  });

  testWidgets(
    'a scrolled drawer paints nothing but its surface in the status bar',
    (tester) async {
      await pumpApp(tester, FakeCore(), size: const Size(360, 600));
      // What an edge-to-edge phone reports: a 40 dp status bar the app draws under.
      tester.view.padding = const FakeViewPadding(top: 120);
      tester.view.viewPadding = const FakeViewPadding(top: 120);
      await tester.pump();
      await tester.tap(find.byTooltip('Open navigation menu'));
      await settle(tester);
      final list = find.descendant(
        of: find.byType(Drawer),
        matching: find.byType(ListView),
      );
      // Scrolled so that the selected Machines pill reaches the status bar.
      await tester.drag(list, const Offset(0, -100));
      await settle(tester);

      final pill = Theme.of(tester.element(find.byType(Drawer)))
          .colorScheme
          .secondaryContainer
          .toARGB32();
      final boundary = tester.renderObject<RenderRepaintBoundary>(
        find
            .ancestor(
              of: find.byType(Drawer),
              matching: find.byType(RepaintBoundary),
            )
            .first,
      );
      final bytes = (await tester.runAsync(() async {
        final image = await boundary.toImage();
        return image.toByteData();
      }))!;
      final width = boundary.size.width.round();
      int at(int x, int y) {
        final i = (y * width + x) * 4;
        return (bytes.getUint8(i) << 16) |
            (bytes.getUint8(i + 1) << 8) |
            bytes.getUint8(i + 2);
      }

      final pillRgb = pill & 0xFFFFFF;
      var pillBelow = false;
      for (var y = 0; y < 300; y++) {
        for (var x = 0; x < width; x++) {
          if (at(x, y) != pillRgb) continue;
          if (y < 40) {
            fail('the selected pill is painted in the status bar at ($x, $y)');
          }
          pillBelow = true;
        }
      }
      expect(pillBelow, isTrue, reason: 'the pill is on screen, below the bar');
      // The list stays below the status bar, and the strip is the drawer's surface colour, all of it.
      expect(tester.getRect(list).top, 40);
      final drawerMaterial = tester.widget<Material>(
        find
            .descendant(
              of: find.byType(Drawer),
              matching: find.byType(Material),
            )
            .first,
      );
      final surface = drawerMaterial.color!.toARGB32() & 0xFFFFFF;
      // The drawer's end corners are rounded (16 dp, Material 3): the anti-aliased arc of the top one is not surface.
      for (var y = 0; y < 40; y++) {
        for (var x = 0; x < width - 16; x++) {
          expect(at(x, y), surface, reason: 'strip pixel ($x, $y)');
        }
      }
    },
  );

  testWidgets('the drawer lists the app pages, Console and Settings', (
    tester,
  ) async {
    await pumpApp(tester, FakeCore(), size: const Size(360, 1600));
    await tester.tap(find.byTooltip('Open navigation menu'));
    await settle(tester);
    // The app's own pages are destinations of the navigation drawer; Console and Settings are rows.
    final inDrawer = find.descendant(
      of: find.byType(Drawer),
      matching: find.byWidgetPredicate(
        (w) => w is NavigationDrawerDestination || w is ListTile,
      ),
    );
    String title(Widget w) => w is ListTile
        ? (w.title! as Text).data!
        : tester
              .widgetList<Text>(
                find.descendant(
                  of: find.byWidget(w),
                  matching: find.byType(Text),
                ),
              )
              .last
              .data!;
    final titles = [for (final w in tester.widgetList(inDrawer)) title(w)];
    expect(titles, [
      'Personal', // the workspace switcher
      'Machines',
      'Terminals',
      'Tunnels',
      'Files',
      'Usage',
      'Console',
      'Settings',
    ]);
    for (final heading in ['Configure', 'Workspace']) {
      expect(
        find.descendant(of: find.byType(Drawer), matching: find.text(heading)),
        findsNothing,
      );
    }
  });

  testWidgets('Console in the drawer opens the console start page', (
    tester,
  ) async {
    final core = FakeCore();
    await pumpApp(tester, core, size: const Size(360, 1600));
    await tester.tap(find.byTooltip('Open navigation menu'));
    await settle(tester);
    await tester.tap(find.text('Console'));
    await settle(tester);
    expect(core.calls, contains('browser.open https://console.example.test/'));
  });

  testWidgets('Files in the drawer counts what arrived since it was open', (
    tester,
  ) async {
    final core = FakeCore()
      ..onInbox = () async => InboxList([
        InboxFile(id: 'f1', name: 'a.txt', receivedAt: DateTime(2026, 12, 2)),
        InboxFile(id: 'f2', name: 'b.txt', receivedAt: DateTime(2026, 12, 3)),
        InboxFile(id: 'f3', name: 'old.txt', receivedAt: DateTime(2026, 12)),
      ]);
    // The one from before the page was last open is not new.
    await pumpApp(tester, core, stored: {'filesSeen': '2026-12-01T00:00:00'});
    await tester.tap(find.byTooltip('Open navigation menu'));
    await settle(tester);
    final count = find.descendant(
      of: find.byType(Drawer),
      matching: find.widgetWithText(Badge, '2'),
    );
    expect(count, findsOneWidget);
    // Looking at them is all it takes.
    await tester.tap(
      find.descendant(of: find.byType(Drawer), matching: find.text('Files')),
    );
    await settle(tester);
    await tester.tap(find.byTooltip('Open navigation menu'));
    await settle(tester);
    expect(count, findsNothing);
  });

  testWidgets('back from another page returns to Machines', (tester) async {
    await pumpApp(tester, FakeCore());
    await openDrawerTo(tester, 'Tunnels');
    expect(
      find.text('No tunnels yet. Create one from a computer or the console.'),
      findsOneWidget,
    );
    await tester.binding.handlePopRoute();
    await settle(tester);
    expect(find.text('nas'), findsOneWidget);
  });

  testWidgets('tapping a machine opens its page, not a terminal', (
    tester,
  ) async {
    final core = FakeCore();
    await pumpApp(tester, core);
    await tester.tap(machineNamed('nas'));
    await settle(tester);
    expect(core.calls, isNot(contains('terminal.open new')));
    expect(find.text('Terminals · 0'), findsOneWidget);
    expect(find.text('New terminal'), findsOneWidget);

    await tester.tap(find.text('New terminal'));
    await settle(tester);
    expect(core.calls, contains('terminal.open new'));
    expect(find.text('terminal h1'), findsOneWidget);
  });

  testWidgets('a machine with terminals open on this phone says so', (
    tester,
  ) async {
    await pumpApp(tester, FakeCore());
    expect(find.text('1 terminal open'), findsNothing);
    await tester.tap(machineNamed('nas'));
    await settle(tester);
    await tester.tap(find.text('New terminal'));
    await settle(tester);
    await tester.pageBack();
    await settle(tester);
    await tester.pageBack();
    await settle(tester);
    expect(find.text('1 terminal open'), findsOneWidget);
  });

  testWidgets('an offline machine opens its details, which say why', (
    tester,
  ) async {
    final core = FakeCore();
    await pumpApp(tester, core);
    await tester.tap(find.text('laptop'));
    await settle(tester);
    expect(core.calls, isNot(contains('terminal.open new')));
    expect(find.text('laptop is offline'), findsOneWidget);
    expect(
      find.text('Turn it on and connect it to the internet, then try again.'),
      findsOneWidget,
    );
    expect(find.text('Open terminal'), findsNothing);
  });

  testWidgets('access rules say who can change them', (tester) async {
    final core = FakeCore()
      ..onMachines = () async => MachineList([nas, desk, pi]);
    await pumpApp(tester, core);
    expect(find.text('Not allowed by access rules'), findsOneWidget);
    await tester.tap(find.text('desk'));
    await settle(tester);
    expect(
      find.text(
        'Your access rules do not let this phone open a terminal on desk',
      ),
      findsOneWidget,
    );
    expect(
      find.text(
        'You can change them in the console under Access, in the policy file.',
      ),
      findsOneWidget,
    );
    expect(find.text('New terminal'), findsNothing);

    await tester.tap(find.byTooltip('Send files'));
    await settle(tester);
    expect(
      find.text('Your access rules do not let this phone send files to desk'),
      findsOneWidget,
    );
  });

  testWidgets('a machine whose Paperboat is starting says so', (tester) async {
    final core = FakeCore()..onMachines = () async => MachineList([pi]);
    await pumpApp(tester, core);
    await tester.tap(find.text('pi'));
    await settle(tester);
    expect(find.text('New terminal'), findsOneWidget);
    await tester.tap(find.byTooltip('Send files'));
    await settle(tester);
    expect(find.text('Paperboat is starting on pi'), findsOneWidget);
    expect(find.textContaining('Try again in a moment.'), findsOneWidget);
  });

  testWidgets('Details marks each address with where it works, as icons', (
    tester,
  ) async {
    final handle = tester.ensureSemantics();
    final core = FakeCore();
    await pumpApp(tester, core);
    await tester.tap(find.byTooltip('Actions for nas'));
    await settle(tester);
    await tester.tap(find.text('Details'));
    await settle(tester);
    // The name works on both, the phone IP on the phone, the computer IP on a computer; no words.
    expect(find.byTooltip('Works on computers running pb'), findsNWidgets(2));
    expect(find.text('This phone'), findsNothing);
    expect(find.text('Computer'), findsNothing);
    expect(find.text('Needs VPN'), findsNothing);
    double phoneAlpha() => tester
        .widgetList<Icon>(
          find.descendant(
            of: find.byType(BottomSheet),
            matching: find.byIcon(Icons.smartphone),
          ),
        )
        .first
        .color!
        .a;
    // With the VPN off the phone icon is dimmed; the computer icons are not.
    final dimmed = phoneAlpha();
    expect(
      find.byTooltip(
        'Works in the Paperboat app with the VPN on. The VPN is off',
      ),
      findsNWidgets(2),
    );
    core.emit(const VpnEvent(VpnState(VpnPhase.on, address: '100.127.0.1')));
    await settle(tester);
    expect(phoneAlpha(), greaterThan(dimmed));
    // A screen reader hears the same, and that the VPN is off while it is.
    expect(
      find.byTooltip('Works in the Paperboat app with the VPN on'),
      findsNWidgets(2),
    );
    handle.dispose();
  });

  testWidgets('the menu holds the other actions, and a long press opens it', (
    tester,
  ) async {
    await pumpApp(tester, FakeCore());
    await tester.tap(find.byTooltip('Actions for nas'));
    await settle(tester);
    for (final item in [
      'Open terminal',
      'Open in browser',
      'Send files',
      'Share files',
      'Details',
      'Copy address',
      'Copy computer IP',
      'Copy app IP',
    ]) {
      expect(find.text(item), findsOneWidget);
    }
    // One way to start a new shell: the machine page's New terminal, not a second entry here.
    expect(find.text('New terminal'), findsNothing);
    expect(find.text('Quick terminal'), findsNothing);
    // Both are in the details, which the menu opens.
    expect(find.text('Rename'), findsNothing);
    expect(find.text('Change icon'), findsNothing);
    await tester.tapAt(const Offset(5, 5));
    await settle(tester);
    expect(find.text('Open in browser'), findsNothing);

    await tester.longPress(find.text('nas'));
    await settle(tester);
    expect(find.text('Open in browser'), findsOneWidget);
  });

  /// The details of a computer that says everything about itself, at [size].
  Future<Finder> openFullDetails(WidgetTester tester, Size size) async {
    final full = Machine(
      id: nas.id,
      alias: 'nas',
      online: true,
      platform: 'linux',
      canManage: true,
      address: nas.address,
      localAddress: nas.localAddress,
      dnsName: nas.dnsName,
      version: '2026.12.26.1',
      workspaceRoot: '/home/ada',
      enrolledAt: DateTime(2026, 12),
      tags: nas.tags,
    );
    final core = FakeCore()..onMachines = () async => MachineList([full]);
    await pumpApp(tester, core, size: size);
    await tester.tap(find.byTooltip('Actions for nas'));
    await settle(tester);
    await tester.tap(find.text('Details'));
    await settle(tester);
    return find.descendant(
      of: find.byType(BottomSheet),
      matching: find.byType(ListView),
    );
  }

  testWidgets('details open with everything in sight on a normal phone', (
    tester,
  ) async {
    final list = await openFullDetails(tester, const Size(412, 915));
    final scrollable = find.descendant(
      of: list,
      matching: find.byType(Scrollable),
    );
    expect(
      tester.state<ScrollableState>(scrollable.first).position.maxScrollExtent,
      0,
    );
    for (final item in ['Name', 'Machine ID', 'Rename', 'Change icon']) {
      expect(find.text(item).hitTestable(), findsOneWidget, reason: item);
    }
    expect(
      tester.getTopLeft(find.text('Machine ID')).dy,
      lessThan(tester.getTopLeft(find.text('Rename')).dy),
    );
  });

  testWidgets('details are as tall as a small screen allows', (tester) async {
    final list = await openFullDetails(tester, const Size(360, 640));
    // Only the drag handle is above the list, and it reaches the bottom.
    expect(tester.getTopLeft(list).dy, lessThanOrEqualTo(60));
    expect(tester.getBottomLeft(list).dy, 640);
  });

  group('terminals and tunnels on a machine', () {
    Future<void> openDetails(WidgetTester tester, FakeCore core) async {
      await pumpApp(tester, core);
      await tester.tap(machineNamed('nas'));
      await settle(tester);
    }

    Future<void> tab(WidgetTester tester, String name) async {
      // The tab bar scrolls on a phone: bring the tab into view as a swipe would.
      await tester.ensureVisible(find.textContaining(name).first);
      await settle(tester);
      await tester.tap(find.textContaining(name).first);
      await settle(tester);
    }

    testWidgets(
      'the header has the status, icon actions and three counted tabs',
      (tester) async {
        final core = FakeCore()
          ..terminals = [
            const TerminalRow(
              id: 'work',
              name: 'work',
              machineId: 'm1',
              state: 'running',
            ),
          ];
        await openDetails(tester, core);
        expect(find.byTooltip('Send files'), findsOneWidget);
        expect(find.byTooltip('Open in browser'), findsNothing);
        expect(dotSaying('Connected'), findsOneWidget);
        expect(find.text('Linux'), findsOneWidget);
        expect(find.byTooltip('Details'), findsOneWidget);
        expect(find.text('Terminals · 1'), findsOneWidget);
        expect(find.text('Tunnels · 0'), findsOneWidget);
        expect(find.text('Send files'), findsNothing);
        expect(find.byType(OutlinedButton), findsNothing);
        // The tab the page opens on brings its own count.
        expect(core.calls.where((c) => c.startsWith('terminals.list m1')), [
          startsWith('terminals.list m1'),
        ]);
      },
    );

    testWidgets('a session attaches on tap', (tester) async {
      final core = FakeCore()
        ..terminals = [
          const TerminalRow(
            id: 'work',
            name: 'work',
            machineId: 'm1',
            state: 'running',
            folder: '/home/dev',
          ),
          const TerminalRow(
            id: 'logs',
            name: 'logs',
            machineId: 'm1',
            state: 'running',
          ),
        ];
      await openDetails(tester, core);
      expect(find.text('/home/dev'), findsOneWidget);
      await tester.tap(find.text('work'));
      await settle(tester);
      expect(core.calls, contains('terminal.open work'));
    });

    testWidgets('closed terminals are one filter away and cannot attach', (
      tester,
    ) async {
      final core = FakeCore()
        ..terminals = [
          const TerminalRow(
            id: 'a',
            name: 'open-one',
            machineId: 'm1',
            state: 'running',
          ),
          const TerminalRow(
            id: 'b',
            name: 'closed-one',
            machineId: 'm1',
            state: 'closed',
          ),
        ];
      await openDetails(tester, core);
      expect(find.text('closed-one'), findsNothing);
      await tester.tap(find.widgetWithText(ChoiceChip, 'Closed'));
      await settle(tester);
      expect(find.text('closed-one'), findsOneWidget);
      expect(find.text('open-one'), findsNothing);
      await tester.tap(find.text('closed-one'));
      await settle(tester);
      expect(core.calls, isNot(contains('terminal.open b')));
    });

    testWidgets('New terminal starts one', (tester) async {
      final core = FakeCore();
      await openDetails(tester, core);
      await tester.tap(find.text('New terminal'));
      await settle(tester);
      expect(core.calls, contains('terminal.open new'));
    });

    testWidgets('the info button shows the machine’s details', (tester) async {
      final core = FakeCore()
        ..onMachines = () async => MachineList([
          Machine(
            id: 'm1',
            alias: 'nas',
            online: true,
            platform: 'linux',
            architecture: 'amd64',
            version: '1.4.2',
            address: '100.127.0.5',
            localAddress: '127.100.0.5',
            dnsName: 'nas.example.test',
            canTerminal: true,
            canReceiveFiles: true,
          ),
        ]);
      await openDetails(tester, core);
      expect(find.text('Version'), findsNothing);
      await tester.tap(find.byTooltip('Details'));
      await settle(tester);
      expect(find.text('Linux amd64'), findsOneWidget);
      expect(find.text('nas.example.test'), findsOneWidget);
      expect(find.text('100.127.0.5'), findsOneWidget);
      expect(find.text('127.100.0.5'), findsOneWidget);
      expect(find.text('1.4.2'), findsOneWidget);
      expect(find.text('You'), findsOneWidget);
      expect(find.text('m1'), findsOneWidget);
    });

    testWidgets('the Owner line is You for my machine shared into a team', (
      tester,
    ) async {
      final core = FakeCore()
        ..onMachines = () async => MachineList([
          const Machine(
            id: 'm1',
            alias: 'nas',
            online: true,
            platform: 'linux',
            ownerAccount: 'a1',
          ),
        ]);
      await openDetails(tester, core);
      await tester.tap(find.byTooltip('Details'));
      await settle(tester);
      expect(find.text('You'), findsOneWidget);
      expect(find.text('Shared with you'), findsNothing);
    });

    testWidgets(
      'the Owner line is Shared with you for another account’s machine',
      (tester) async {
        final core = FakeCore()
          ..onMachines = () async => MachineList([
            const Machine(
              id: 'm1',
              alias: 'nas',
              online: true,
              platform: 'linux',
              ownerAccount: 'a2',
            ),
          ]);
        await openDetails(tester, core);
        await tester.tap(find.byTooltip('Details'));
        await settle(tester);
        expect(find.text('Shared with you'), findsOneWidget);
        expect(find.text('You'), findsNothing);
      },
    );

    testWidgets('the Owner line is the team’s name for a team’s machine', (
      tester,
    ) async {
      final core = FakeCore()
        ..workspaceCurrent = acme.id
        ..onMachines = () async => MachineList([
          const Machine(
            id: 'm1',
            alias: 'nas',
            online: true,
            platform: 'linux',
            teamOwned: true,
          ),
        ]);
      await openDetails(tester, core);
      await tester.tap(find.byTooltip('Details'));
      await settle(tester);
      expect(find.text('Acme'), findsOneWidget);
    });

    testWidgets('every tab shows its whole label, count included, on a phone', (
      tester,
    ) async {
      await pumpApp(
        tester,
        FakeCore(),
        size: const Size(360, 800),
        textScale: 1.3,
      );
      await tester.tap(machineNamed('nas'));
      await settle(tester);
      for (final label in ['Terminals · 0', 'Tunnels · 0', 'Files']) {
        final tab = find.text(label);
        expect(tab, findsOneWidget, reason: label);
        expect(
          tester.renderObject<RenderParagraph>(tab).didExceedMaxLines,
          isFalse,
          reason: '$label is cut off',
        );
      }
    });

    testWidgets('the Files tab is the machine’s Inbox', (tester) async {
      final core = FakeCore()
        ..remoteFiles = [const RemoteFile(id: 'f1', name: 'backup.tar')]
        ..requests = [
          const FileRequest(
            id: 'r1',
            sourceName: 'laptop',
            destinationId: 'm1',
            destinationName: 'nas',
            files: [(name: 'invoice.pdf', size: 10)],
            fileCount: 1,
            totalBytes: 10,
          ),
        ];
      await openDetails(tester, core);
      await tab(tester, 'Files');
      expect(core.calls, contains('machines.inbox m1 '));
      expect(find.text('backup.tar'), findsOneWidget);
      expect(find.text('Waiting for you'), findsOneWidget);
      expect(find.text('invoice.pdf'), findsOneWidget);
    });

    testWidgets('tunnels open at their https address', (tester) async {
      final core = FakeCore()
        ..tunnels = [
          const TunnelLink(
            id: 'p1',
            name: '',
            url: 'https://p1.tunnel.example.test',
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
            status: 'origin_unreachable',
            access: 'rules',
          ),
          const TunnelLink(
            id: 't2',
            name: 'grafana',
            url: 'https://grafana.tunnel.example.test',
            state: 'paused',
          ),
          const TunnelLink(
            id: 't3',
            name: 'game',
            url: 'game.tunnel.example.test:24567',
            state: 'active',
            status: 'ready',
          ),
          const TunnelLink(
            id: 't4',
            name: '',
            url: 'https://f1.tunnel.example.test',
            files: true,
            state: 'active',
            status: 'ready',
            machineId: 'm1',
            access: 'anyone',
          ),
        ];
      await openDetails(tester, core);
      expect(core.calls, contains('tunnels.list m1 "" '));
      await tab(tester, 'Tunnels');
      expect(find.text('localhost:3000'), findsOneWidget);
      expect(find.text('Files shared from nas'), findsOneWidget);
      expect(
        dotSaying('Live'),
        findsNWidgets(3),
      ); // the web and UDP tunnels, and the shared file
      expect(find.text('Only me'), findsOneWidget);
      expect(
        find.textContaining('Its owner, and whoever an access rule allows'),
        findsOneWidget,
      );
      await tester.tap(find.text('p1.tunnel.example.test'));
      await settle(tester);
      expect(
        core.calls,
        contains('browser.open https://p1.tunnel.example.test'),
      );

      // The link can be copied or shared without opening it.
      await tester.tap(find.byTooltip('Actions for p1.tunnel.example.test'));
      await settle(tester);
      await tester.tap(find.text('Share'));
      await settle(tester);
      expect(core.calls, contains('link.share https://p1.tunnel.example.test'));

      expect(find.text('api.tunnel.example.test'), findsOneWidget);
      expect(find.textContaining('Can’t reach the service'), findsOneWidget);
      expect(dotSaying('Paused'), findsOneWidget);
      expect(find.text('Paused'), findsNothing);
      await tester.tap(find.text('api'));
      await settle(tester);
      expect(
        core.calls,
        contains('browser.open https://api.tunnel.example.test'),
      );
      // A paused tunnel has nothing to open.
      await tester.tap(find.text('grafana'));
      await settle(tester);
      expect(
        core.calls,
        isNot(contains('browser.open https://grafana.tunnel.example.test')),
      );
      // The host and port of a UDP tunnel are copied: no browser opens them.
      expect(find.text('game.tunnel.example.test:24567'), findsOneWidget);
      // Its port is at the end: a long address gets a second line.
      expect(
        tester
            .widget<Text>(find.text('game.tunnel.example.test:24567'))
            .maxLines,
        2,
      );
      await tester.tap(find.byTooltip('Actions for game'));
      await settle(tester);
      // The menu names the row and says what its dot means.
      expect(find.text(' · Live'), findsOneWidget);
      expect(find.text('Open in browser'), findsNothing);
      expect(find.text('Copy address'), findsOneWidget);
    });

    testWidgets('each empty list says so', (tester) async {
      final core = FakeCore();
      await openDetails(tester, core);
      await tab(tester, 'Tunnels');
      expect(find.text('No tunnels yet'), findsOneWidget);
      await tester.tap(find.widgetWithText(ChoiceChip, 'Ended'));
      await settle(tester);
      expect(find.text('No ended tunnels'), findsOneWidget);
      expect(core.calls, contains('tunnels.list m1 ended "" '));
    });

    testWidgets('an ended tunnel shows its address without access or menu', (
      tester,
    ) async {
      final core = FakeCore()
        ..tunnels = const [
          TunnelLink(
            id: 't_end',
            name: 'old-app',
            url: 'https://old-app.tunnel.example.test',
            target: 'localhost:3000',
            state: 'ended',
            status: 'stopped',
            machineId: 'm1',
            access: 'people',
          ),
        ];
      await openDetails(tester, core);
      await tab(tester, 'Tunnels');
      await tester.tap(find.widgetWithText(ChoiceChip, 'Ended'));
      await settle(tester);
      expect(find.text('old-app'), findsOneWidget);
      expect(
        find.text('old-app.tunnel.example.test · localhost:3000'),
        findsOneWidget,
      );
      expect(find.text('People I choose'), findsNothing);
      expect(find.byTooltip('Actions for old-app'), findsNothing);
    });

    testWidgets(
      'a terminal with a shell title shows its own name on line two',
      (tester) async {
        final core = FakeCore()
          ..terminals = const [
            TerminalRow(
              id: 'term_1',
              name: 'clean-desert-boat',
              machineId: 'm1',
              machine: 'nas',
              state: 'attached',
              title: 'anvit@hp: ~',
              folder: '/home/anvit',
            ),
            TerminalRow(
              id: 'term_2',
              name: 'deploy',
              named: true,
              machineId: 'm1',
              machine: 'nas',
              state: 'detached',
              title: 'vim main.go',
              folder: '/srv',
            ),
          ];
        await openDetails(tester, core);
        await tab(tester, 'Terminals');
        await settle(tester);
        expect(find.text('anvit@hp: ~'), findsOneWidget);
        expect(find.text('clean-desert-boat · /home/anvit'), findsOneWidget);
        expect(find.text('deploy'), findsOneWidget);
        expect(find.text('/srv'), findsOneWidget);
      },
    );

    testWidgets('a long list is searched and paged by the server', (
      tester,
    ) async {
      final core = FakeCore()
        ..tunnels = [
          for (var i = 0; i < 120; i++)
            TunnelLink(
              id: 't$i',
              name: 'svc$i',
              url: 'https://svc$i.tunnel.example.test',
              state: 'active',
            ),
        ];
      await openDetails(tester, core);
      await tab(tester, 'Tunnels');
      expect(find.text('Tunnels · 120'), findsOneWidget);
      expect(find.text('Showing 50 of 120 tunnels'), findsOneWidget);
      expect(find.text('svc0'), findsOneWidget);
      // The next page is asked of the server, not cut from what is on screen.
      final list = find.descendant(
        of: find.byType(TunnelsList),
        matching: find.byType(ListView),
      );
      for (var i = 0; i < 12; i++) {
        await tester.drag(list, const Offset(0, -600));
        await settle(tester);
      }
      expect(core.calls, contains('tunnels.list m1 "" 50'));
      expect(find.text('Showing 50 of 120 tunnels'), findsNothing);

      await tester.enterText(find.byType(TextField), 'svc111');
      await tester.pump(const Duration(milliseconds: 400));
      await settle(tester);
      expect(core.calls, contains('tunnels.list m1 "svc111" '));
      // The row, not the search text that holds the same word.
      expect(
        find.descendant(
          of: find.byType(ListView),
          matching: find.text('svc111'),
        ),
        findsOneWidget,
      );
      expect(find.text('svc3'), findsNothing);
    });

    testWidgets('a failed load shows one honest error and Retry loads again', (
      tester,
    ) async {
      const message =
          'Paperboat could not list tunnels. Check the connection. '
          'Support reference: support_ab12.';
      final core = FakeCore()..listError = failure('network', message);
      await openDetails(tester, core);
      await tab(tester, 'Tunnels');
      expect(find.text('Couldn’t load tunnels'), findsOneWidget);
      expect(find.text(message), findsOneWidget);
      expect(find.text('Copy details'), findsOneWidget);

      core.listError = null;
      final before = core.calls.length;
      await tester.tap(find.text('Retry'));
      await settle(tester);
      expect(core.calls.skip(before), contains('tunnels.list m1 "" '));
      expect(find.text(message), findsNothing);
    });

    testWidgets('an offline machine says so instead of listing nothing', (
      tester,
    ) async {
      final core = FakeCore();
      await pumpApp(tester, core);
      await tester.tap(find.text('laptop'));
      await settle(tester);
      expect(find.text('laptop is offline'), findsOneWidget);
      expect(find.text('New terminal'), findsNothing);
    });

    testWidgets(
      'a session shows what its machine says about it, without a jump',
      (tester) async {
        final core = FakeCore()
          ..terminals = [
            const TerminalRow(
              id: 'work',
              name: 'work',
              named: true,
              machineId: 'm1',
              state: 'running',
            ),
          ]
          ..terminalDetails = {
            'work': const TerminalDetails(
              folder: '/srv/notes',
              running: 'vim notes.md',
              attached: 1,
            ),
          }
          ..detailsGate = Completer<void>();
        await openDetails(tester, core);
        // The row is there before its machine answers, at the size it keeps.
        expect(dotSaying('Running'), findsOneWidget);
        final before = tester.getSize(find.byType(TapRow).last);
        core.detailsGate!.complete();
        await settle(tester);
        expect(find.text('/srv/notes'), findsOneWidget);
        expect(dotSaying('In use'), findsOneWidget);
        expect(find.text('vim notes.md'), findsOneWidget);
        expect(tester.getSize(find.byType(TapRow).last), before);
      },
    );
  });

  testWidgets('Copy address copies the machine name', (tester) async {
    await pumpApp(tester, FakeCore());
    await tester.tap(find.byTooltip('Actions for nas'));
    await settle(tester);
    await tester.tap(find.text('Copy address'));
    await settle(tester);
    expect(find.text('Address copied'), findsOneWidget);
  });

  testWidgets('a list opened again shows what it had while it refreshes', (
    tester,
  ) async {
    final core = FakeCore()
      ..terminals = [
        const TerminalRow(
          id: 'work',
          name: 'work',
          machineId: 'm1',
          machine: 'nas',
          state: 'running',
        ),
      ];
    await pumpApp(tester, core);
    await openDrawerTo(tester, 'Terminals');
    expect(find.text('work'), findsOneWidget);

    await openDrawerTo(tester, 'Tunnels');
    core.listGate = Completer<void>(); // the next fetch stays open
    await openDrawerTo(tester, 'Terminals');
    expect(find.text('work'), findsOneWidget);
    expect(find.byType(Skeleton), findsNothing);
    // The rows are the cache's and the read is still pending: Home's strip read once, the page twice.
    expect(core.calls.where((c) => c.startsWith('terminals.list')).length, 3);

    core.listGate!.complete();
    await settle(tester);
    expect(find.text('work'), findsOneWidget);
  });

  group('Open in browser', () {
    Future<FakeCore> start(
      WidgetTester tester, {
      bool vpnOn = true,
      bool? installed = false,
      List<Machine>? machines,
    }) async {
      final core = FakeCore()..caInstalled = installed;
      if (machines != null) {
        core.onMachines = () async => MachineList(machines);
      }
      await pumpApp(tester, core);
      if (vpnOn) {
        core.emit(
          const VpnEvent(VpnState(VpnPhase.on, address: '100.127.0.1')),
        );
        await settle(tester);
      }
      return core;
    }

    Future<void> fromMenu(WidgetTester tester, [String machine = 'nas']) async {
      await tester.tap(find.byTooltip('Actions for $machine'));
      await settle(tester);
      await tester.tap(find.text('Open in browser'));
      await settle(tester);
    }

    Iterable<String> opened(FakeCore core) =>
        core.calls.where((c) => c.startsWith('browser.open'));

    for (final (installed, scheme) in const [
      (false, 'http'),
      (true, 'https'),
    ]) {
      testWidgets('the menu opens the machine page over $scheme', (
        tester,
      ) async {
        final core = await start(tester, installed: installed);
        await fromMenu(tester);
        expect(opened(core), ['browser.open $scheme://nas.example.test']);
        expect(find.byType(BottomSheet), findsNothing);
      });
    }

    Future<void> details(WidgetTester tester) async {
      await tester.tap(find.byTooltip('Actions for nas'));
      await settle(tester);
      await tester.tap(find.text('Details'));
      await settle(tester);
    }

    testWidgets('the details have the button', (tester) async {
      final core = await start(tester);
      await details(tester);
      await tester.tap(find.widgetWithText(FilledButton, 'Open in browser'));
      await settle(tester);
      expect(opened(core), ['browser.open http://nas.example.test']);
    });

    testWidgets('with the VPN off it says so and turns it on from there', (
      tester,
    ) async {
      final core = await start(tester, vpnOn: false);
      await details(tester);
      await tester.tap(find.widgetWithText(FilledButton, 'Open in browser'));
      await settle(tester);
      expect(find.text('The VPN is off'), findsOneWidget);
      // The sheet's own button, over the details' one.
      VoidCallback? go() => tester
          .widget<FilledButton>(
            find.widgetWithText(FilledButton, 'Open in browser').last,
          )
          .onPressed;
      expect(go(), isNull);
      expect(opened(core), isEmpty);
      await tester.tap(find.text('Turn on VPN'));
      await settle(tester);
      expect(find.text('Turn on the VPN'), findsOneWidget);
      await tester.tap(find.text('Turn on'));
      await settle(tester);
      core.emit(const VpnEvent(VpnState(VpnPhase.on, address: '100.127.0.1')));
      await settle(tester);
      expect(find.text('The VPN is off'), findsNothing);
      await tester.tap(
        find.widgetWithText(FilledButton, 'Open in browser').last,
      );
      await settle(tester);
      expect(opened(core), ['browser.open http://nas.example.test']);
    });

    testWidgets('an offline machine says why', (tester) async {
      final core = await start(
        tester,
        machines: const [
          Machine(
            id: 'm2',
            alias: 'laptop',
            online: false,
            dnsName: 'laptop.example.test',
          ),
        ],
      );
      await fromMenu(tester, 'laptop');
      expect(find.text('laptop is offline'), findsOneWidget);
      expect(opened(core), isEmpty);
    });
  });

  const running = [
    TerminalRow(
      id: 'build',
      name: 'build',
      machineId: 'm1',
      machine: 'nas',
      named: true,
      state: 'detached',
      running: 'make',
    ),
    TerminalRow(
      id: 'gone',
      name: 'gone',
      machineId: 'm2', // offline
      machine: 'laptop',
      state: 'unavailable',
    ),
  ];

  testWidgets('one tap on Home is back in a running terminal', (tester) async {
    final core = FakeCore()..terminals = running;
    await pumpApp(tester, core);
    expect(find.text('Open terminals'), findsOneWidget);
    expect(find.text('nas · make'), findsOneWidget);
    expect(find.text('gone'), findsNothing); // it cannot be opened now
    await tester.tap(find.text('build'));
    await settle(tester);
    expect(core.calls, contains('terminal.open build'));
    // Its name was known: the machine is not asked for its sessions as well.
    expect(core.calls, isNot(contains('terminal.sessions')));
  });

  testWidgets('See all shows every terminal in the console’s words', (
    tester,
  ) async {
    await pumpApp(tester, FakeCore()..terminals = running);
    await tester.tap(find.text('See all'));
    await settle(tester);
    expect(dotSaying('Idle'), findsOneWidget);
    // A terminal row has no menu: its dot says the word on a tap.
    await tester.tap(
      find.descendant(of: dotSaying('Idle'), matching: find.byType(StatusDot)),
    );
    await settle(tester);
    expect(find.text('Idle'), findsOneWidget);
    expect(find.textContaining('make'), findsOneWidget);
    expect(find.textContaining('Machine offline'), findsOneWidget);
    expect(find.text('New terminal'), findsOneWidget);
  });

  testWidgets('the server’s order is kept, in use before the machine answers', (
    tester,
  ) async {
    final core = FakeCore()
      ..terminals = [
        const TerminalRow(
          id: 'vim',
          name: 'vim',
          named: true,
          machineId: 'm1',
          machine: 'nas',
          state: 'attached',
        ),
        running[0],
        running[1],
      ];
    await pumpApp(tester, core);
    // Home's cards, with the dot the list has.
    expect(
      tester.getTopLeft(find.text('vim')).dx,
      lessThan(tester.getTopLeft(find.text('build')).dx),
    );
    expect(dotSaying('In use'), findsOneWidget);
    await tester.tap(find.text('See all'));
    await settle(tester);
    double y(String name) => tester.getTopLeft(find.text(name)).dy;
    expect(y('vim'), lessThan(y('build')));
    expect(y('build'), lessThan(y('gone')));
  });

  testWidgets('the ⋮ menu starts a new terminal, never a running one', (
    tester,
  ) async {
    final core = FakeCore()
      ..onSessions = (_) async => const [
        TerminalSession(id: 'work', name: 'work'),
      ];
    await pumpApp(tester, core);
    expect(find.byTooltip('Open terminal on nas'), findsNothing);
    for (final handle in ['h1', 'h2']) {
      await tester.tap(find.byTooltip('Actions for nas'));
      await settle(tester);
      await tester.tap(find.text('Open terminal'));
      await settle(tester);
      // With the first tab still there, the screen shows the new one.
      expect(find.text('terminal $handle'), findsOneWidget);
      await tester.pageBack();
      await settle(tester);
    }
    expect(core.calls.where((c) => c == 'terminal.open new'), hasLength(2));
    expect(find.text('2 terminals open'), findsOneWidget);
    core.emit(const TerminalEvent(handle: 'h1', phase: TerminalPhase.ended));
    await settle(tester);
    expect(find.text('1 terminal open'), findsOneWidget);
    core.emit(const TerminalEvent(handle: 'h2', phase: TerminalPhase.ended));
    await settle(tester);
    expect(find.textContaining('terminals open'), findsNothing);
    expect(find.textContaining('terminal open'), findsNothing);
  });

  testWidgets('a screen reader reaches the row’s own button', (tester) async {
    final handle = tester.ensureSemantics();
    await pumpApp(tester, FakeCore());
    expect(
      tester.getSemantics(find.byTooltip('Actions for nas')),
      isSemantics(
        isButton: true,
        hasTapAction: true,
        tooltip: 'Actions for nas',
      ),
    );
    handle.dispose();
  });

  testWidgets('New terminal asks which machine, unless only one can', (
    tester,
  ) async {
    final core = FakeCore()
      ..onMachines = () async => MachineList([nas, desk, pi]);
    await pumpApp(tester, core);
    await openDrawerTo(tester, 'Terminals');
    await tester.tap(find.text('New terminal'));
    await settle(tester);
    expect(find.text('New terminal on'), findsOneWidget);
    // One that cannot says why instead.
    await tester.tap(find.text('desk'));
    await settle(tester);
    expect(find.textContaining('open a terminal on desk'), findsOneWidget);
    await tester.tapAt(const Offset(5, 5));
    await settle(tester);
    await tester.tap(find.text('pi'));
    await settle(tester);
    expect(core.calls, contains('terminal.open new'));
  });

  testWidgets('back closes an open drawer before it changes the page', (
    tester,
  ) async {
    await pumpApp(tester, FakeCore());
    await openDrawerTo(tester, 'Tunnels');
    await tester.tap(find.byTooltip('Open navigation menu'));
    await settle(tester);
    await tester.binding.handlePopRoute();
    await settle(tester);
    expect(find.byType(Drawer), findsNothing);
    expect(find.text('Tunnels'), findsOneWidget); // the page's title
  });

  testWidgets('a tablet keeps the menu beside the page', (tester) async {
    await pumpApp(tester, FakeCore(), size: const Size(1280, 800));
    expect(find.byType(Drawer), findsOneWidget);
    expect(find.byTooltip('Open navigation menu'), findsNothing);
    await tester.tap(find.text('Tunnels'));
    await settle(tester);
    expect(find.widgetWithText(AppBar, 'Tunnels'), findsOneWidget);
    expect(find.byType(Drawer), findsOneWidget);
  });

  group('the network is used only for what is looked at', () {
    int listed(FakeCore core) =>
        core.calls.where((c) => c == 'machines.list').length;

    testWidgets('own machines are not polled: the core says when they move', (
      tester,
    ) async {
      final core = FakeCore();
      await pumpApp(tester, core);
      await tester.pump(const Duration(minutes: 5));
      expect(listed(core), 1);
      core.emit(const DataChangedEvent({'machines'}));
      await settle(tester);
      expect(listed(core), 2);
    });

    testWidgets('machines shared with you are, while Home shows', (
      tester,
    ) async {
      final core = FakeCore()
        ..onMachines = () async => MachineList([
          nas,
          const Machine(id: 's1', alias: 'build', ownerAccount: 'a2'),
        ]);
      await pumpApp(tester, core);
      await tester.pump(const Duration(seconds: 31));
      expect(listed(core), 2);
      // Under another page, or with the app in the background, nothing is read.
      await tester.tap(machineNamed('nas'));
      await settle(tester);
      await tester.pump(const Duration(minutes: 2));
      expect(listed(core), 2);
      await tester.pageBack();
      await settle(tester);
      tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.inactive);
      tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.hidden);
      tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.paused);
      await tester.pump(const Duration(minutes: 2));
      expect(listed(core), 2);
    });

    testWidgets('a list that is not on screen catches up when it is', (
      tester,
    ) async {
      final core = FakeCore();
      await pumpApp(tester, core);
      await openDrawerTo(tester, 'Tunnels');
      await openDrawerTo(tester, 'Machines');
      int read() =>
          core.calls.where((c) => c.startsWith('tunnels.list')).length;
      final before = read();
      core.emit(const DataChangedEvent({'tunnels'}));
      await settle(tester);
      expect(read(), before);
      await openDrawerTo(tester, 'Tunnels');
      expect(read(), before + 1);
    });
  });

  testWidgets('Send files from the menu says why when a machine cannot', (
    tester,
  ) async {
    final core = FakeCore()..onMachines = () async => MachineList([desk]);
    await pumpApp(tester, core);
    await tester.tap(find.byTooltip('Actions for desk'));
    await settle(tester);
    await tester.tap(find.text('Send files'));
    await settle(tester);
    expect(
      find.text('Your access rules do not let this phone send files to desk'),
      findsOneWidget,
    );
    expect(core.calls, isNot(contains('files.pick')));
  });
}
