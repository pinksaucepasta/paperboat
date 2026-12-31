import 'package:flutter/rendering.dart' show RenderParagraph;
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';
import 'package:paperboat/core/events.dart';
import 'package:paperboat/core/files_models.dart';
import 'package:paperboat/core/models.dart';
import 'package:paperboat/state/remote_inbox_model.dart';
import 'package:paperboat/ui/files/remote_inbox.dart';
import 'package:paperboat/ui/format.dart';
import 'package:paperboat/widgets/skeleton.dart';

import 'fake_core.dart';
import 'files_test.dart' show openFiles;
import 'harness.dart';
import 'settings_test.dart' show openSettings, reveal;

final request = FileRequest(
  id: 'r1',
  senderName: 'Ana',
  sourceName: 'laptop',
  destinationId: 'm1',
  destinationName: 'nas',
  files: const [(name: 'invoice.pdf', size: 4096), (name: 'b.txt', size: 1)],
  fileCount: 2,
  totalBytes: 4097,
  expiresAt: DateTime.now().add(const Duration(hours: 3)),
  generation: 7,
);

final files = [
  RemoteFile(
    id: 'f1',
    name: 'backup.tar',
    size: 2048,
    receivedAt: DateTime.now().subtract(const Duration(hours: 2)),
    from: 'Ana on laptop',
  ),
  const RemoteFile(id: 'f2', name: 'notes.txt', size: 12),
];

Future<void> openNasInbox(WidgetTester tester) async {
  await tester.tap(find.byTooltip('Show another Inbox'));
  await settle(tester);
  await tester.tap(
    find.descendant(of: find.byType(BottomSheet), matching: find.text('nas')),
  );
  await settle(tester);
}

Future<void> pickAction(WidgetTester tester, String file, String action) async {
  await tester.tap(find.byTooltip('Actions for $file'));
  await settle(tester);
  await tester.tap(find.text(action));
  await settle(tester);
}

void main() {
  testWidgets('Waiting for you: approve sends the request’s generation', (
    tester,
  ) async {
    final core = FakeCore()..requests = [request];
    await pumpApp(tester, core);
    await openFiles(tester);
    expect(find.text('Waiting for you'), findsOneWidget);
    expect(find.textContaining('From Ana on laptop to nas'), findsOneWidget);
    expect(find.text('invoice.pdf and 1 more'), findsOneWidget);

    await tester.tap(find.text('Approve'));
    await settle(tester);
    expect(core.calls, contains('teamInbox.decide r1 approve 7'));
    expect(find.text('Approved; it arrives in nas’s Inbox'), findsOneWidget);
    expect(find.text('Waiting for you'), findsNothing);
  });

  testWidgets('a request that changed meanwhile is re-read and says so', (
    tester,
  ) async {
    final core = FakeCore()
      ..requests = [request]
      ..decideError = failure('conflict', 'This request changed. Try again.');
    await pumpApp(tester, core);
    await openFiles(tester);
    final before = core.calls.where((c) => c == 'teamInbox.requests').length;

    await tester.tap(find.text('Decline'));
    await settle(tester);
    expect(find.text('This request changed. Try again.'), findsOneWidget);
    expect(
      core.calls.where((c) => c == 'teamInbox.requests').length,
      before + 1,
    );
  });

  testWidgets('a machine names the files the server knows only the number of', (
    tester,
  ) async {
    const unnamed = FileRequest(
      id: 'r3',
      sourceName: 'laptop',
      destinationName: 'nas',
      fileCount: 2,
      totalBytes: 2,
    );
    expect(unnamed.title, '2 files');
    final core = FakeCore()
      ..requests = [
        unnamed,
        const FileRequest(id: 'r4', fileCount: 1, totalBytes: 2),
        const FileRequest(id: 'r5', fileCount: 2, totalBytes: 1),
      ]
      ..serverTransfers = [
        const ServerTransfer(id: 's3', fileCount: 3, totalBytes: 9),
      ]
      ..fileNames = {
        for (final id in ['r3', 'r4', 'r5'])
          id: [(name: 'plan.pdf', size: 1), (name: 'b.txt', size: 1)],
      };
    await pumpApp(tester, core);
    await openFiles(tester);
    expect(core.calls, contains('teamInbox.files r3,r4,r5,s3'));
    expect(find.text('plan.pdf and 1 more'), findsOneWidget);
    // A list that is not what the sender declared says so.
    expect(
      find.text('1 file declared, but the file list differs'),
      findsOneWidget,
    );
    expect(
      find.text('2 files declared, but the file list differs'),
      findsOneWidget,
    );
    expect(find.text('3 files'), findsOneWidget);
  });

  testWidgets('a sealed request can be approved here', (tester) async {
    final core = FakeCore()
      ..requests = [
        const FileRequest(
          id: 'r2',
          sourceName: 'laptop',
          destinationName: 'nas',
          fileCount: 3,
          stored: true,
        ),
      ];
    await pumpApp(tester, core);
    await openFiles(tester);
    expect(find.text('3 files'), findsOneWidget);
    expect(find.text('Approve'), findsOneWidget);
    expect(find.text('Decline'), findsOneWidget);
  });

  testWidgets('files that wait for a phone are named and can be canceled', (
    tester,
  ) async {
    final core = FakeCore()
      ..serverTransfers = [
        const ServerTransfer(
          id: 'delivery_1',
          phoneId: 'phone_2',
          fileCount: 1,
          totalBytes: 1,
          destinationName: 'Pixel',
          holderName: 'pi',
          state: ServerTransferState.paused,
          pauseReason: 'waiting_app',
          canCancel: true,
        ),
      ]
      ..fileNames = {
        'delivery_1': [(name: 'plan.pdf', size: 1)],
      };
    await pumpApp(tester, core);
    await openFiles(tester);
    expect(find.text('plan.pdf'), findsOneWidget);
    expect(find.text('Sending to Pixel'), findsOne);
    await tester.tap(find.text('Cancel'));
    await tester.pumpAndSettle();
    expect(core.calls, contains('teamInbox.cancel delivery_1 phone_2'));
    expect(find.text('plan.pdf'), findsNothing);
  });

  testWidgets('Transfers lists the server’s paused and failed ones', (
    tester,
  ) async {
    final core = FakeCore()
      ..serverTransfers = [
        const ServerTransfer(
          id: 's1',
          files: [(name: 'big.iso', size: 4096)],
          destinationName: 'nas',
          committedBytes: 1024,
          totalBytes: 4096,
          state: ServerTransferState.paused,
          pauseReason: 'destination_offline',
        ),
        const ServerTransfer(
          id: 's2',
          files: [(name: 'old.zip', size: 1)],
          totalBytes: 1,
          sourceName: 'laptop',
          destinationName: 'nas',
          state: ServerTransferState.failed,
        ),
        const ServerTransfer(
          id: 's3',
          files: [(name: 'plan.pdf', size: 1)],
          totalBytes: 1,
          destinationName: 'laptop',
          holderName: 'pi',
          state: ServerTransferState.paused,
          pauseReason: 'waiting_destination_offline',
        ),
        const ServerTransfer(
          id: 's4',
          files: [(name: 'plan.pdf', size: 1)],
          totalBytes: 1,
          destinationName: 'desk',
          holderName: 'pi',
          state: ServerTransferState.paused,
          pauseReason: 'waiting_destination_starting',
        ),
      ];
    await pumpApp(tester, core);
    await openFiles(tester);
    expect(find.text('Transfers'), findsOneWidget);
    expect(
      find.text(
        'Waiting on pi for laptop. pi must be on when laptop comes back.',
      ),
      findsOneWidget,
    );
    expect(
      find.text('Waiting on pi until Paperboat has started on desk.'),
      findsOneWidget,
    );
    expect(
      find.text('nas is offline. It continues when it is back.'),
      findsOneWidget,
    );
    expect(
      find.text('Failed. Send the file again from laptop.'),
      findsOneWidget,
    );
  });

  testWidgets('a machine’s Inbox: list, search, download', (tester) async {
    final core = FakeCore()
      ..remoteFiles = [
        ...files,
        for (var i = 0; i < 8; i++)
          RemoteFile(id: 'x$i', name: 'log-$i.txt', size: 1),
      ];
    await pumpApp(tester, core);
    await openFiles(tester);
    await openNasInbox(tester);
    expect(core.calls, contains('machines.inbox m1 '));
    expect(find.text('backup.tar'), findsOneWidget);
    expect(find.text('notes.txt'), findsOneWidget);
    expect(find.textContaining('From Ana on laptop'), findsOneWidget);

    await tester.enterText(find.byType(SearchBar), 'backup');
    await tester.pump(const Duration(milliseconds: 400));
    await settle(tester);
    expect(core.calls, contains('machines.inbox m1 backup'));
    expect(find.text('notes.txt'), findsNothing);

    await pickAction(tester, 'backup.tar', 'Download');
    expect(core.calls, contains('machines.inboxDownload m1 f1'));
    expect(find.text('From nas · Preparing'), findsOneWidget);
  });

  testWidgets('delete hides the file, and Undo shows it again', (tester) async {
    final core = FakeCore()..remoteFiles = files;
    await pumpApp(tester, core);
    await openFiles(tester);
    await openNasInbox(tester);

    await pickAction(tester, 'notes.txt', 'Delete');
    expect(find.text('Deleted notes.txt'), findsOneWidget);
    expect(find.text('notes.txt'), findsNothing);
    await tester.tap(find.text('Undo'));
    await settle(tester);
    expect(find.text('notes.txt'), findsOneWidget);
    await tester.pump(const Duration(seconds: 6));
    expect(core.calls, isNot(contains('machines.inboxDelete m1 f2')));

    await pickAction(tester, 'notes.txt', 'Delete');
    await tester.pump(const Duration(seconds: 6));
    await settle(tester);
    expect(core.calls, contains('machines.inboxDelete m1 f2'));
    expect(find.text('notes.txt'), findsNothing);
  });

  const project = RemoteFile(id: 'd1', name: 'project', folder: true, items: 2);

  testWidgets('leaving a folder ends Undo and deletes first', (tester) async {
    final core = FakeCore()
      ..remoteFiles = [project]
      ..remoteFolders = {'d1': files};
    await pumpApp(tester, core);
    await openFiles(tester);
    await openNasInbox(tester);
    await tester.tap(find.text('project'));
    await settle(tester);
    await pickAction(tester, 'notes.txt', 'Delete');
    expect(core.calls, isNot(contains('machines.inboxDelete m1 f2')));

    core.calls.clear();
    await tester.pageBack();
    await settle(tester);
    expect(find.text('Undo'), findsNothing);
    final deleted = core.calls.indexOf('machines.inboxDelete m1 f2');
    expect(deleted, isNonNegative);
    expect(core.calls.lastIndexOf('machines.inbox m1 '), greaterThan(deleted));

    await tester.tap(find.text('project'));
    await settle(tester);
    expect(find.text('backup.tar'), findsOneWidget);
    expect(find.text('notes.txt'), findsNothing);
  });

  testWidgets('a delete is done before another workspace is used', (
    tester,
  ) async {
    final core = FakeCore()..remoteFiles = files;
    final models = await pumpApp(tester, core);
    await openFiles(tester);
    await openNasInbox(tester);
    await pickAction(tester, 'notes.txt', 'Delete');
    final switched = models.workspace.switchTo('w1');
    await settle(tester);
    await tester.pump(const Duration(seconds: 11));
    await switched;
    expect(find.text('Undo'), findsNothing);
    final deleted = core.calls.indexOf('machines.inboxDelete m1 f2');
    expect(deleted, isNonNegative);
    expect(core.calls.indexOf('workspace.set w1'), greaterThan(deleted));
  });

  testWidgets('a delete is done when the app is left', (tester) async {
    final core = FakeCore()..remoteFiles = files;
    await pumpApp(tester, core);
    await openFiles(tester);
    await openNasInbox(tester);
    await pickAction(tester, 'notes.txt', 'Delete');
    for (final state in [
      AppLifecycleState.inactive,
      AppLifecycleState.hidden,
    ]) {
      tester.binding.handleAppLifecycleStateChanged(state);
    }
    await tester.pump();
    expect(core.calls, contains('machines.inboxDelete m1 f2'));
    for (final state in [
      AppLifecycleState.inactive,
      AppLifecycleState.resumed,
    ]) {
      tester.binding.handleAppLifecycleStateChanged(state);
    }
    await settle(tester);
  });

  testWidgets('long press selects files and deletes them together', (
    tester,
  ) async {
    final core = FakeCore()..remoteFiles = files;
    await pumpApp(tester, core);
    await openFiles(tester);
    await openNasInbox(tester);

    await tester.longPress(find.text('backup.tar'));
    await settle(tester);
    await tester.tap(find.text('notes.txt'));
    await settle(tester);
    expect(find.text('2 selected'), findsOneWidget);
    await tester.tap(find.byTooltip('Delete selected files'));
    await settle(tester);
    expect(find.text('Deleted 2 files'), findsOneWidget);
    await tester.pump(const Duration(seconds: 6));
    await settle(tester);
    expect(core.calls, contains('machines.inboxDelete m1 f1,f2'));
  });

  testWidgets('a folder opens level by level, and a file in it downloads', (
    tester,
  ) async {
    final core = FakeCore()
      ..remoteFiles = [project, ...files]
      ..remoteFolders = {
        'd1': const [
          RemoteFile(id: 'd2', name: 'src', folder: true),
          RemoteFile(id: 'f3', name: 'readme.md', size: 7),
          RemoteFile(id: 'f5', name: '.env', size: 3),
        ],
        'd2': const [RemoteFile(id: 'f4', name: 'main.go', size: 12)],
      };
    await pumpApp(tester, core);
    await openFiles(tester);
    await openNasInbox(tester);
    expect(find.text('2 items'), findsOneWidget);

    await tester.tap(find.text('project'));
    await settle(tester);
    expect(find.text('readme.md'), findsOneWidget);
    expect(find.text('Links aren’t listed.'), findsNothing);
    // A hidden file is a row like any other.
    expect(find.byTooltip('Actions for .env'), findsOneWidget);
    await tester.tap(find.text('.env'));
    await settle(tester);
    expect(core.calls, contains('machines.inboxDownload m1 f5'));
    expect(core.calls, isNot(contains('machines.inboxFolder m1 d2')));
    await tester.tap(find.text('src'));
    await settle(tester);
    await tester.tap(find.text('main.go'));
    await settle(tester);
    expect(core.calls, contains('machines.inboxDownload m1 f4'));
  });

  testWidgets('a whole folder downloads from its menu and its page', (
    tester,
  ) async {
    final core = FakeCore()
      ..remoteFiles = const [project]
      ..remoteFolders = {
        'd1': const [RemoteFile(id: 'd2', name: 'src', folder: true)],
        'd2': const [],
      };
    await pumpApp(tester, core);
    await openFiles(tester);
    await openNasInbox(tester);
    await pickAction(tester, 'project', 'Download');
    expect(core.calls, contains('machines.inboxDownload m1 d1 folder project'));
    expect(find.text('project.zip'), findsOneWidget);

    await tester.tap(find.text('project'));
    await settle(tester);
    await pickAction(tester, 'src', 'Download');
    expect(core.calls, contains('machines.inboxDownload m1 d2 folder src'));
    await tester.tap(find.text('src'));
    await settle(tester);
    expect(find.text('This folder is empty'), findsOneWidget);
    core.calls.clear();
    await tester.tap(find.byTooltip('Download'));
    await settle(tester);
    expect(core.calls, contains('machines.inboxDownload m1 d2 folder src'));
  });

  testWidgets('items in a folder are selected and shared, and one deleted', (
    tester,
  ) async {
    final core = FakeCore()
      ..remoteFiles = const [project]
      ..folderLeftOut = true
      ..remoteFolders = {
        'd1': const [
          RemoteFile(id: 'd2', name: 'src', folder: true),
          RemoteFile(id: 'f3', name: 'readme.md', size: 7),
        ],
      };
    await pumpApp(tester, core);
    await openFiles(tester);
    await openNasInbox(tester);
    await tester.tap(find.text('project'));
    await settle(tester);
    expect(find.text('Links aren’t listed.'), findsOneWidget);
    expect(find.byTooltip('Share link'), findsOneWidget);

    await tester.longPress(find.text('src'));
    await settle(tester);
    // Only the selection's own actions are left.
    expect(find.byTooltip('Share link'), findsNothing);
    expect(find.byTooltip('Download'), findsNothing);
    await tester.tap(find.text('readme.md'));
    await settle(tester);
    await tester.tap(find.byTooltip('Share selected files'));
    await settle(tester);
    await tester.tap(find.text('Create link'));
    await settle(tester);
    expect(core.calls, contains('machines.inboxShare m1 d2,f3 7 public 24'));
    await tester.tapAt(const Offset(4, 4));
    await settle(tester);
    await tester.tap(find.byTooltip('Clear selection'));
    await settle(tester);

    await pickAction(tester, 'readme.md', 'Delete');
    await tester.pump(const Duration(seconds: 6));
    await settle(tester);
    expect(core.calls, contains('machines.inboxDelete m1 f3'));
    expect(find.text('readme.md'), findsNothing);
    // Back on the Inbox, it is read again.
    core.calls.clear();
    await tester.pageBack();
    await settle(tester);
    expect(core.calls, contains('machines.inbox m1 '));
  });

  testWidgets('a folder that is gone says so', (tester) async {
    final core = FakeCore()..remoteFiles = const [project];
    await pumpApp(tester, core);
    await openFiles(tester);
    await openNasInbox(tester);
    await tester.tap(find.text('project'));
    await settle(tester);
    expect(find.text('It was removed.'), findsOneWidget);
    expect(find.text('Retry'), findsOneWidget);
  });

  testWidgets('selected files and folders are shared as one link', (
    tester,
  ) async {
    final core = FakeCore()..remoteFiles = [project, ...files];
    await pumpApp(tester, core);
    await openFiles(tester);
    await openNasInbox(tester);
    await tester.longPress(find.text('project'));
    await settle(tester);
    await tester.tap(find.text('notes.txt'));
    await settle(tester);
    await tester.tap(find.byTooltip('Share selected files'));
    await settle(tester);
    expect(find.text('Share 2 files and folders'), findsOneWidget);
    await tester.tap(find.text('Create link'));
    await settle(tester);
    expect(core.calls, contains('machines.inboxShare m1 d1,f2 12 public 24'));
  });

  testWidgets('the machine sends selected files to another one', (
    tester,
  ) async {
    final core = FakeCore()
      ..onMachines = (() async => MachineList([nas, studio]))
      ..remoteFiles = [project, ...files]
      ..sendStates = ['sent', 'sending', 'failed'];
    await pumpApp(tester, core);
    await openFiles(tester);
    await openNasInbox(tester);
    await tester.longPress(find.text('project'));
    await settle(tester);
    await tester.tap(find.text('notes.txt'));
    await settle(tester);
    await tester.tap(find.byTooltip('Send selected files'));
    await settle(tester);
    expect(find.text('Send 2 files and folders to'), findsOneWidget);
    await tester.tap(
      find.descendant(
        of: find.byType(BottomSheet),
        matching: find.text('studio-workstation'),
      ),
    );
    await settle(tester);
    await tester.tap(find.text('Send to studio-workstation'));
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 100));
    expect(core.calls, contains('machines.inboxSend m1 d1,f2 ${studio.id}'));
    await tester.pump(const Duration(seconds: 1));
    await settle(tester);
    // Only the one still on its way is asked about again.
    expect(core.calls, contains('machines.inboxSend m1 f2 ${studio.id} s1'));
    expect(
      find.text(
        '1 of 2 not sent. nas couldn’t send the file. Check the file on nas or run pb send there to see why.',
      ),
      findsOneWidget,
    );
  });

  testWidgets('the machine sends to a phone and to an offline computer', (
    tester,
  ) async {
    final core = FakeCore()
      ..onMachines = (() async => MachineList([nas, laptop]))
      ..otherPhones = const [Phone(id: 'p1', name: 'Pixel 9')]
      ..remoteFiles = files
      // The first answers of both, then what each poll finds.
      ..sendStates = ['sending', 'sending', 'sent', 'sent'];
    await pumpApp(tester, core);
    await openFiles(tester);
    await openNasInbox(tester);
    await pickAction(tester, 'notes.txt', 'Send to');
    Finder inSheet(String text) => find.descendant(
      of: find.byType(BottomSheet),
      matching: find.text(text),
    );
    expect(inSheet('nas'), findsNothing);
    await tester.tap(inSheet('laptop'));
    await settle(tester);
    await tester.tap(inSheet('Pixel 9'));
    await settle(tester);
    expect(core.calls, contains('files.keepers m2 from m1'));
    expect(
      find.text(
        'laptop is offline. nas keeps the files, encrypted, for up to 7 days and sends them when laptop is back. nas must be on at that time.',
      ),
      findsOneWidget,
    );
    await tester.tap(find.text('Send to 2 machines'));
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 100));
    await tester.pump(const Duration(seconds: 1));
    await settle(tester);
    expect(core.calls.where((c) => c.startsWith('machines.inboxSend')), [
      'machines.inboxSend m1 f2 m2 holder m1',
      'machines.inboxSend m1 f2 p1 phone',
      'machines.inboxSend m1 f2 m2 s1 holder m1',
      'machines.inboxSend m1 f2 p1 s1 phone',
    ]);
    expect(
      find.text(
        'nas has notes.txt for laptop and sends it when laptop is back. nas must be on at that time. '
        'Waiting on nas. Open Paperboat on Pixel 9 to receive; nas must be online then.',
      ),
      findsOneWidget,
    );
  });

  testWidgets('a folder is sent on to a phone', (tester) async {
    final core = FakeCore()
      ..onMachines = (() async => MachineList([nas]))
      ..otherPhones = const [Phone(id: 'p1', name: 'Pixel 9', online: true)]
      ..remoteFiles = const [project]
      ..sendStates = ['sent'];
    await pumpApp(tester, core);
    await openFiles(tester);
    await openNasInbox(tester);
    await pickAction(tester, 'project', 'Send to');
    await tester.tap(find.text('Pixel 9'));
    await settle(tester);
    await tester.tap(find.text('Send to Pixel 9'));
    await settle(tester);
    expect(core.calls, contains('machines.inboxSend m1 d1 p1 phone'));
    expect(find.text('Sent project to Pixel 9'), findsOneWidget);
  });

  testWidgets('an offline machine says so and offers Try again', (
    tester,
  ) async {
    final core = FakeCore()
      ..machineInboxError = failure('machine_offline', 'nas is offline');
    await pumpApp(tester, core);
    await openFiles(tester);
    await openNasInbox(tester);
    expect(find.text('nas is offline'), findsOneWidget);
    expect(find.text('Try again'), findsOneWidget);
  });

  testWidgets('a listing that never answers ends in an error', (tester) async {
    final core = FakeCore()..machineInboxHangs = true;
    await pumpApp(tester, core);
    await openFiles(tester);
    await openNasInbox(tester);
    // The Files screen under it keeps its own rows; only the machine's Inbox is asked about.
    final loading = find.descendant(
      of: find.byType(ListingSection),
      matching: find.byType(Skeleton),
    );
    expect(loading, findsWidgets);

    await tester.pump(ListingModel.loadTimeout);
    await settle(tester);
    expect(
      find.textContaining('could not read this machine’s Inbox'),
      findsOneWidget,
    );
    expect(find.text('Retry'), findsOneWidget);
    expect(loading, findsNothing);
  });

  // A tap on a machine's file only downloaded it and said so, so "tapping a file does nothing" for the person looking
  // for it. It now opens the copy once it is saved, under the name the Inbox gave it (a taken name gets " (2)").
  testWidgets(
    'a tap on a machine’s file downloads it and opens it when saved',
    (tester) async {
      final core = FakeCore()..remoteFiles = files;
      await pumpApp(tester, core);
      await openFiles(tester);
      await openNasInbox(tester);

      await tester.tap(find.text('backup.tar'));
      await settle(tester);
      expect(core.calls, contains('machines.inboxDownload m1 f1'));
      expect(core.calls, isNot(contains('inbox.open backup (2).tar')));

      core.emit(
        const TransferEvent(
          Transfer(
            id: 'd1',
            machineId: 'm1',
            name: 'backup.tar',
            phase: TransferPhase.done,
            incoming: true,
            inboxId: 'backup (2).tar',
          ),
        ),
      );
      await settle(tester);
      expect(core.calls, contains('inbox.open backup (2).tar'));

      // The menu's Download only copies it.
      core.calls.clear();
      await pickAction(tester, 'notes.txt', 'Download');
      core.emit(
        const TransferEvent(
          Transfer(
            id: 'd1',
            machineId: 'm1',
            name: 'notes.txt',
            phase: TransferPhase.done,
            incoming: true,
            inboxId: 'notes.txt',
          ),
        ),
      );
      await settle(tester);
      expect(core.calls.where((c) => c.startsWith('inbox.open')), isEmpty);
    },
  );

  testWidgets('Share link: choose access and lifetime, then copy the link', (
    tester,
  ) async {
    final core = FakeCore()..remoteFiles = files;
    await pumpApp(tester, core);
    await openFiles(tester);
    await openNasInbox(tester);

    await pickAction(tester, 'backup.tar', 'Share link');
    await tester.tap(find.text('Only me'));
    await tester.tap(find.text('In 8 hours'));
    await tester.tap(find.text('Create link'));
    await settle(tester);
    expect(core.calls, contains('machines.inboxShare m1 f1 2048 private 8'));
    expect(find.text('https://share.example.test/f/f1'), findsOneWidget);
    // The link sits in a read-only field with its copy button inside; no Done, and the line says who and until when.
    final dialog = find.byType(AlertDialog);
    final field = find.descendant(of: dialog, matching: find.byType(TextField));
    expect(tester.widget<TextField>(field).readOnly, isTrue);
    expect(find.text('Done'), findsNothing);
    expect(
      find.textContaining(
        RegExp(r'^Only you can open it · expires \d+ (Dec|Jan) 20(29|30)$'),
      ),
      findsOneWidget,
    );
    await tester.tap(find.byTooltip('Copy link'));
    await settle(tester);
    expect(find.text('Link copied'), findsOneWidget);
    // Open and Share are one row at the dialog's right edge.
    final open = tester.getRect(
      find.descendant(of: dialog, matching: find.text('Open')),
    );
    final share = tester.getRect(
      find.descendant(of: dialog, matching: find.text('Share')),
    );
    expect(open.center.dy, share.center.dy);
    expect(open.right, lessThan(share.left));
    // The link can go to another app, which is what "Share" a link means on a phone.
    await tester.tap(find.descendant(of: dialog, matching: find.text('Share')));
    await settle(tester);
    expect(core.calls, contains('link.share https://share.example.test/f/f1'));
    // Tapping outside closes it.
    await tester.tapAt(const Offset(4, 4));
    await settle(tester);
    expect(find.byType(AlertDialog), findsNothing);
  });

  test(
    'an expiry reads as a count while it is near and as a date once it is far',
    () {
      final now = DateTime.utc(2026, 12, 21, 12);
      expect(
        expiryText(now.add(const Duration(hours: 3)), now),
        'expires in 3 hours',
      );
      expect(
        expiryText(now.add(const Duration(hours: 30)), now),
        'expires in 1 day',
      );
      expect(
        expiryText(now.add(const Duration(days: 29)), now),
        'expires in 29 days',
      );
      expect(
        expiryText(DateTime(2027, 3, 4, 12), DateTime(2026, 12, 21, 12)),
        'expires 4 Mar 2027',
      );
    },
  );

  testWidgets('Settings: the file transfer mode can be changed', (
    tester,
  ) async {
    final core = FakeCore();
    await pumpApp(tester, core);
    await openSettings(tester);
    await reveal(tester, find.text('Unlimited'));
    await tester.tap(find.text('Unlimited'));
    await settle(tester);
    expect(core.calls, contains('files.setTransferMode unlimited'));
  });

  // ListTile.selected paints title and body in the primary colour; a radio marks the choice and the text stays normal.
  testWidgets('Settings: the chosen transfer mode is a radio, not blue text', (
    tester,
  ) async {
    await pumpApp(tester, FakeCore());
    await openSettings(tester);
    await tester.scrollUntilVisible(find.text('Unlimited'), 200);
    expect(
      tester
          .widget<RadioGroup<TransferMode>>(
            find.byType(RadioGroup<TransferMode>),
          )
          .groupValue,
      TransferMode.automatic,
    );
    expect(find.byType(RadioListTile<TransferMode>), findsNWidgets(2));
    final cs = Theme.of(tester.element(find.text('Automatic'))).colorScheme;
    Color? colorOf(String text) =>
        tester.renderObject<RenderParagraph>(find.text(text)).text.style?.color;
    expect(colorOf('Automatic'), cs.onSurface);
    expect(colorOf(TransferMode.automatic.detail), isNot(cs.primary));
  });
}
