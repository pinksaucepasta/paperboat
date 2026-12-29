import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';
import 'package:paperboat/core/files_models.dart';
import 'package:paperboat/core/models.dart';

import 'fake_core.dart';
import 'files_test.dart' show openFiles;
import 'harness.dart';

const configRequest = ConfigTeamSyncRequest(
  machineId: 'm1',
  machineName: 'nas',
  teamId: 'team_1',
  teamName: 'Acme',
  repositoryId: 'repo_1',
  repositoryName: 'dotfiles',
  branch: 'main',
);

final fileRequest = FileRequest(
  id: 'r1',
  sourceName: 'laptop',
  destinationId: 'm1',
  destinationName: 'nas',
  files: const [(name: 'invoice.pdf', size: 128)],
  fileCount: 1,
  totalBytes: 128,
  expiresAt: DateTime.now().add(const Duration(hours: 3)),
  generation: 1,
);

Future<void> openDetails(WidgetTester tester, String alias) async {
  await tester.tap(find.byTooltip('Actions for $alias'));
  await settle(tester);
  await tester.tap(find.text('Details'));
  await settle(tester);
}

void main() {
  testWidgets(
    'Waiting for you: config sync request shows on one line and Accept sends accept',
    (tester) async {
      final core = FakeCore()..configRequests = [configRequest];
      await pumpApp(tester, core);
      await openFiles(tester);

      expect(find.text('Waiting for you'), findsOneWidget);
      final title = tester.widget<Text>(
        find.text('Your team wants to sync its config here'),
      );
      expect(title.maxLines, 1);
      expect(title.overflow, TextOverflow.ellipsis);
      final details = tester.widget<Text>(find.text('nas · Acme · dotfiles'));
      expect(details.maxLines, 1);
      expect(details.overflow, TextOverflow.ellipsis);
      expect(find.text('Decline'), findsOneWidget);
      expect(find.text('Accept'), findsOneWidget);

      await tester.tap(find.text('Accept'));
      await settle(tester);
      expect(
        core.calls,
        contains('configSync.answerTeamRequest m1 repo_1 accept'),
      );
      expect(find.text('Accepted'), findsOneWidget);
      expect(find.text('Waiting for you'), findsNothing);
    },
  );

  testWidgets('config sync request Decline sends decline', (tester) async {
    final core = FakeCore()..configRequests = [configRequest];
    await pumpApp(tester, core);
    await openFiles(tester);

    await tester.tap(find.text('Decline'));
    await settle(tester);
    expect(
      core.calls,
      contains('configSync.answerTeamRequest m1 repo_1 decline'),
    );
    expect(find.text('Declined'), findsOneWidget);
    expect(find.text('Waiting for you'), findsNothing);
  });

  testWidgets('a config sync conflict shows the message and reloads', (
    tester,
  ) async {
    final core = FakeCore()
      ..configRequests = [configRequest]
      ..configAnswerError = failure('conflict', 'The team request changed.');
    await pumpApp(tester, core);
    await openFiles(tester);
    final before = core.calls
        .where((c) => c == 'configSync.teamRequests')
        .length;

    await tester.tap(find.text('Accept'));
    await settle(tester);
    expect(find.text('The team request changed.'), findsOneWidget);
    expect(
      core.calls.where((c) => c == 'configSync.teamRequests').length,
      before + 1,
    );
  });

  testWidgets('a failed load of config requests does not hide file requests', (
    tester,
  ) async {
    final core = FakeCore()
      ..requests = [fileRequest]
      ..configRequestsError = failure('server', 'Unavailable');
    await pumpApp(tester, core);
    await openFiles(tester);

    expect(find.text('Waiting for you'), findsOneWidget);
    expect(find.text('invoice.pdf'), findsOneWidget);
    expect(find.text('Your team wants to sync its config here'), findsNothing);
  });

  testWidgets('drawer badge counts config sync requests with file requests', (
    tester,
  ) async {
    final core = FakeCore()
      ..requests = [fileRequest]
      ..configRequests = [configRequest];
    await pumpApp(tester, core);

    await tester.tap(find.byTooltip('Open navigation menu'));
    await settle(tester);
    expect(
      find.descendant(of: find.byType(Drawer), matching: find.text('2')),
      findsOneWidget,
    );
  });

  testWidgets(
    'Stop syncing shows on own machine while syncing and sends the version',
    (tester) async {
      final core = FakeCore()
        ..onMachines = () async => MachineList([nas])
        ..configStatuses = {'m1': (syncing: true, version: 5)};
      await pumpApp(tester, core);
      await openDetails(tester, 'nas');

      expect(find.text('Stop syncing'), findsOneWidget);
      await tester.tap(find.text('Stop syncing'));
      await settle(tester);
      expect(find.text('Stop syncing nas?'), findsOneWidget);
      expect(find.text('Files already on it stay.'), findsOneWidget);

      await tester.tap(find.widgetWithText(TextButton, 'Cancel'));
      await settle(tester);
      expect(core.calls.where((c) => c.startsWith('configSync.stop')), isEmpty);
      expect(find.text('Stop syncing'), findsOneWidget);

      await tester.tap(find.text('Stop syncing'));
      await settle(tester);
      await tester.tap(
        find.descendant(
          of: find.byType(AlertDialog),
          matching: find.text('Stop syncing'),
        ),
      );
      await settle(tester);
      expect(core.calls, contains('configSync.stop m1 5'));
      expect(find.text('Stop syncing'), findsNothing);
    },
  );

  testWidgets('Stop syncing is hidden when off, 404 or failing', (
    tester,
  ) async {
    for (final (statuses, error) in [
      (<String, ({bool syncing, int version})>{
        'm1': (syncing: false, version: 2),
      }, null),
      (<String, ({bool syncing, int version})>{}, failure('not_found', 'Gone')),
      (<String, ({bool syncing, int version})>{}, failure('server', 'Down')),
    ]) {
      final core = FakeCore()
        ..onMachines = () async => MachineList([nas])
        ..configStatuses = statuses
        ..configStatusError = error;
      await pumpApp(tester, core);
      await openDetails(tester, 'nas');
      expect(find.text('Stop syncing'), findsNothing);
      await tester.tapAt(const Offset(5, 5));
      await settle(tester);
    }
  });

  testWidgets('Stop syncing is not checked on team, shared or phone machines', (
    tester,
  ) async {
    const teamBox = Machine(
      id: 'm_team',
      alias: 'team-box',
      online: true,
      teamOwned: true,
    );
    const sharedBox = Machine(
      id: 'm_other',
      alias: 'other-box',
      online: true,
      ownerAccount: 'a2',
    );
    const phoneBox = Machine(
      id: 'm_phone',
      alias: 'phone-box',
      online: true,
      phone: PhoneInfo(),
    );
    final core = FakeCore()
      ..onMachines = () async => const MachineList([
        teamBox,
        sharedBox,
        phoneBox,
      ])
      ..configStatuses = {
        'm_team': (syncing: true, version: 1),
        'm_other': (syncing: true, version: 1),
        'm_phone': (syncing: true, version: 1),
      };
    await pumpApp(tester, core);
    for (final alias in ['team-box', 'other-box', 'phone-box']) {
      await openDetails(tester, alias);
      expect(find.text('Stop syncing'), findsNothing);
      await tester.tapAt(const Offset(5, 5));
      await settle(tester);
    }
    expect(
      core.calls.where((c) => c.startsWith('configSync.status')),
      isEmpty,
    );
  });
}
