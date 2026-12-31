import 'dart:async';

import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:paperboat/core/events.dart';
import 'package:paperboat/core/models.dart';
import 'package:paperboat/state/machines_model.dart';
import 'package:paperboat/ui/workspace_switcher.dart';

import 'fake_core.dart';
import 'harness.dart';

FakeCore coreIn(Workspace current, {List<Workspace>? items}) => FakeCore()
  ..state = CoreState(
    signedIn: true,
    account: ada,
    vpn: VpnState.off,
    workspace: current,
  )
  ..workspaceCurrent = current.id
  ..workspaceItems = items ?? [personal, acme, globex];

final inSheet = find.byType(BottomSheet);

/// [text] inside the open list of workspaces.
Finder row(String text) =>
    find.descendant(of: inSheet, matching: find.text(text));

int count(FakeCore core, String call) =>
    core.calls.where((c) => c == call).length;

Future<void> openSwitcher(WidgetTester tester) async {
  await tester.tap(find.byTooltip('Open navigation menu'));
  await settle(tester);
  await tester.tap(find.byType(WorkspaceTile));
  await settle(tester);
}

Future<void> choose(WidgetTester tester, String name) async {
  await tester.tap(row(name));
  await settle(tester);
}

void main() {
  testWidgets('a notice opens its terminal in the workspace it is in', (
    tester,
  ) async {
    final core = coreIn(personal);
    final models = await pumpApp(tester, core);
    OpenTerminalEvent wanted(String machine) => OpenTerminalEvent(
      machineId: machine,
      sessionId: 'ts_9',
      name: 'api',
      workspace: acme.id,
    );
    core.emit(wanted(models.machines.machines.first.id));
    await settle(tester);
    await settle(tester);
    expect(core.calls, contains('workspace.set ${acme.id}'));
    expect(core.calls, contains('terminal.open ts_9'));

    // One whose machine is gone is said, not kept for a later switch.
    core.emit(wanted('gone'));
    await settle(tester);
    expect(find.text('That terminal is no longer available.'), findsOneWidget);
    expect(models.terminalWanted.value, isNull);
  });

  testWidgets('the drawer header shows the workspace in use', (tester) async {
    await pumpApp(tester, coreIn(acme));
    await tester.tap(find.byTooltip('Open navigation menu'));
    await settle(tester);
    final tile = find.byType(WorkspaceTile);
    expect(
      find.descendant(of: tile, matching: find.text('Acme')),
      findsOneWidget,
    );
    expect(
      find.descendant(of: tile, matching: find.text('Team')),
      findsOneWidget,
    );
    expect(inSheet, findsNothing);
  });

  testWidgets('a core that names no workspace shows Personal', (tester) async {
    await pumpApp(tester, FakeCore());
    await tester.tap(find.byTooltip('Open navigation menu'));
    await settle(tester);
    expect(
      find.descendant(
        of: find.byType(WorkspaceTile),
        matching: find.text('Personal'),
      ),
      findsWidgets,
    );
  });

  // Before the fix nothing loaded the list after a sign-in (only a cold start seeded `current`), so the tile stayed
  // empty: `current` was null and nothing but the tile itself opens the sheet that loads.
  Future<void> signInFresh(WidgetTester tester) async {
    await tester.tap(find.text('Sign in'));
    await settle(tester);
  }

  FakeCore signedOutIn(Workspace current) =>
      coreIn(current)
        ..state = const CoreState(signedIn: false, vpn: VpnState.off);

  Finder inTile(String text) => find.descendant(
    of: find.byType(WorkspaceTile),
    matching: find.text(text),
  );

  testWidgets('a fresh sign-in shows the workspace in use', (tester) async {
    await pumpApp(tester, signedOutIn(acme));
    await signInFresh(tester);
    await tester.tap(find.byTooltip('Open navigation menu'));
    await settle(tester);
    expect(inTile('Acme'), findsOneWidget);
  });

  testWidgets('signing out and in again shows the workspace in use', (
    tester,
  ) async {
    final core = coreIn(acme);
    final models = await pumpApp(tester, core);
    await models.signOut();
    await settle(tester);
    await signInFresh(tester);
    await tester.tap(find.byTooltip('Open navigation menu'));
    await settle(tester);
    expect(inTile('Acme'), findsOneWidget);
  });

  testWidgets('a failed list shows an error with Retry, and Retry loads it', (
    tester,
  ) async {
    final core = signedOutIn(acme)
      ..workspacesError = failure('network', 'No connection.');
    await pumpApp(tester, core);
    await signInFresh(tester);
    await tester.tap(find.byTooltip('Open navigation menu'));
    await settle(tester);
    expect(inTile('Couldn’t load workspaces.'), findsOneWidget);
    expect(inTile('Retry'), findsOneWidget);

    core.workspacesError = null;
    await tester.tap(inTile('Retry'));
    await settle(tester);
    expect(inTile('Acme'), findsOneWidget);
    expect(inTile('Retry'), findsNothing);
  });

  testWidgets('choosing another workspace switches and loads its lists', (
    tester,
  ) async {
    final core = coreIn(personal);
    final models = await pumpApp(tester, core);
    await openDrawerTo(tester, 'Terminals');
    expect(find.textContaining('Search machines'), findsNothing);
    final cacheScope = models.pages.scope;
    final machines = count(core, 'machines.list');
    final inbox = count(core, 'inbox.list');

    await openSwitcher(tester);
    expect(row('Owner'), findsOneWidget);
    expect(row('Admin'), findsOneWidget);
    await choose(tester, 'Acme');

    expect(core.calls, contains('workspace.set w1'));
    // The old workspace's list pages are gone from the cache.
    expect(models.pages.scope, greaterThan(cacheScope));
    expect(count(core, 'machines.list'), machines + 1);
    expect(count(core, 'inbox.list'), inbox + 1);
    // Back at Home with nothing of the old workspace open.
    expect(inSheet, findsNothing);
    expect(find.byType(Drawer), findsNothing);
    expect(find.textContaining('Search machines'), findsOneWidget);
  });

  testWidgets('the core’s message after a switch shows as a message', (
    tester,
  ) async {
    const gone =
        'Your saved workspace is no longer available; showing Personal';
    final core = coreIn(acme);
    core.onSetWorkspace = (id) async {
      core.emit(WorkspaceEvent(id: id, name: 'Personal', message: gone));
      return personal;
    };
    await pumpApp(tester, core);
    await openSwitcher(tester);
    await choose(tester, 'Personal');
    expect(find.text(gone), findsOneWidget);
  });

  testWidgets('a switch whose event never comes still completes', (
    tester,
  ) async {
    final core = coreIn(personal);
    core.onSetWorkspace = (_) async => acme;
    final models = await pumpApp(tester, core);
    final machines = count(core, 'machines.list');
    await openSwitcher(tester);
    await choose(tester, 'Acme');
    expect(find.byType(LinearProgressIndicator), findsOneWidget);
    expect(count(core, 'machines.list'), machines);

    await tester.pump(const Duration(seconds: 11));
    await settle(tester);
    expect(models.workspace.current?.name, 'Acme');
    expect(count(core, 'machines.list'), machines + 1);
    expect(inSheet, findsNothing);
  });

  testWidgets('search narrows hundreds of workspaces by name', (tester) async {
    final many = [
      personal,
      for (var i = 0; i < 300; i++)
        Workspace(id: 't$i', name: 'Team $i', kind: 'team', role: 'member'),
    ];
    await pumpApp(tester, coreIn(personal, items: many));
    await openSwitcher(tester);
    // Only the rows in view are built.
    final built = find.descendant(of: inSheet, matching: find.byType(ListTile));
    expect(built.evaluate().length, lessThan(30));

    final field = find.descendant(
      of: inSheet,
      matching: find.byType(TextField),
    );
    await tester.enterText(field, 'team 299');
    await settle(tester);
    expect(row('Team 299'), findsOneWidget);
    expect(row('Team 1'), findsNothing);

    await tester.enterText(field, 'zzz');
    await settle(tester);
    expect(find.text('No workspace matches “zzz”'), findsOneWidget);
  });

  testWidgets('a team that needs SSO says so and the refusal shows', (
    tester,
  ) async {
    final core = coreIn(personal);
    await pumpApp(tester, core);
    await openSwitcher(tester);
    expect(row('Needs SSO sign-in'), findsOneWidget);

    await choose(tester, 'Globex');
    expect(core.calls, contains('workspace.set w2'));
    expect(find.text(ssoFirst), findsOneWidget);
    expect(inSheet, findsOneWidget);

    // The drawer's own Console row is behind the sheet; this one is the sheet's.
    await tester.tap(row('Open console'));
    await settle(tester);
    expect(core.calls, contains('browser.open ${core.consoleAddress}/'));
  });

  testWidgets('another refusal shows the core’s message', (tester) async {
    final core = coreIn(personal);
    core.onSetWorkspace = (_) async =>
        throw failure('not_found', 'That team no longer exists.');
    await pumpApp(tester, core);
    await openSwitcher(tester);
    await choose(tester, 'Acme');
    expect(find.text('That team no longer exists.'), findsOneWidget);
    // Not in the sheet: the drawer's Console row behind it is another thing.
    expect(row('Open console'), findsNothing);
    // The list is usable again.
    expect(row('Acme'), findsOneWidget);
  });

  testWidgets('it lays out at 360 dp with text scaled to 1.3', (tester) async {
    const name = 'A very long team name that goes on and on and on';
    const long = Workspace(id: 'l1', name: name, kind: 'team', role: 'billing');
    const longSso = Workspace(
      id: 'l2',
      name: 'Another $name',
      kind: 'team',
      role: 'member',
      ssoRequired: true,
    );
    final core = coreIn(long, items: [personal, long, longSso]);
    await pumpApp(tester, core, textScale: 1.3);
    await tester.tap(find.byTooltip('Open navigation menu'));
    await settle(tester);
    expect(tester.takeException(), isNull);

    await tester.tap(find.byType(WorkspaceTile));
    await settle(tester);
    expect(tester.takeException(), isNull);

    await choose(tester, longSso.name);
    expect(find.text(ssoFirst), findsOneWidget);
    expect(tester.takeException(), isNull);
  });

  const machinesFailed =
      'Paperboat could not load your machines. Check the connection and try '
      'again.';

  testWidgets('a switch whose machines cannot load still switches', (
    tester,
  ) async {
    final core = coreIn(personal);
    core.onSetWorkspace = (id) async {
      // The core switches, sends the event, then fails loading the machines.
      core.onMachines = () async => throw failure('network', machinesFailed);
      core.emit(WorkspaceEvent(id: id, name: 'Acme', error: machinesFailed));
      throw failure('network', machinesFailed);
    };
    final models = await pumpApp(tester, core);
    await openSwitcher(tester);
    await choose(tester, 'Acme');
    expect(models.workspace.current?.name, 'Acme');
    expect(inSheet, findsNothing);
    expect(find.textContaining('Search machines'), findsOneWidget);
    expect(find.text(machinesFailed), findsWidgets);
  });

  testWidgets('an error that arrives before the event ends at Home too', (
    tester,
  ) async {
    final core = coreIn(personal);
    core.onSetWorkspace = (id) async {
      Timer(
        const Duration(milliseconds: 100),
        () => core.emit(
          WorkspaceEvent(id: id, name: 'Acme', error: machinesFailed),
        ),
      );
      throw failure('network', machinesFailed);
    };
    final models = await pumpApp(tester, core);
    await openSwitcher(tester);
    await choose(tester, 'Acme');
    expect(models.workspace.current?.name, 'Acme');
    expect(inSheet, findsNothing);
    expect(find.text(machinesFailed), findsOneWidget);
  });

  testWidgets('transfers the core cancelled stay, with its reason', (
    tester,
  ) async {
    const why = 'Switched to Acme; start this transfer again there.';
    final core = coreIn(personal);
    await pumpApp(tester, core);
    core.emit(
      const TransferEvent(
        Transfer(
          id: 't1',
          machineId: 'm1',
          name: 'photo.jpg',
          size: 2048,
          phase: TransferPhase.cancelled,
          message: why,
        ),
      ),
    );
    core.emit(const WorkspaceEvent(id: 'w1', name: 'Acme'));
    await settle(tester);
    await openDrawerTo(tester, 'Files');
    expect(find.text('photo.jpg'), findsOneWidget);
    expect(find.text(why), findsOneWidget);
  });

  testWidgets('a late reply from the old workspace is dropped', (tester) async {
    final core = coreIn(personal);
    final models = await pumpApp(tester, core);
    // A refresh asked in Personal is still on its way when the switch happens.
    final stale = Completer<MachineList>();
    core.onMachines = () => stale.future;
    unawaited(models.machines.load(silent: true));
    core.onMachines = () async => MachineList([desk]);
    await openSwitcher(tester);
    await choose(tester, 'Acme');
    expect(find.text('desk'), findsOneWidget);

    stale.complete(MachineList([nas]));
    await settle(tester);
    expect(models.machines.machines.map((m) => m.alias), ['desk']);
    expect(find.text('nas'), findsNothing);
    expect(find.text('desk'), findsOneWidget);
  });

  Future<void> openNasTerminal(WidgetTester tester) async {
    await tester.tap(machineNamed('nas'));
    await settle(tester);
    await tester.tap(find.text('New terminal'));
    await settle(tester);
  }

  testWidgets('open terminals closed by a switch are told once at Home', (
    tester,
  ) async {
    const why = 'Switched to Acme; reopen this terminal there.';
    final core = coreIn(personal);
    await pumpApp(tester, core);
    await openNasTerminal(tester);
    core.emit(
      const TerminalEvent(
        handle: 'h1',
        phase: TerminalPhase.closed,
        message: why,
      ),
    );
    core.emit(const WorkspaceEvent(id: 'w1', name: 'Acme'));
    await settle(tester);
    expect(find.textContaining('Search machines'), findsOneWidget);
    expect(find.text(why), findsOneWidget);
    expect(find.text('Terminal closed'), findsNothing);
  });

  testWidgets('without a reason from the core the note still says it', (
    tester,
  ) async {
    final core = coreIn(personal);
    await pumpApp(tester, core);
    await openNasTerminal(tester);
    core.emit(const WorkspaceEvent(id: 'w1', name: 'Acme'));
    await settle(tester);
    expect(
      find.text('Your open terminals were closed. Reopen them in Acme.'),
      findsOneWidget,
    );
  });

  testWidgets('no terminal open, no note', (tester) async {
    final core = coreIn(personal);
    await pumpApp(tester, core);
    core.emit(const WorkspaceEvent(id: 'w1', name: 'Acme'));
    await settle(tester);
    expect(find.byType(SnackBar), findsNothing);
  });

  testWidgets('a late failure from the old workspace is dropped too', (
    tester,
  ) async {
    final core = coreIn(personal);
    final models = await pumpApp(tester, core);
    final stale = Completer<MachineList>();
    core.onMachines = () => stale.future;
    unawaited(models.machines.load(silent: true));
    core.onMachines = () async => MachineList([desk]);
    await openSwitcher(tester);
    await choose(tester, 'Acme');
    expect(find.text('desk'), findsOneWidget);

    stale.completeError(failure('network', machinesFailed));
    await settle(tester);
    expect(models.machines.state, LoadState.ready);
    expect(models.machines.machines.map((m) => m.alias), ['desk']);
    expect(find.text('desk'), findsOneWidget);
    expect(find.text(machinesFailed), findsNothing);
  });

  testWidgets('a fallback says why and what failed in one message', (
    tester,
  ) async {
    const gone = 'Acme is no longer available to you, so Paperboat switched.';
    final core = coreIn(acme);
    await pumpApp(tester, core);
    core.emit(
      const WorkspaceEvent(
        id: 'w0',
        name: 'Personal',
        message: gone,
        error: machinesFailed,
      ),
    );
    await settle(tester);
    expect(find.text('$gone $machinesFailed'), findsOneWidget);
  });

  testWidgets('a conflict from machines.list is stale, not an error', (
    tester,
  ) async {
    const conflict =
        'The workspace changed while your machines were loading. '
        'Refresh the list.';
    final core = coreIn(personal);
    final models = await pumpApp(tester, core);
    core.onMachines = () async => throw failure('conflict', conflict);
    await models.machines.load();
    await settle(tester);
    expect(models.machines.state, LoadState.ready);
    expect(models.machines.error, isNull);
    expect(find.text(conflict), findsNothing);
    expect(find.text('nas'), findsOneWidget);
  });

  testWidgets('a list page read in another workspace is dropped', (
    tester,
  ) async {
    final core = coreIn(personal);
    core.terminals = [
      const TerminalRow(
        id: 's1',
        name: 'build',
        machineId: 'm1',
        machine: 'nas',
        state: 'open',
      ),
    ];
    await pumpApp(tester, core);
    await openSwitcher(tester);
    core.listStamp = 'w0'; // every page is one read before the switch
    await choose(tester, 'Acme');
    await openDrawerTo(tester, 'Terminals');
    expect(find.text('build'), findsNothing);

    core.listStamp = null;
    await openDrawerTo(tester, 'Tunnels');
    await openDrawerTo(tester, 'Terminals');
    expect(find.text('build'), findsOneWidget);
  });

  testWidgets('a terminal that cannot open during a switch is a plain note', (
    tester,
  ) async {
    const again =
        'The workspace changed while the terminal was opening. '
        'Open it again.';
    final core = coreIn(personal);
    core.openError = failure('conflict', again);
    await pumpApp(tester, core);
    await openNasTerminal(tester);
    expect(find.text(again), findsOneWidget);
    expect(find.text('Retry'), findsOneWidget);
    expect(tester.takeException(), isNull);
  });

  testWidgets('a send that cannot start during a switch is a plain note', (
    tester,
  ) async {
    const again =
        'The workspace changed while this transfer was starting. '
        'Start it again.';
    final core = coreIn(personal);
    core.sendError = failure('conflict', again);
    await pumpApp(tester, core);
    core.emit(
      const ShareEvent([LocalFile(uri: 'content://a', name: 'a.txt', size: 1)]),
    );
    await settle(tester);
    await tester.tap(find.text('nas'));
    await settle(tester);
    await tester.tap(find.text('Send to nas'));
    await settle(tester);
    expect(find.text(again), findsOneWidget);
    expect(find.textContaining('Failed'), findsNothing);
  });

  testWidgets('a team machine nobody was given says where to grant access', (
    tester,
  ) async {
    final core = coreIn(acme);
    core.onMachines = () async => MachineList([nas, desk]);
    await pumpApp(tester, core);
    await tester.tap(find.text('desk'));
    await settle(tester);
    expect(
      find.text('Acme has not given you access to open a terminal on desk'),
      findsOneWidget,
    );
    expect(
      find.text(
        'An owner or admin of Acme gives members access under Machine access '
        'on the Team page in the console.',
      ),
      findsOneWidget,
    );
  });

  testWidgets('a personal machine the rules deny names the access rules', (
    tester,
  ) async {
    final core = coreIn(personal);
    core.onMachines = () async => MachineList([nas, desk]);
    await pumpApp(tester, core);
    await tester.tap(find.text('desk'));
    await settle(tester);
    expect(
      find.text(
        'Your access rules do not let this phone open a terminal on desk',
      ),
      findsOneWidget,
    );
    expect(find.textContaining('under Access'), findsOneWidget);
  });

  const first = LocalFile(uri: 'content://a', name: 'a.txt', size: 1);
  const second = LocalFile(uri: 'content://b', name: 'b.txt', size: 2);

  testWidgets('shared files wait through a switch and go to its machines', (
    tester,
  ) async {
    final core = coreIn(personal);
    await pumpApp(tester, core);
    core.emit(const ShareEvent([first]));
    await settle(tester);
    // A second share arrives while the list of machines for the first is open.
    core.emit(const ShareEvent([second]));
    await settle(tester);
    expect(find.text('Send a.txt to'), findsOneWidget);
    expect(find.text('laptop'), findsOneWidget);

    core.onMachines = () async => MachineList([nas]);
    core.emit(const WorkspaceEvent(id: 'w1', name: 'Acme'));
    await settle(tester);
    // Both files are asked about again, now with the new workspace's machines.
    expect(find.text('Send 2 files to'), findsOneWidget);
    expect(find.text('laptop'), findsNothing);

    await tester.tap(find.text('nas'));
    await settle(tester);
    await tester.tap(find.text('Send to nas'));
    await settle(tester);
    expect(core.calls, contains('files.send m1'));
    expect(find.text('Send 2 files to'), findsNothing);
  });

  testWidgets('a file shared in during a switch is still asked about', (
    tester,
  ) async {
    final core = coreIn(personal);
    core.onSetWorkspace = (id) async {
      core.emit(const ShareEvent([first]));
      core.emit(WorkspaceEvent(id: id, name: 'Acme'));
      return acme;
    };
    final models = await pumpApp(tester, core);
    await openSwitcher(tester);
    await choose(tester, 'Acme');
    expect(models.workspace.current?.name, 'Acme');
    expect(find.text('Send a.txt to'), findsOneWidget);
    expect(find.text('nas'), findsOneWidget);
  });

  test('the contract’s workspace shapes parse', () {
    final event = CoreEvent.parse({
      'type': 'workspace',
      'id': 'w0',
      'name': 'Personal',
      'message': 'Showing Personal',
      'error': 'Could not load your machines.',
    });
    expect(event, isA<WorkspaceEvent>());
    expect((event as WorkspaceEvent).message, 'Showing Personal');
    expect(event.error, 'Could not load your machines.');

    final list = WorkspaceList.fromJson({
      'items': [
        {'id': 'w0', 'name': 'Personal', 'kind': 'personal', 'role': 'owner'},
        {'id': 'w2', 'name': 'Globex', 'kind': 'team', 'ssoRequired': true},
        {
          'id': 'w3',
          'name': 'Initech',
          'kind': 'team',
          'role': 'auditor',
          'ssoRequired': true,
          'ssoSignedIn': true,
        },
      ],
      'current': 'w0',
    });
    expect(list.current, 'w0');
    expect(
      MachineList.fromJson({'machines': [], 'workspace': 'w0'}).workspace,
      'w0',
    );
    expect(list.items.map((w) => w.detail), [
      'Owner',
      'Needs SSO sign-in',
      'Auditor',
    ]);
    final state = CoreState.fromJson({
      'signedIn': true,
      'workspace': {'id': 'w1', 'name': 'Acme', 'kind': 'team'},
    });
    expect(state.workspace?.name, 'Acme');
    // Signed out: no workspace at all.
    expect(CoreState.fromJson({'signedIn': false}).workspace, isNull);
  });
}
