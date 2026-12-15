import 'dart:async';

import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:paperboat/core/events.dart';
import 'package:paperboat/core/models.dart';
import 'package:paperboat/widgets/skeleton.dart';

import 'fake_core.dart';
import 'harness.dart';

void main() {
  testWidgets('lists machines with status words, names and addresses', (
    tester,
  ) async {
    await pumpApp(tester, FakeCore());
    expect(find.text('nas'), findsOneWidget);
    expect(find.text('Connected'), findsOneWidget);
    expect(find.text('nas.example.test'), findsOneWidget);
    expect(find.text('Linux'), findsOneWidget);
    expect(find.text('laptop'), findsOneWidget);
    expect(find.text('Last seen 3 h ago'), findsOneWidget);
  });

  testWidgets('shows placeholders while the list loads', (tester) async {
    final core = FakeCore()..onMachines = () => Completer<MachineList>().future;
    await pumpApp(tester, core);
    expect(find.byType(Skeleton), findsWidgets);
    expect(find.text('nas'), findsNothing);
  });

  testWidgets('an empty account is told how to add a machine', (tester) async {
    final core = FakeCore()..onMachines = () async => const MachineList([]);
    await pumpApp(tester, core);
    expect(find.text('Add your first machine'), findsOneWidget);
    expect(
      find.text('Run one command on a computer to add it.'),
      findsOneWidget,
    );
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
    expect(find.text('No machines match these filters'), findsOneWidget);

    await tester.tap(find.byTooltip('Clear search'));
    await settle(tester);
    expect(find.text('nas'), findsOneWidget);
    expect(find.text('laptop'), findsOneWidget);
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

  testWidgets('a tablet gets a navigation rail instead of a bottom bar', (
    tester,
  ) async {
    await pumpApp(tester, FakeCore(), size: tablet);
    expect(find.byType(NavigationRail), findsOneWidget);
    expect(find.byType(NavigationBar), findsNothing);
  });

  testWidgets('a phone gets the bottom bar with four tabs', (tester) async {
    await pumpApp(tester, FakeCore());
    expect(find.byType(NavigationBar), findsOneWidget);
    for (final label in ['Machines', 'Files', 'VPN', 'Settings']) {
      expect(find.text(label), findsWidgets);
    }
  });

  testWidgets('tapping a machine opens its terminal at once', (tester) async {
    final core = FakeCore();
    await pumpApp(tester, core);
    await tester.tap(find.text('nas'));
    await settle(tester);
    expect(core.calls, contains('terminal.open new'));
    expect(find.text('terminal h1'), findsOneWidget);
  });

  testWidgets('a machine already running a session resumes its newest', (
    tester,
  ) async {
    final core = FakeCore()
      ..onSessions = (_) async => [
        TerminalSession(
          id: 'old',
          name: 'old',
          createdAt: DateTime(2026, 12, 1),
        ),
        TerminalSession(
          id: 'new',
          name: 'new',
          createdAt: DateTime(2026, 12, 14),
        ),
      ];
    await pumpApp(tester, core);
    await tester.tap(find.text('nas'));
    await settle(tester);
    expect(core.calls, contains('terminal.open new'));
    expect(core.calls, isNot(contains('terminal.open old')));
  });

  testWidgets('a machine with terminals open on this device says so', (
    tester,
  ) async {
    await pumpApp(tester, FakeCore());
    expect(find.text('1 terminal open'), findsNothing);
    await tester.tap(find.text('nas'));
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
      find.text('Access rules do not let this device open a terminal on desk'),
      findsOneWidget,
    );
    expect(
      find.text('Access rules do not let this device receive files on desk'),
      findsOneWidget,
    );
    expect(
      find.text(
        'An owner or admin can change the access rules in the console.',
      ),
      findsNWidgets(2),
    );
    expect(find.text('Open terminal'), findsNothing);
    expect(find.text('Send files'), findsNothing);
  });

  testWidgets('a machine that is not set up for files says to update it', (
    tester,
  ) async {
    final core = FakeCore()..onMachines = () async => MachineList([pi]);
    await pumpApp(tester, core);
    await tester.tap(find.byTooltip('Actions for pi'));
    await settle(tester);
    await tester.tap(find.text('Details'));
    await settle(tester);
    expect(find.text('Open terminal'), findsOneWidget);
    expect(
      find.text('Paperboat on pi cannot receive files yet'),
      findsOneWidget,
    );
    expect(find.text('Install or update Paperboat on pi.'), findsOneWidget);
    expect(find.text('Send files'), findsNothing);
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
      'Details',
      'Copy name',
    ]) {
      expect(find.text(item), findsOneWidget);
    }
    await tester.tapAt(const Offset(5, 5));
    await settle(tester);
    expect(find.text('Open in browser'), findsNothing);

    await tester.longPress(find.text('nas'));
    await settle(tester);
    expect(find.text('Open in browser'), findsOneWidget);
  });

  testWidgets('Details shows the sessions, names and Open in browser', (
    tester,
  ) async {
    final core = FakeCore()
      ..onSessions = (_) async => const [
        TerminalSession(id: 'work', name: 'work', attached: 1),
      ];
    await pumpApp(tester, core);
    await tester.tap(find.byTooltip('Actions for nas'));
    await settle(tester);
    await tester.tap(find.text('Details'));
    await settle(tester);
    expect(find.text('Open terminal'), findsOneWidget);
    expect(find.text('work'), findsOneWidget);
    expect(find.text('1 viewing'), findsOneWidget);
    expect(find.text('Send files'), findsOneWidget);
    expect(find.text('Open in browser'), findsOneWidget);
    await tester.scrollUntilVisible(find.text('127.100.0.5'), 200);
    expect(find.text('127.100.0.5'), findsOneWidget);
    expect(find.text('100.127.0.5'), findsOneWidget);
    await tester.scrollUntilVisible(find.text('work'), -200);

    await tester.tap(find.text('work'));
    await settle(tester);
    expect(core.calls, contains('terminal.open work'));
  });

  group('previews, tunnels and sessions on a machine', () {
    Future<void> openDetails(WidgetTester tester, FakeCore core) async {
      await pumpApp(tester, core);
      await tester.tap(find.byTooltip('Actions for nas'));
      await settle(tester);
      await tester.tap(find.text('Details'));
      await settle(tester);
    }

    testWidgets('lists them and opens each at its https address', (
      tester,
    ) async {
      final core = FakeCore()
        ..onLinks = (_) async => const MachineLinks(
          previews: [
            PreviewLink(
              id: 'p1',
              url: 'https://p1.preview.example.test',
              target: 'localhost:3000',
              state: 'active',
            ),
          ],
          tunnels: [
            TunnelLink(
              id: 't1',
              name: 'api',
              url: 'https://api.tunnel.example.test',
              state: 'active',
            ),
          ],
        );
      await openDetails(tester, core);
      expect(core.calls, contains('machines.links m1'));
      await tester.scrollUntilVisible(
        find.text('p1.preview.example.test'),
        200,
      );
      expect(find.text('localhost:3000'), findsOneWidget);
      await tester.tap(find.text('p1.preview.example.test'));
      await settle(tester);
      expect(
        core.calls,
        contains('browser.open https://p1.preview.example.test'),
      );

      await tester.scrollUntilVisible(find.text('api'), 200);
      expect(find.text('api.tunnel.example.test'), findsOneWidget);
      await tester.tap(find.text('api'));
      await settle(tester);
      expect(
        core.calls,
        contains('browser.open https://api.tunnel.example.test'),
      );
      expect(
        find.text(
          'Start or stop previews and tunnels from a computer or the console.',
        ),
        findsOneWidget,
      );
    });

    testWidgets('each empty list says so', (tester) async {
      await openDetails(tester, FakeCore());
      await tester.scrollUntilVisible(find.text('Tunnels'), 200);
      expect(
        find.text('No previews are running on this machine.'),
        findsOneWidget,
      );
      expect(find.text('This machine has no tunnels.'), findsOneWidget);
    });

    testWidgets('a failed load shows the core message and Retry loads again', (
      tester,
    ) async {
      const message =
          'Paperboat could not list previews. Check the connection. '
          'Support reference: support_ab12.';
      final core = FakeCore()
        ..onLinks = (_) async => throw failure('network', message);
      await openDetails(tester, core);
      await tester.scrollUntilVisible(find.text('Tunnels'), 200);
      expect(find.text(message), findsNWidgets(2));

      core.onLinks = (_) async => const MachineLinks();
      await tester.tap(find.text('Retry').first);
      await settle(tester);
      expect(core.calls.where((c) => c == 'machines.links m1').length, 2);
      expect(find.text(message), findsNothing);
    });

    testWidgets('a machine that is offline still lists them', (tester) async {
      final core = FakeCore();
      await pumpApp(tester, core);
      await tester.tap(find.text('laptop'));
      await settle(tester);
      expect(core.calls, contains('machines.links m2'));
    });

    testWidgets('a session shows the title its program set', (tester) async {
      final core = FakeCore()
        ..onSessions = (_) async => const [
          TerminalSession(
            id: 'work',
            name: 'work',
            attached: 1,
            title: 'vim notes.md',
          ),
        ];
      await openDetails(tester, core);
      expect(find.text('vim notes.md'), findsOneWidget);
    });
  });

  testWidgets('Copy name copies the machine name', (tester) async {
    await pumpApp(tester, FakeCore());
    await tester.tap(find.byTooltip('Actions for nas'));
    await settle(tester);
    await tester.tap(find.text('Copy name'));
    await settle(tester);
    expect(find.text('Copied name'), findsOneWidget);
  });

  group('Open in browser', () {
    Future<FakeCore> openSheet(
      WidgetTester tester, {
      bool vpnOn = true,
      bool? installed = false,
    }) async {
      final core = FakeCore()..caInstalled = installed;
      await pumpApp(tester, core);
      if (vpnOn) {
        core.emit(
          const VpnEvent(VpnState(VpnPhase.on, address: '100.127.0.1')),
        );
        await settle(tester);
      }
      await tester.tap(find.byTooltip('Actions for nas'));
      await settle(tester);
      await tester.tap(find.text('Open in browser'));
      await settle(tester);
      return core;
    }

    testWidgets('lists the published ports and opens http by default', (
      tester,
    ) async {
      final core = await openSheet(tester);
      expect(find.text('Open nas in the browser'), findsOneWidget);
      expect(find.text('3000.nas.example.test'), findsOneWidget);
      expect(find.text('grafana.example.test'), findsOneWidget);
      expect(find.text('8080.nas.example.test'), findsOneWidget);
      expect(find.textContaining('Opens over http'), findsOneWidget);

      await tester.tap(find.text('3000.nas.example.test'));
      await settle(tester);
      expect(core.calls, contains('browser.open http://3000.nas.example.test'));
      expect(find.text('Open nas in the browser'), findsNothing);
    });

    testWidgets('opens https once the certificate is installed', (
      tester,
    ) async {
      final core = await openSheet(tester, installed: true);
      expect(find.text('Opens over https'), findsOneWidget);
      await tester.tap(find.text('8080.nas.example.test'));
      await settle(tester);
      expect(
        core.calls,
        contains('browser.open https://8080.nas.example.test'),
      );
    });

    testWidgets('with the VPN off it says so and turns it on from there', (
      tester,
    ) async {
      final core = await openSheet(tester, vpnOn: false);
      expect(find.text('The VPN is off'), findsOneWidget);
      await tester.tap(find.text('3000.nas.example.test'));
      await settle(tester);
      expect(core.calls.where((c) => c.startsWith('browser.open')), isEmpty);

      await tester.tap(find.text('Turn on VPN'));
      await settle(tester);
      expect(find.text('Turn on the VPN'), findsOneWidget);
    });

    testWidgets('a machine with no published ports says how to add one', (
      tester,
    ) async {
      await pumpApp(tester, FakeCore());
      await tester.tap(find.byTooltip('Actions for laptop'));
      await settle(tester);
      await tester.tap(find.text('Open in browser'));
      await settle(tester);
      expect(find.text('laptop has no published ports'), findsOneWidget);
      expect(
        find.text('Publish a port in the console to open it here.'),
        findsOneWidget,
      );
    });

    testWidgets('the sheet offers the certificate steps', (tester) async {
      await openSheet(tester);
      await tester.tap(find.text('Set up HTTPS'));
      await settle(tester);
      expect(find.text('Certificate not installed'), findsOneWidget);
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
      find.text('Access rules do not let this device receive files on desk'),
      findsOneWidget,
    );
    expect(core.calls, isNot(contains('files.pick')));
  });
}
