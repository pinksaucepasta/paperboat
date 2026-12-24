import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';
import 'package:paperboat/core/events.dart';
import 'package:paperboat/core/models.dart';
import 'package:paperboat/state/composer_model.dart';
import 'package:paperboat/state/files_model.dart';
import 'package:paperboat/state/settings.dart';
import 'package:paperboat/theme/motion.dart';

import 'fake_core.dart';
import 'harness.dart';

void main() {
  test('paths are quoted for the machine\'s shell, as the console does', () {
    expect(
      quoteRemotePath('/home/a/Inbox/photo.jpg'),
      '/home/a/Inbox/photo.jpg',
    );
    expect(
      quoteRemotePath('/home/a/Paperboat Inbox/it\'s here.jpg'),
      '\'/home/a/Paperboat Inbox/it\'"\'"\'s here.jpg\'',
    );
    expect(quoteRemotePath('/tmp/a"b \$(x)'), '\'/tmp/a"b \$(x)\'');
    expect(quoteRemotePath(r'C:\Users\a\photo.jpg'), r'C:\Users\a\photo.jpg');
    expect(
      quoteRemotePath(r'C:\Users\a b\Paperboat Inbox\photo (2).jpg'),
      r'"C:\Users\a b\Paperboat Inbox\photo (2).jpg"',
    );
    for (final bad in [
      '/tmp/a\nrm -rf /',
      '/tmp/a\r',
      '/tmp/a\x1b[201~',
      'relative/path',
      r'C:\a\%PATH%.jpg',
      r'C:\a\x".jpg',
      r'C:\a\$(x).jpg',
    ]) {
      expect(() => quoteRemotePath(bad), throwsFormatException, reason: bad);
    }
    expect(
      composedText('look at\nthese  ', ['/tmp/a b', '/tmp/c']),
      'look at\nthese \'/tmp/a b\' /tmp/c',
    );
    expect(composedText('  ', ['/tmp/c']), '/tmp/c');
    expect(composedText('only text', const []), 'only text');
  });

  Future<FakeCore> open(WidgetTester tester) async {
    final core = FakeCore()
      ..onPick = () async => const [
        LocalFile(uri: 'content://x/1', name: 'one.jpg', size: 3),
      ];
    await pumpApp(tester, core);
    await tester.tap(find.text('nas'));
    await settle(tester);
    await tester.tap(find.text('New terminal'));
    await settle(tester);
    core.emit(TerminalEvent(handle: 'h1', phase: TerminalPhase.attached));
    await settle(tester);
    await tester.tap(find.byTooltip('Write a prompt'));
    await settle(tester);
    return core;
  }

  Future<void> addPhoto(WidgetTester tester) async {
    await tester.tap(find.byTooltip('Add a picture'));
    await settle(tester);
    await tester.tap(find.text('Choose photos'));
    await settle(tester);
  }

  void transfer(FakeCore core, TransferPhase phase, {List<String>? paths}) =>
      core.emit(
        TransferEvent(
          Transfer(
            id: 't1',
            name: 'one.jpg',
            size: 3,
            sent: 1,
            phase: phase,
            paths: paths ?? const [],
          ),
        ),
      );

  testWidgets(
    'the upload is retried after a failure, then text and path are pasted',
    (tester) async {
      final core = await open(tester);
      await tester.enterText(find.byType(TextField), 'what is this');
      await addPhoto(tester);
      await tester.tap(find.text('Send'));
      await settle(tester);
      transfer(core, TransferPhase.failed);
      await settle(tester);
      expect(find.text('Try again'), findsOneWidget);
      expect(find.text('what is this'), findsOneWidget);
      await tester.tap(find.text('Try again'));
      await settle(tester);
      expect(core.calls, containsAll(['files.pick photos', 'files.retry t1']));
      expect(
        terminalControllers['h1']!.calls,
        isNot(contains(startsWith('submit'))),
      );
      transfer(
        core,
        TransferPhase.done,
        paths: ['/home/a/Paperboat Inbox/one.jpg'],
      );
      await settle(tester);
      expect(
        terminalControllers['h1']!.calls,
        contains("submit what is this '/home/a/Paperboat Inbox/one.jpg' enter"),
      );
      expect(find.byType(TextField), findsNothing);
    },
  );

  testWidgets(
    'a draft stays through closing, and long press pastes without Enter',
    (tester) async {
      await open(tester);
      await tester.enterText(find.byType(TextField), 'keep me');
      await tester.tap(find.byTooltip('Close the composer'));
      await settle(tester);
      await tester.tap(find.byTooltip('Write a prompt'));
      await settle(tester);
      expect(find.text('keep me'), findsOneWidget);
      await tester.longPress(find.text('Send'));
      await settle(tester);
      await tester.tap(find.text('Paste without Enter'));
      await settle(tester);
      expect(terminalControllers['h1']!.calls, contains('submit keep me'));
    },
  );

  testWidgets('send is off with a reason while reconnecting', (tester) async {
    final core = await open(tester);
    await tester.enterText(find.byType(TextField), 'later');
    core.emit(TerminalEvent(handle: 'h1', phase: TerminalPhase.reconnecting));
    await settle(tester);
    expect(
      find.text('Send waits for the terminal to reconnect.'),
      findsOneWidget,
    );
    expect(
      tester
          .widget<FilledButton>(find.widgetWithText(FilledButton, 'Send'))
          .onPressed,
      isNull,
    );
  });

  test('the text outlives the app, in its own storage', () async {
    final store = MemorySettingsStore();
    Future<ComposerModel> model() async {
      final core = FakeCore();
      final settings = await Settings.load(store);
      return ComposerModel(
        core,
        FilesModel(core, Haptics(settings), settings),
        settings,
      );
    }

    (await model()).setText('m/s', 'half a thought');
    final again = await model();
    expect(again.draft('m/s').text, 'half a thought');
    again.sent('m/s');
    expect((await model()).draft('m/s').text, '');
  });
}
