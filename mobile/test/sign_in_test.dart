import 'dart:async';

import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';
import 'package:paperboat/core/events.dart';
import 'package:paperboat/core/models.dart';

import 'fake_core.dart';
import 'harness.dart';

FakeCore signedOut() =>
    FakeCore()..state = const CoreState(signedIn: false, vpn: VpnState.off);

void main() {
  testWidgets('shows the code, opens the page, and signs in when approved', (
    tester,
  ) async {
    final approve = Completer<Account>();
    final core = signedOut()..onSignInWait = () => approve.future;
    await pumpApp(tester, core);
    expect(find.text('Sign in to Paperboat'), findsOneWidget);

    await tester.tap(find.text('Sign in'));
    await settle(tester);
    expect(find.text('ABCD-EFGH'), findsOneWidget);
    expect(find.text('https://sign-in.example.test/device'), findsOneWidget);
    expect(find.text('Waiting for approval'), findsOneWidget);
    expect(
      core.calls,
      contains('browser.open https://sign-in.example.test/device?code=ABCD'),
    );

    approve.complete(ada);
    await settle(tester);
    expect(find.text('nas'), findsOneWidget);
    expect(find.text('Sign in to Paperboat'), findsNothing);
  });

  testWidgets('Open sign-in page opens the page again', (tester) async {
    final core = signedOut()..onSignInWait = () => Completer<Account>().future;
    await pumpApp(tester, core);
    await tester.tap(find.text('Sign in'));
    await settle(tester);
    await tester.tap(find.text('Open sign-in page'));
    await settle(tester);
    expect(core.calls.where((c) => c.startsWith('browser.open')).length, 2);
  });

  for (final failed in {
    'access_denied':
        'Sign-in was denied in the browser. Start again if that was a mistake.',
    'expired': 'The sign-in code expired before it was approved. Start again for a new code.',
    'network': 'Paperboat could not start sign-in. Check the connection and try again.',
  }.entries) {
    testWidgets('${failed.key} shows the message and Try again', (
      tester,
    ) async {
      final core = signedOut()
        ..onSignInWait = () async => throw failure(failed.key, failed.value);
      await pumpApp(tester, core);
      await tester.tap(find.text('Sign in'));
      await settle(tester);
      expect(find.text('Sign-in failed'), findsOneWidget);
      expect(find.text(failed.value), findsOneWidget);

      core.onSignInWait = () async => ada;
      await tester.tap(find.text('Try again'));
      await settle(tester);
      expect(find.text('nas'), findsOneWidget);
    });
  }

  testWidgets('Cancel returns to the start without an error', (tester) async {
    final wait = Completer<Account>();
    final core = signedOut()..onSignInWait = () => wait.future;
    await pumpApp(tester, core);
    await tester.tap(find.text('Sign in'));
    await settle(tester);

    await tester.tap(find.text('Cancel'));
    wait.completeError(
      failure('cancelled', 'Sign-in was cancelled. Start again.'),
    );
    await settle(tester);
    expect(core.calls, contains('signIn.cancel'));
    expect(find.text('Sign in to Paperboat'), findsOneWidget);
    expect(find.text('Sign-in failed'), findsNothing);
  });

  testWidgets('a revoked session returns to sign-in with the message', (
    tester,
  ) async {
    final core = FakeCore();
    await pumpApp(tester, core);
    expect(find.text('nas'), findsOneWidget);

    core.emit(const SessionEvent('This device was signed out. Sign in again.'));
    await settle(tester);
    expect(find.text('Sign in to Paperboat'), findsOneWidget);
    expect(
      find.text('This device was signed out. Sign in again.'),
      findsOneWidget,
    );
  });

  testWidgets('onboarding is skippable and shown once', (tester) async {
    final core = signedOut();
    final models = await pumpApp(tester, core, stored: const {});
    expect(find.text('Open a terminal on any machine'), findsOneWidget);

    await tester.tap(find.text('Next'));
    await settle(tester);
    expect(find.text('Send and receive files'), findsOneWidget);
    await tester.tap(find.text('Next'));
    await settle(tester);
    expect(find.text('Get started'), findsOneWidget);

    await tester.tap(find.text('Get started'));
    await settle(tester);
    expect(find.text('Sign in to Paperboat'), findsOneWidget);
    expect(models.settings.onboarded, isTrue);
  });

  testWidgets('Skip goes straight to sign-in', (tester) async {
    await pumpApp(tester, signedOut(), stored: const {});
    await tester.tap(find.text('Skip'));
    await settle(tester);
    expect(find.text('Sign in to Paperboat'), findsOneWidget);
  });

  testWidgets('a start failure shows its message and Try again', (
    tester,
  ) async {
    const message =
        'Paperboat could not start its network on this device. Restart the app.';
    final core = FakeCore()..initError = failure('internal', message);
    await pumpApp(tester, core);
    expect(find.text('Paperboat could not start'), findsOneWidget);
    expect(find.text(message), findsOneWidget);

    await tester.tap(find.text('Try again'));
    await settle(tester);
    expect(find.text('nas'), findsOneWidget);
  });

  testWidgets('a different server is checked, shown, and can be undone', (
    tester,
  ) async {
    final core = signedOut();
    await pumpApp(tester, core);
    await tester.tap(find.text('Use a different server'));
    await settle(tester);

    core.onSetServer = (url) async =>
        throw failure('invalid_request', 'Enter the server’s https address.');
    await tester.enterText(find.byType(TextField), 'http://pb.example.test');
    await tester.tap(find.text('Use server'));
    await settle(tester);
    expect(find.text('Enter the server’s https address.'), findsOneWidget);

    core.onSetServer = (url) async => CoreState(
      signedIn: false,
      vpn: VpnState.off,
      serverUrl: 'https://pb.example.test',
      customServer: true,
    );
    await tester.enterText(find.byType(TextField), 'pb.example.test');
    await tester.tap(find.text('Use server'));
    await settle(tester);
    expect(core.calls, contains('server.set pb.example.test'));
    expect(find.text('Server: https://pb.example.test'), findsOneWidget);

    await tester.tap(find.text('Change server'));
    await settle(tester);
    core.onSetServer = (url) async =>
        const CoreState(signedIn: false, vpn: VpnState.off);
    await tester.tap(find.text('Use Paperboat’s server'));
    await settle(tester);
    expect(core.calls, contains('server.set '));
    expect(find.textContaining('Server:'), findsNothing);
  });
}
