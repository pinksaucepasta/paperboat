import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';
import 'package:paperboat/core/events.dart';
import 'package:paperboat/core/files_models.dart';
import 'package:paperboat/core/models.dart';

import 'fake_core.dart';
import 'files_test.dart' show openFiles;
import 'harness.dart';

Transfer share(
  TransferPhase phase, {
  int sent = 0,
  String? message,
  bool linkMade = false,
  ShareLink? link,
}) => Transfer(
  id: 't1',
  machineId: 'm1',
  name: 'photo.jpg',
  sent: sent,
  size: 2048,
  phase: phase,
  message: message,
  share: true,
  linkMade: linkMade,
  link: link,
);

const link = ShareLink(
  id: 'prv_01',
  url: 'https://quiet-river-7.tunnel.example.test',
  access: 'anyone',
);

const noLink =
    'The files arrived, but there is no link yet. Paperboat could not make a share link: nas is offline.';

/// Files, "Share a file or folder", and the phone's file: nas is the only machine that can hold it.
Future<void> shareNew(WidgetTester tester, FakeCore core) async {
  await pumpApp(tester, core);
  await openFiles(tester);
  await tester.tap(find.byTooltip('Share a file or folder'));
  await settle(tester);
  await tester.tap(find.text('Choose files'));
  await settle(tester);
}

void main() {
  Future<void> tap(WidgetTester tester, String text) async {
    await tester.tap(find.text(text));
    await settle(tester);
  }

  testWidgets('a new file goes to the machine and ends in its link', (
    tester,
  ) async {
    final core = FakeCore();
    await shareNew(tester, core);
    expect(find.text('Share photo.jpg'), findsOneWidget);
    await tap(tester, 'In 8 hours');
    await tap(tester, 'Create link');
    expect(core.calls, contains('files.send m1 public 8'));
    core.emit(TransferEvent(share(TransferPhase.sending, sent: 1024)));
    await settle(tester);
    expect(find.text('Sending to nas… 50%'), findsOneWidget);
    core.emit(
      TransferEvent(share(TransferPhase.waiting, message: 'Going live…')),
    );
    await settle(tester);
    expect(find.text('Going live…'), findsOneWidget);
    core.emit(TransferEvent(share(TransferPhase.done, link: link)));
    await settle(tester);
    expect(find.text(link.url), findsOneWidget);
    expect(find.text('Anyone with the link can open it'), findsOneWidget);
    // The core made it: the app itself never asked for a link.
    expect(core.calls.where((c) => c.contains('inboxShare')), isEmpty);
  });

  testWidgets('a hidden share goes on, and its link waits under Files', (
    tester,
  ) async {
    final core = FakeCore();
    await shareNew(tester, core);
    await tap(tester, 'Create link');
    await tap(tester, 'Hide');
    expect(find.byType(AlertDialog), findsNothing);
    expect(core.calls.where((c) => c.startsWith('files.cancel')), isEmpty);
    core.emit(TransferEvent(share(TransferPhase.done, link: link)));
    await settle(tester);
    expect(find.text('To nas · Link ready'), findsOneWidget);
    await tester.tap(find.byTooltip('Copy link'));
    await settle(tester);
    expect(find.text('Link copied'), findsOneWidget);
  });

  testWidgets('a link that failed is tried again without another upload', (
    tester,
  ) async {
    final core = FakeCore();
    await shareNew(tester, core);
    await tap(tester, 'Create link');
    core.emit(TransferEvent(share(TransferPhase.failed, message: noLink)));
    await settle(tester);
    expect(
      find.descendant(
        of: find.byType(AlertDialog),
        matching: find.text(noLink),
      ),
      findsOneWidget,
    );
    await tap(tester, 'Only me');
    await tap(tester, 'Try again');
    expect(core.calls, contains('files.retry t1 private 24'));
    expect(core.calls.where((c) => c.startsWith('files.send')), hasLength(1));
    // Until the core reports, it does not fall back to the old failure.
    expect(find.text('Try again'), findsNothing);
    // The link exists by now: its choices are settled, only the wait is repeated.
    core.emit(
      TransferEvent(
        share(TransferPhase.failed, message: noLink, linkMade: true),
      ),
    );
    await settle(tester);
    expect(find.text('Who can open it'), findsNothing);
    expect(find.text('Try again'), findsOneWidget);
  });

  testWidgets('too much for one link is said before anything is sent', (
    tester,
  ) async {
    const tooMuch = 'Up to 2 GB can be shared as one link.';
    final core = FakeCore()
      ..sendError = failure('file_too_large', tooMuch);
    await shareNew(tester, core);
    await tap(tester, 'Create link');
    expect(find.text(tooMuch), findsOneWidget);
    expect(find.text('Create link'), findsNothing);
    expect(find.text('Try again'), findsOneWidget);
    await tap(tester, 'Cancel');
    expect(core.calls.where((c) => c.startsWith('files.cancel')), isEmpty);
  });

  testWidgets('Cancel stops the upload', (tester) async {
    final core = FakeCore();
    await shareNew(tester, core);
    await tap(tester, 'Create link');
    await tap(tester, 'Cancel');
    expect(core.calls, contains('files.cancel t1'));
    expect(find.byType(AlertDialog), findsNothing);
  });

  testWidgets('Free offers no link that is open to anyone', (tester) async {
    final core = FakeCore()
      ..rules = const ShareRules(defaultAccess: 'public', signIn: true);
    await shareNew(tester, core);
    expect(find.text('Anyone with the link'), findsNothing);
    expect(
      find.text('Anyone with the link: in Pro, or on your own edge.'),
      findsOneWidget,
    );
    await tap(tester, 'Create link');
    expect(core.calls, contains('files.send m1 private 24'));
  });

  testWidgets('without a machine that can hold files it says so', (
    tester,
  ) async {
    final core = FakeCore()..onMachines = () async => MachineList([laptop]);
    await pumpApp(tester, core);
    await openFiles(tester);
    await tester.tap(find.byTooltip('Share a file or folder'));
    await settle(tester);
    expect(
      find.text(
        'No machine can host files right now. Bring a machine online to share.',
      ),
      findsOneWidget,
    );
    expect(core.calls, isNot(contains('files.pick')));
  });

  testWidgets('received files are shared as a link through a machine', (
    tester,
  ) async {
    final core = FakeCore()
      ..onInbox = () async =>
          InboxList([InboxFile(id: 'f1', name: 'report.pdf', size: 1536)]);
    await pumpApp(tester, core);
    await openFiles(tester);
    await tester.tap(find.byTooltip('Actions for report.pdf'));
    await settle(tester);
    await tap(tester, 'Share link…');
    expect(core.calls, contains('inbox.localFiles f1'));
    await tap(tester, 'Create link');
    expect(core.calls, contains('files.send m1 public 24'));
  });

  testWidgets('the people of a link go with it', (tester) async {
    final core = FakeCore()
      ..rules = const ShareRules(defaultAccess: 'public', signIn: true);
    await shareNew(tester, core);
    expect(find.text('Emails'), findsNothing);
    await tap(tester, 'People I choose');
    await tester.enterText(find.byType(TextField), 'ana@example.test ');
    await tap(tester, 'Create link');
    expect(
      core.calls,
      contains('files.send m1 private ana@example.test 24'),
    );
  });

  testWidgets('what Android stopped is said once at the next start', (
    tester,
  ) async {
    const notice =
        'Sharing holiday did not finish because Paperboat was stopped. Choose the files again.';
    final core = FakeCore()
      ..state = const CoreState(
        signedIn: true,
        account: ada,
        vpn: VpnState.off,
        notice: notice,
      );
    await pumpApp(tester, core);
    await settle(tester);
    expect(find.text(notice), findsOneWidget);
  });
}
