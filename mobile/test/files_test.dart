import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:paperboat/core/events.dart';
import 'package:paperboat/core/files_models.dart';
import 'package:paperboat/core/models.dart';
import 'package:paperboat/widgets/status_dot.dart';

import 'fake_core.dart';
import 'harness.dart';

Future<void> openFiles(WidgetTester tester) async {
  await openDrawerTo(tester, 'Files');
}

Transfer transfer(
  TransferPhase phase, {
  int sent = 0,
  String? message,
  ConnectionPath? path,
}) => Transfer(
  id: 't1',
  machineId: 'm1',
  name: 'photo.jpg',
  sent: sent,
  size: 2048,
  phase: phase,
  message: message,
  path: path,
);

final report = InboxFile(
  id: 'f1',
  name: 'report.pdf',
  size: 1536,
  receivedAt: DateTime.now().subtract(const Duration(minutes: 5)),
  fromMachine: 'nas',
);

void main() {
  testWidgets('an empty Inbox says so', (tester) async {
    await pumpApp(tester, FakeCore());
    await openFiles(tester);
    expect(find.text('This phone’s Inbox is empty'), findsOneWidget);
    expect(find.text('Send files'), findsOneWidget);
  });

  testWidgets('the Inbox lists received files', (tester) async {
    final core = FakeCore()..onInbox = () async => InboxList([report]);
    await pumpApp(tester, core);
    await openFiles(tester);
    expect(find.text('report.pdf'), findsOneWidget);
    expect(
      find.text('1.5 KB · 5 minutes ago · from nas · only in Paperboat'),
      findsOneWidget,
    );

    await tester.tap(find.text('report.pdf'));
    await settle(tester);
    expect(core.calls, contains('inbox.open f1'));
  });

  testWidgets('a long Inbox can be searched and says how many files match', (
    tester,
  ) async {
    final many = [
      for (var i = 0; i < 12; i++)
        InboxFile(id: 'f$i', name: 'log-$i.txt', size: 10, receivedAt: null),
      InboxFile(id: 'r', name: 'report.pdf', size: 10, receivedAt: null),
    ];
    final core = FakeCore()..onInbox = () async => InboxList(many);
    await pumpApp(tester, core);
    await openFiles(tester);
    expect(find.text('13 files'), findsOneWidget);
    await tester.enterText(
      find.widgetWithText(TextField, 'Search files'),
      'report',
    );
    await settle(tester);
    expect(find.text('report.pdf'), findsOneWidget);
    expect(find.text('log-0.txt'), findsNothing);
    expect(find.text('Showing 1 of 13 files'), findsOneWidget);
    await tester.enterText(
      find.widgetWithText(TextField, 'Search files'),
      'zzz',
    );
    await settle(tester);
    expect(find.text('No files match “zzz”'), findsOneWidget);
  });

  testWidgets(
    'a received file says where it is, and Delete file says from where',
    (tester) async {
      const saved = InboxFile(
        id: 'content://media/7',
        name: 'photo.jpg',
        size: 10,
        folder: 'Downloads/Paperboat',
      );
      final core = FakeCore()..onInbox = () async => const InboxList([saved]);
      await pumpApp(tester, core);
      await openFiles(tester);
      expect(find.text('10 B · Downloads/Paperboat'), findsOneWidget);
      await tester.tap(find.byTooltip('Actions for photo.jpg'));
      await settle(tester);
      expect(find.text('Save to phone'), findsNothing);
      await tester.tap(find.text('Delete'));
      await settle(tester);
      expect(
        find.text('Deleted photo.jpg from Downloads/Paperboat'),
        findsOneWidget,
      );
      expect(core.calls, isNot(contains('inbox.delete content://media/7')));
      await tester.tap(find.text('Undo'));
      await settle(tester);
      expect(find.text('photo.jpg'), findsOneWidget);
    },
  );

  for (final (fix, button, call) in [
    ('folder', 'Choose folder', 'files.chooseSaveFolder'),
    ('storage', 'Allow', 'inbox.saveAgain'),
    ('retry', 'Try again', 'inbox.saveAgain'),
  ]) {
    testWidgets('files that could not be saved say why and offer $button', (
      tester,
    ) async {
      final core = FakeCore()
        ..onInbox = () async => InboxList(
          [report],
          unsaved: (count: 1, message: 'This is why.', fix: fix),
        );
      await pumpApp(tester, core);
      await openFiles(tester);
      expect(find.text('1 file is only in Paperboat'), findsOneWidget);
      expect(find.text('This is why.'), findsOneWidget);
      await tester.tap(find.text(button));
      await settle(tester);
      expect(core.calls, contains(call));
    });
  }

  test('inbox.list says where each file is and what is not saved', () {
    final list = InboxList.fromJson({
      'files': [
        {'id': 'a', 'name': 'a', 'folder': 'Photos'},
        {'id': 'b', 'name': 'b', 'isFolder': true, 'items': 3},
      ],
      'unsaved': {'count': 1, 'message': 'why', 'fix': 'folder'},
    });
    expect(list.files.map((f) => f.folder), ['Photos', null]);
    expect(list.files.map((f) => (f.isFolder, f.items)), [
      (false, 0),
      (true, 3),
    ]);
    expect(list.unsaved, (count: 1, message: 'why', fix: 'folder'));
    expect(InboxList.fromJson(const {'files': []}).unsaved, isNull);
  });

  FakeCore received() => FakeCore()
    ..onInbox = (() async => InboxList([
      const InboxFile(
        id: 'd1',
        name: 'project',
        isFolder: true,
        items: 2,
        folder: 'Downloads/Paperboat',
      ),
      report,
    ]))
    ..receivedFolders = {
      'd1': const [
        InboxFile(id: 'd2', name: 'src', isFolder: true, items: 1),
        InboxFile(id: 'f2', name: 'readme.md', size: 7),
      ],
      'd2': const [InboxFile(id: 'f3', name: 'main.go', size: 12)],
    };

  testWidgets('a received folder opens level by level, and a file in it', (
    tester,
  ) async {
    final core = received();
    await pumpApp(tester, core);
    await openFiles(tester);
    expect(find.text('2 items · Downloads/Paperboat'), findsOneWidget);
    await tester.tap(find.text('project'));
    await settle(tester);
    expect(core.calls, contains('inbox.folder d1'));
    await tester.tap(find.text('src'));
    await settle(tester);
    await tester.tap(find.text('main.go'));
    await settle(tester);
    expect(core.calls, contains('inbox.open f3'));
  });

  testWidgets('items in a received folder are shared, sent on and deleted', (
    tester,
  ) async {
    final core = received();
    await pumpApp(tester, core);
    await openFiles(tester);
    await tester.tap(find.text('project'));
    await settle(tester);

    await tester.longPress(find.text('src'));
    await settle(tester);
    await tester.tap(find.text('readme.md'));
    await settle(tester);
    expect(find.text('2 selected'), findsOneWidget);
    await tester.tap(find.byTooltip('Share selected files'));
    await settle(tester);
    expect(core.calls, contains('inbox.share d2,f2'));

    await tester.tap(find.byTooltip('Send selected files'));
    await settle(tester);
    expect(core.calls, contains('inbox.localFiles d2,f2'));
    expect(find.text('Send 2 items to'), findsOneWidget);
    await tester.tap(find.text('nas'));
    await settle(tester);
    await tester.tap(find.text('Send to nas'));
    await settle(tester);
    expect(core.calls, contains('files.send m1'));

    await tester.tap(find.byTooltip('Clear selection'));
    await settle(tester);
    await tester.tap(find.byTooltip('Actions for readme.md'));
    await settle(tester);
    await tester.tap(find.text('Delete'));
    await settle(tester);
    expect(
      find.text('It’s removed from this phone. This can’t be undone.'),
      findsOneWidget,
    );
    await tester.tap(find.widgetWithText(TextButton, 'Delete'));
    await settle(tester);
    expect(core.calls, contains('inbox.delete f2'));
    expect(find.text('readme.md'), findsNothing);
  });

  testWidgets('ticked received files are shared, and deleted with one Undo', (
    tester,
  ) async {
    final core = received();
    await pumpApp(tester, core);
    await openFiles(tester);
    await tester.longPress(find.text('project'));
    await settle(tester);
    await tester.tap(find.text('report.pdf'));
    await settle(tester);
    expect(find.text('2 selected'), findsOneWidget);
    await tester.tap(find.byTooltip('Share selected files'));
    await settle(tester);
    expect(core.calls, contains('inbox.share d1,f1'));

    await tester.tap(find.byTooltip('Delete selected files'));
    await settle(tester);
    expect(find.text('Deleted 2 files and folders'), findsOneWidget);
    expect(find.text('This phone’s Inbox is empty'), findsOneWidget);
    await tester.pump(const Duration(seconds: 6));
    await settle(tester);
    expect(core.calls, containsAll(['inbox.delete d1', 'inbox.delete f1']));
  });

  testWidgets('an Inbox that cannot load offers Retry', (tester) async {
    final core = FakeCore()
      ..onInbox = () async =>
          throw failure('internal', 'The Inbox could not be read.');
    await pumpApp(tester, core);
    await openFiles(tester);
    expect(find.text('Couldn’t load the Inbox.'), findsOneWidget);
    expect(find.text('The Inbox could not be read.'), findsOneWidget);
  });

  testWidgets(
    'send to another phone: listed after the machines, open or closed',
    (tester) async {
      final core = FakeCore()
        ..otherPhones = [
          const Phone(id: 'p1', name: 'Pixel', online: true),
          Phone(
            id: 'p2',
            name: 'Tablet',
            lastSeenAt: DateTime.now().subtract(const Duration(hours: 2)),
          ),
        ];
      await pumpApp(tester, core);
      await openFiles(tester);
      await tester.tap(find.text('Send files'));
      await settle(tester);
      await tester.tap(find.text('Choose files'));
      await settle(tester);
      expect(find.text('nas'), findsOneWidget);
      expect(find.text('Pixel'), findsOneWidget);
      expect(find.text('Last seen 2 hours ago'), findsOneWidget);
      for (final (name, open) in [('Pixel', true), ('Tablet', false)]) {
        final dot = find.descendant(
          of: find.ancestor(of: find.text(name), matching: find.byType(Row)),
          matching: find.byType(StatusDot),
        );
        expect(tester.widget<StatusDot>(dot.first).on, open, reason: name);
      }

      await tester.tap(find.text('Tablet'));
      await settle(tester);
      await tester.tap(find.text('Send to Tablet'));
      await settle(tester);
      expect(core.calls, contains('files.sendToPhone p2'));
      expect(find.text('Sending to Tablet'), findsOneWidget);
      expect(find.text('To Tablet · Preparing'), findsOneWidget);

      const waits =
          'Waiting on nas. Open Paperboat on Tablet to receive; nas must be online then.';
      core.emit(
        const TransferEvent(
          Transfer(
            id: 't1',
            phoneId: 'p2',
            name: 'photo.jpg',
            sent: 2048,
            size: 2048,
            phase: TransferPhase.done,
            message: waits,
          ),
        ),
      );
      await settle(tester);
      expect(find.text('To Tablet · Sent'), findsOneWidget);
      expect(find.text(waits), findsOneWidget);
    },
  );

  testWidgets(
    'a phone cannot be sent files while no own machine can hold them',
    (tester) async {
      const teamHost = Machine(
        id: 'm9',
        alias: 'team-host',
        online: true,
        canReceiveFiles: true,
        teamOwned: true,
      );
      final core = FakeCore()
        ..onMachines = (() async => const MachineList([teamHost]))
        ..otherPhones = [const Phone(id: 'p1', name: 'Pixel', online: true)];
      await pumpApp(tester, core);
      await openFiles(tester);
      await tester.tap(find.text('Send files'));
      await settle(tester);
      await tester.tap(find.text('Choose files'));
      await settle(tester);
      expect(find.text('Needs one of your machines online'), findsOneWidget);
      expect(find.byIcon(Icons.info_outline), findsNothing);
      await tester.tap(find.text('Pixel'));
      await settle(tester);
      expect(find.text('None of your machines is online'), findsOneWidget);
      expect(core.calls, isNot(contains('files.sendToPhone p1')));
    },
  );

  for (final manages in [true, false]) {
    testWidgets(
      manages
          ? 'a team’s machine I manage carries files for an offline one'
          : 'a team’s machine I do not manage carries nothing',
      (tester) async {
        final core = FakeCore()
          ..onMachines = (() async => MachineList([
            Machine(
              id: 'm9',
              alias: 'team-host',
              online: true,
              canReceiveFiles: true,
              teamOwned: true,
              canManage: manages,
            ),
            const Machine(
              id: 'm8',
              alias: 'team-away',
              teamOwned: true,
              canReceiveLater: true,
            ),
            const Machine(id: 'm7', alias: 'my-away', canReceiveLater: true),
          ]));
        await pumpApp(tester, core);
        await openFiles(tester);
        await tester.tap(find.text('Send files'));
        await settle(tester);
        await tester.tap(find.text('Choose files'));
        await settle(tester);
        await tester.tap(find.text('team-away'));
        await settle(tester);
        expect(
          find.text('Send to team-away'),
          manages ? findsOneWidget : findsNothing,
        );
        if (!manages) return;
        // The server lets a team's machine keep nothing for one's own computer.
        await tester.tap(find.text('my-away'));
        await settle(tester);
        expect(find.text('Send to 2 machines'), findsNothing);
      },
    );
  }

  testWidgets('a folder waits for more, then all of it goes to one machine', (
    tester,
  ) async {
    var picks = 0;
    final core = FakeCore();
    core.onPick = () async => [
      picks++ == 0
          ? const LocalFile(uri: 'tree/1', name: 'photos', folder: true)
          : const LocalFile(uri: 'doc/2', name: 'note.txt', size: 4),
    ];
    await pumpApp(tester, core);
    await openFiles(tester);
    await tester.tap(find.text('Send files'));
    await settle(tester);
    await tester.tap(find.text('Choose a folder'));
    await settle(tester);
    expect(core.calls, contains('files.pick folder'));
    expect(find.text('Send 1 folder'), findsOneWidget);
    await tester.tap(find.text('Add files'));
    await settle(tester);
    expect(find.text('photos'), findsOneWidget);
    await tester.tap(find.text('Send 2 items'));
    await settle(tester);
    expect(find.text('Send 2 items to'), findsOneWidget);
    await tester.tap(find.text('nas'));
    await settle(tester);
    await tester.tap(find.text('Send to nas'));
    await settle(tester);
    expect(core.calls, contains('files.send m1'));
  });

  testWidgets('send: pick, choose a machine, watch progress, cancel, retry', (
    tester,
  ) async {
    final core = FakeCore();
    await pumpApp(tester, core);
    await openFiles(tester);

    await tester.tap(find.text('Send files'));
    await settle(tester);
    await tester.tap(find.text('Choose files'));
    await settle(tester);
    expect(find.text('Send photo.jpg to'), findsOneWidget);
    expect(find.text('nas'), findsOneWidget);
    expect(find.text('laptop'), findsOneWidget);
    expect(find.text('Last seen 3 hours ago'), findsOneWidget);

    await tester.tap(find.text('nas'));
    await settle(tester);
    await tester.tap(find.text('Send to nas'));
    await settle(tester);
    expect(core.calls, contains('files.send m1'));
    expect(find.text('Sending to nas'), findsOneWidget);
    expect(find.text('To nas · Preparing'), findsOneWidget);

    core.emit(TransferEvent(transfer(TransferPhase.sending, sent: 1024)));
    await settle(tester);
    expect(find.text('To nas · Sending · 50%'), findsOneWidget);
    expect(
      tester
          .widget<LinearProgressIndicator>(find.byType(LinearProgressIndicator))
          .value,
      0.5,
    );

    await tester.tap(find.byTooltip('Cancel transfer'));
    await settle(tester);
    expect(core.calls, contains('files.cancel t1'));

    core.emit(
      TransferEvent(
        transfer(TransferPhase.sending, sent: 1024, path: ConnectionPath.relay),
      ),
    );
    await settle(tester);
    expect(find.text('Via relay · end-to-end encrypted'), findsOneWidget);

    core.emit(TransferEvent(transfer(TransferPhase.cancelled)));
    await settle(tester);
    expect(find.text('To nas · Canceled'), findsOneWidget);
    await tester.tap(find.byTooltip('Retry transfer'));
    await settle(tester);
    expect(core.calls, contains('files.retry t1'));

    core.emit(TransferEvent(transfer(TransferPhase.done, sent: 2048)));
    await settle(tester);
    expect(find.text('To nas · Sent'), findsOneWidget);
    expect(find.byType(LinearProgressIndicator), findsNothing);
    await tester.tap(find.text('Clear finished'));
    await settle(tester);
    expect(find.text('To nas · Sent'), findsNothing);
  });

  testWidgets('files wait for computers that take none now', (tester) async {
    final core = FakeCore()
      ..onMachines = () async => MachineList([nas, laptop, desk, pi]);
    await pumpApp(tester, core);
    await openFiles(tester);
    await tester.tap(find.text('Send files'));
    await settle(tester);
    await tester.tap(find.text('Choose files'));
    await settle(tester);
    expect(find.text('Paperboat is starting'), findsOneWidget);
    await tester.tap(find.text('pi'));
    await settle(tester);
    expect(
      find.text(
        'Paperboat is starting on pi. nas keeps the files, encrypted, for up '
        'to 7 days and sends them when pi is ready. nas must be on at that time.',
      ),
      findsOneWidget,
    );
    await tester.tap(find.byTooltip('Remove pi'));
    await settle(tester);
    // nas, laptop and pi; the access rules keep desk out.
    await tester.tap(find.text('Add all 3'));
    await settle(tester);
    expect(
      find.textContaining('Some computers can’t take files now. nas keeps'),
      findsOneWidget,
    );
    await tester.tap(find.text('Send to 3 machines'));
    await settle(tester);
    expect(core.calls.where((c) => c.startsWith('files.send')), [
      'files.send m1',
      'files.sendLater m4 m2',
    ]);
    expect(find.text('Sending to 3 machines'), findsOneWidget);
  });

  testWidgets('nothing keeps the files: the sheet says so and cannot send', (
    tester,
  ) async {
    final core = FakeCore()..keeper = Keeper.new;
    await pumpApp(tester, core);
    await openFiles(tester);
    await tester.tap(find.text('Send files'));
    await settle(tester);
    await tester.tap(find.text('Choose files'));
    await settle(tester);
    await tester.tap(find.text('laptop'));
    await settle(tester);
    expect(
      find.text(
        'laptop is offline, and no machine that is on can keep the files. Turn '
        'on a machine signed in to pb, or send when laptop is back.',
      ),
      findsOneWidget,
    );
    await tester.tap(find.text('Send to laptop'));
    await settle(tester);
    expect(core.calls.where((c) => c.startsWith('files.send')), isEmpty);
  });

  testWidgets('send to several: a tag, Add all, one more, one taken out', (
    tester,
  ) async {
    Machine machine(String id, List<String> tags, {bool online = true}) =>
        Machine(
          id: id,
          alias: 'box-$id',
          online: online,
          canReceiveFiles: true,
          tags: tags,
        );
    final core = FakeCore()
      ..otherPhones = const [
        Phone(id: 'p1', name: 'Pixel', online: true, tags: ['tag:web']),
      ]
      ..onMachines = () async => MachineList([
        machine('a', ['tag:ci']),
        machine('b', ['tag:ci', 'tag:web']),
        machine('c', ['tag:web']),
        machine('d', ['tag:ci'], online: false),
      ]);
    await pumpApp(tester, core);
    await openFiles(tester);
    await tester.tap(find.text('Send files'));
    await settle(tester);
    await tester.tap(find.text('Choose files'));
    await settle(tester);
    expect(find.text('Choose a machine'), findsOneWidget);
    expect(find.text('Add all 4'), findsOneWidget);

    // An app is in its tags like a machine.
    await tester.tap(find.widgetWithText(FilterChip, 'web'));
    await settle(tester);
    expect(find.text('Pixel'), findsOneWidget);
    expect(find.text('Add all 3'), findsOneWidget);
    await tester.tap(find.widgetWithText(FilterChip, 'web'));
    await settle(tester);

    // Two tags are the machines with both; one is every machine with it, the offline one not counted.
    await tester.tap(find.widgetWithText(FilterChip, 'ci'));
    await tester.tap(find.widgetWithText(FilterChip, 'web'));
    await settle(tester);
    expect(find.text('box-b'), findsOneWidget);
    expect(find.text('box-a'), findsNothing);
    await tester.tap(find.widgetWithText(FilterChip, 'web'));
    await settle(tester);
    expect(find.text('box-d'), findsOneWidget);
    await tester.tap(find.text('Add all 2'));
    await settle(tester);
    expect(find.text('Send to 2 machines'), findsOneWidget);

    await tester.tap(find.widgetWithText(FilterChip, 'ci'));
    await settle(tester);
    await tester.tap(find.text('box-c'));
    await settle(tester);
    expect(find.text('Send to 3 machines'), findsOneWidget);
    await tester.tap(find.byTooltip('Remove box-b'));
    await settle(tester);
    await tester.tap(find.text('Send to 2 machines'));
    await settle(tester);
    expect(core.calls.where((c) => c.startsWith('files.send')), [
      'files.send a',
      'files.send c',
    ]);
    expect(find.text('Sending to 2 machines'), findsOneWidget);
  });

  testWidgets('a receiving error shows what failed and can be copied', (
    tester,
  ) async {
    const reason =
        'Could not save /sdcard/Download/report.pdf. Support reference: support_ab12';
    final core = FakeCore()
      ..onInbox = () async => const InboxList([], error: reason);
    await pumpApp(tester, core);
    await openFiles(tester);
    expect(find.text('Receiving files failed'), findsOneWidget);
    expect(find.text(reason), findsOneWidget);
    await tester.tap(find.text('Copy details'));
    await settle(tester);
    expect(find.text('Error details copied'), findsOneWidget);
  });

  testWidgets('no receiving error, no card', (tester) async {
    await pumpApp(
      tester,
      FakeCore()..onInbox = () async => InboxList([report]),
    );
    await openFiles(tester);
    expect(find.text('Receiving files failed'), findsNothing);
  });

  testWidgets('a failed transfer shows why', (tester) async {
    final core = FakeCore();
    await pumpApp(tester, core);
    await openFiles(tester);
    core.emit(
      TransferEvent(transfer(TransferPhase.failed, message: 'nas is offline.')),
    );
    await settle(tester);
    expect(find.text('To a machine · Failed'), findsNothing);
    expect(find.text('nas is offline.'), findsOneWidget);
  });

  testWidgets('files shared into the app ask which machine gets them', (
    tester,
  ) async {
    final core = FakeCore();
    await pumpApp(tester, core);
    core.emit(
      const ShareEvent([
        LocalFile(uri: 'content://s', name: 'shared.txt', size: 10),
      ]),
    );
    await settle(tester);
    expect(find.text('Send shared.txt to'), findsOneWidget);
    await tester.tap(find.text('nas'));
    await settle(tester);
    await tester.tap(find.text('Send to nas'));
    await settle(tester);
    expect(core.calls, contains('files.send m1'));
  });

  testWidgets('deleting an Inbox file can be undone', (tester) async {
    final core = FakeCore()..onInbox = () async => InboxList([report]);
    await pumpApp(tester, core);
    await openFiles(tester);

    await tester.tap(find.byTooltip('Actions for report.pdf'));
    await settle(tester);
    await tester.tap(find.text('Delete'));
    await settle(tester);
    expect(find.text('Deleted report.pdf'), findsOneWidget);
    expect(find.text('This phone’s Inbox is empty'), findsOneWidget);
    expect(core.calls, isNot(contains('inbox.delete f1')));

    await tester.tap(find.text('Undo'));
    await settle(tester);
    expect(find.text('report.pdf'), findsOneWidget);
    await tester.pump(const Duration(seconds: 6));
    expect(core.calls, isNot(contains('inbox.delete f1')));
  });

  testWidgets('a delete that is not undone happens when the message goes', (
    tester,
  ) async {
    final core = FakeCore()..onInbox = () async => InboxList([report]);
    await pumpApp(tester, core);
    await openFiles(tester);

    await tester.tap(find.byTooltip('Actions for report.pdf'));
    await settle(tester);
    await tester.tap(find.text('Delete'));
    await settle(tester);
    await tester.pump(const Duration(seconds: 6));
    await settle(tester);
    expect(core.calls, contains('inbox.delete f1'));
    expect(find.text('This phone’s Inbox is empty'), findsOneWidget);
  });

  testWidgets('the Files tab fits 2.0 text scale', (tester) async {
    final core = FakeCore()..onInbox = () async => InboxList([report]);
    await pumpApp(tester, core, textScale: 2.0);
    await openFiles(tester);
    core.emit(TransferEvent(transfer(TransferPhase.sending, sent: 10)));
    await settle(tester);
    expect(tester.takeException(), isNull);
  });

  group('when no machine can receive', () {
    FakeCore blockedCore() =>
        FakeCore()..onMachines = () async => MachineList([laptop, desk, pi]);

    testWidgets('each machine says why and what to do', (tester) async {
      await pumpApp(tester, blockedCore());
      await openFiles(tester);
      expect(find.text('No machine can receive files'), findsOneWidget);
      expect(
        find.text(
          'No machine that is on can keep the files. Turn on a machine '
          'signed in to pb, or send when laptop is back.',
        ),
        findsOneWidget,
      );
      expect(
        find.text(
          'Your access rules do not let this phone send files to desk. '
          'You can change them in the console under Access, in the policy file.',
        ),
        findsOneWidget,
      );
      expect(
        find.text(
          'Paperboat is starting on pi. Try again in a moment. '
          'If it stays like this, run pb doctor on pi.',
        ),
        findsOneWidget,
      );
      expect(find.text('Send files'), findsNothing); // nothing to send to
    });

    testWidgets('a shared file lists every machine with its reason', (
      tester,
    ) async {
      final core = blockedCore();
      await pumpApp(tester, core);
      core.emit(
        const ShareEvent([
          LocalFile(uri: 'content://s', name: 'shared.txt', size: 10),
        ]),
      );
      await settle(tester);
      expect(find.text('Send shared.txt to'), findsOneWidget);
      final inSheet = find.descendant(
        of: find.byType(BottomSheet),
        matching: find.text('desk'),
      );
      expect(inSheet, findsOneWidget);
      await tester.tap(inSheet);
      await settle(tester);
      expect(core.calls.where((c) => c.startsWith('files.send')), isEmpty);
    });

    testWidgets('no machines at all says to add one', (tester) async {
      final core = FakeCore()..onMachines = () async => const MachineList([]);
      await pumpApp(tester, core);
      await openFiles(tester);
      expect(find.text('No machines yet'), findsOneWidget);
      expect(find.text('Add a machine first.'), findsOneWidget);
    });
  });

  testWidgets('machines that can receive are listed before those that cannot', (
    tester,
  ) async {
    final core = FakeCore()..onMachines = () async => MachineList([desk, nas]);
    await pumpApp(tester, core);
    core.emit(
      const ShareEvent([
        LocalFile(uri: 'content://s', name: 'shared.txt', size: 10),
      ]),
    );
    await settle(tester);
    expect(
      tester.getTopLeft(find.text('nas')).dy,
      lessThan(tester.getTopLeft(find.text('desk')).dy),
    );
  });

  testWidgets('a tapped file notification opens Files, whatever was open', (
    tester,
  ) async {
    final core = FakeCore()..onInbox = () async => InboxList([report]);
    await pumpApp(tester, core);
    await tester.tap(find.text('nas'));
    await settle(tester);
    core.emit(CoreEvent.parse({'type': 'open', 'page': 'files'})!);
    await settle(tester);
    expect(find.text('report.pdf'), findsOneWidget);
    expect(find.text('Terminals · 0'), findsNothing);
  });

  testWidgets('a file request shows when the core says one arrived', (
    tester,
  ) async {
    final core = FakeCore();
    await pumpApp(tester, core);
    core.requests = [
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
    core.emit(const DataChangedEvent({'files'}));
    await settle(tester);
    // On Home the menu button carries a dot; Files has the request.
    expect(
      tester.widget<Badge>(find.byType(Badge).first).isLabelVisible,
      isTrue,
    );
    await openFiles(tester);
    expect(find.text('invoice.pdf'), findsOneWidget);
  });

  testWidgets('a file being received shows as Receiving, not as a send', (
    tester,
  ) async {
    final core = FakeCore();
    await pumpApp(tester, core);
    await openFiles(tester);
    core.emit(
      TransferEvent(
        Transfer.fromJson({
          'transferId': 'r1',
          'machineId': 'm1',
          'name': 'scan.pdf',
          'sent': 10,
          'size': 100,
          'state': 'sending',
          'incoming': true,
          'received': true,
        }),
      ),
    );
    await settle(tester);
    expect(find.text('Receiving'), findsOneWidget);
    expect(find.text('scan.pdf'), findsNothing);
    expect(find.text('Cancel'), findsNothing);
  });
}
