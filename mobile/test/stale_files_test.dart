// What the Files page shows must not stay behind what happened: each test is one order of answers and events that did.
import 'dart:async';

import 'package:flutter_test/flutter_test.dart';
import 'package:paperboat/core/files_models.dart';
import 'package:paperboat/core/models.dart';

import 'fake_core.dart';
import 'harness.dart';

const _asked = FileRequest(
  id: 'r1',
  sourceName: 'laptop',
  destinationId: 'm1',
  destinationName: 'nas',
  files: [(name: 'invoice.pdf', size: 10)],
  fileCount: 1,
  totalBytes: 10,
);

/// A download's event, as the core sends it.
Transfer _download(String state, {String? inboxId}) => Transfer.fromJson({
  'transferId': 'd1',
  'machineId': 'm1',
  'name': 'a.txt',
  'sent': 0,
  'size': 4,
  'state': state,
  'incoming': true,
  'inboxId': ?inboxId,
});

void main() {
  testWidgets('an older read of the Inbox does not bring Receiving back', (
    tester,
  ) async {
    final core = FakeCore();
    final files = (await pumpApp(tester, core)).files;
    final answers = <Completer<InboxList>>[];
    core.onInbox = () => (answers..add(Completer())).last.future;
    final older = files.loadInbox();
    final newer = files.loadInbox();
    answers[1].complete(const InboxList([]));
    answers[0].complete(const InboxList([], receiving: true));
    await Future.wait([older, newer]);
    expect(files.receiving, isFalse);
  });

  testWidgets(
    'a download whose events come before its id is one, not a receive',
    (tester) async {
      final files = (await pumpApp(tester, FakeCore())).files;
      files.onTransfer(_download('preparing'));
      expect(files.receiving, isFalse);
      files.onTransfer(_download('done', inboxId: 'a.txt'));
      String? saved;
      await files.download(
        'm1',
        const RemoteFile(id: 'f1', name: 'a.txt', size: 4),
        whenSaved: (name) => saved = name,
      );
      expect(files.receiving, isFalse);
      expect(files.isDownload('d1'), isTrue);
      expect(saved, 'a.txt', reason: 'it was saved before the id was known');
    },
  );

  testWidgets('the open Files page reads requests and the Inbox again', (
    tester,
  ) async {
    final core = FakeCore();
    await pumpApp(tester, core);
    await openDrawerTo(tester, 'Files');
    core.requests = [_asked];
    core.onInbox = () async => const InboxList([], receiving: true);
    await tester.pump(const Duration(seconds: 30));
    await settle(tester);
    expect(find.text('Waiting for you'), findsOneWidget);
    expect(find.text('Receiving'), findsOneWidget);
  });

  testWidgets('an older read does not bring an approved request back', (
    tester,
  ) async {
    final core = FakeCore()..requests = [_asked];
    final files = (await pumpApp(tester, core)).files;
    await files.loadShared();
    expect(files.requests, hasLength(1));
    final held = core.requestsGate = Completer<void>();
    final older = files.loadShared();
    core.requestsGate = null;
    await files.decide(files.requests.single, approve: true);
    await settle(tester);
    held.complete();
    await older;
    await settle(tester);
    expect(files.requests, isEmpty);
  });
}
