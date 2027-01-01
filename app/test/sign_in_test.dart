import 'dart:async';

import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';
import 'package:paperboat/core/events.dart';
import 'package:paperboat/core/models.dart';
import 'package:paperboat/widgets/qr_view.dart';

import 'fake_core.dart';
import 'harness.dart';

FakeCore signedOut() =>
    FakeCore()..state = const CoreState(signedIn: false, vpn: VpnState.off);

void main() {
  testWidgets(
    'the logo and title are in the middle, the buttons at the bottom',
    (tester) async {
      await pumpApp(tester, signedOut());
      final title = tester.getCenter(find.text('Sign in to Paperboat')).dy;
      final button = tester
          .getCenter(find.widgetWithText(FilledButton, 'Sign in'))
          .dy;
      final server = tester.getCenter(find.text('Use a different server')).dy;
      // The screen is 800 high: the title is near the middle, the controls in thumb reach.
      expect(title, inInclusiveRange(250, 450));
      expect(button, greaterThan(650));
      expect(server, greaterThan(button));
    },
  );

  testWidgets('the code stays on one line on a small phone with large text', (
    tester,
  ) async {
    final core = signedOut()..onSignInWait = () => Completer<Account>().future;
    await pumpApp(tester, core, size: const Size(320, 568), textScale: 2);
    await reach(tester, find.text('Sign in'));
    await tester.tap(find.text('Sign in'));
    await settle(tester);
    // One line of it is 104 high at this text size, before it is scaled to the card.
    final code = find.widgetWithText(SelectableText, 'ABCD-EFGH');
    expect(tester.getSize(code).height, lessThan(150));
    expect(tester.takeException(), isNull);
  });

  testWidgets('a server link shows the address and changes nothing until the '
      'person agrees', (tester) async {
    final core = signedOut();
    await pumpApp(tester, core);
    const link = ServerLinkEvent('https://pb.example.test');
    core.emit(link);
    await settle(tester);
    expect(find.text('Use this server?'), findsOneWidget);
    expect(
      find.widgetWithText(TextField, 'https://pb.example.test'),
      findsOneWidget,
    );
    await tester.tap(find.text('Cancel'));
    await settle(tester);
    expect(core.calls.where((c) => c.startsWith('server.set')), isEmpty);

    core.emit(link);
    await settle(tester);
    await tester.tap(find.text('Use server'));
    await settle(tester);
    expect(core.calls, contains('server.set https://pb.example.test'));
  });

  testWidgets('a link’s address is shown whole and as it will be used', (
    tester,
  ) async {
    final core = signedOut();
    await pumpApp(tester, core);
    core.emit(const ServerLinkEvent(' \n\n '));
    await settle(tester);
    expect(find.text('Use this server?'), findsNothing);

    final long = 'https://paperboat.${'team.' * 30}example.test';
    core.emit(ServerLinkEvent('\n\n\n\n$long\n'));
    await settle(tester);
    final field = tester.widget<TextField>(
      find.widgetWithText(TextField, long),
    );
    // No line limit: nothing of it is scrolled out of sight.
    expect(field.maxLines, isNull);
    await tester.ensureVisible(find.text('Use server'));
    await tester.tap(find.text('Use server'));
    await settle(tester);
    expect(core.calls, contains('server.set $long'));
  });

  testWidgets('a second link does not put a dialog over the first', (
    tester,
  ) async {
    final core = signedOut();
    await pumpApp(tester, core);
    core.emit(const ServerLinkEvent('https://pb.example.test'));
    await settle(tester);
    core.emit(const ServerLinkEvent('https://other.example.test'));
    await settle(tester);
    expect(find.text('Use this server?'), findsOneWidget);
    await tester.tap(find.text('Use server'));
    await settle(tester);
    expect(core.calls.where((c) => c.startsWith('server.set')), [
      'server.set https://pb.example.test',
    ]);
  });

  testWidgets('a link that arrives during a sign-in is forgotten', (
    tester,
  ) async {
    final core = signedOut()..onSignInWait = () => Completer<Account>().future;
    await pumpApp(tester, core);
    await tester.tap(find.text('Sign in'));
    await settle(tester);
    core.emit(const ServerLinkEvent('https://pb.example.test'));
    await settle(tester);
    await tester.tap(find.text('Cancel'));
    await settle(tester);
    expect(find.text('Use this server?'), findsNothing);
  });

  testWidgets('a server link while signed in says to sign out first', (
    tester,
  ) async {
    final core = FakeCore();
    await pumpApp(tester, core);
    core.emit(const ServerLinkEvent('https://pb.example.test'));
    await settle(tester);
    expect(
      find.text('Sign out before using https://pb.example.test.'),
      findsOneWidget,
    );
    expect(core.calls.where((c) => c.startsWith('server.set')), isEmpty);
  });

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
    expect(
      find.text('Approve only if the page shows this code.'),
      findsOneWidget,
    );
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

  testWidgets(
    'the device is named at sign-in: the model name, or what was typed',
    (tester) async {
      final core = signedOut()
        ..onSignInWait = () => Completer<Account>().future;
      await pumpApp(tester, core);
      await settle(tester);
      expect(find.widgetWithText(TextField, 'Pixel 9'), findsOneWidget);
      await tester.tap(find.text('Sign in'));
      await settle(tester);
      expect(core.signInDeviceName, 'Pixel 9');
      await tester.tap(find.text('Cancel'));
      await settle(tester);
      await tester.enterText(find.byType(TextField), '  Kitchen phone ');
      await tester.tap(find.text('Sign in'));
      await settle(tester);
      expect(core.signInDeviceName, 'Kitchen phone');
    },
  );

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
    'approval_pending':
        'Waiting for approval. An admin of this server has to let you in.',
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

  testWidgets('the sign-in page address is also a QR code', (tester) async {
    final handle = tester.ensureSemantics();
    final core = signedOut()..onSignInWait = () => Completer<Account>().future;
    await pumpApp(tester, core);
    await tester.tap(find.text('Sign in'));
    await settle(tester);
    expect(find.byType(QrView), findsNothing); // this device opened the page
    await tester.ensureVisible(find.text('Use another device'));
    await tester.tap(find.text('Use another device'));
    await settle(tester);
    expect(find.text('https://sign-in.example.test/device'), findsOneWidget);
    final qr = tester.widget<QrView>(find.byType(QrView));
    expect(qr.data, 'https://sign-in.example.test/device?code=ABCD');
    expect(
      find.bySemanticsLabel(RegExp('QR code of the sign-in page')),
      findsOneWidget,
    );
    handle.dispose();
  });

  testWidgets('without a browser the QR code and address show at once', (
    tester,
  ) async {
    final core = signedOut()
      ..browserError = failure('unavailable', 'No browser.')
      ..onSignInWait = () => Completer<Account>().future;
    await pumpApp(tester, core);
    await tester.tap(find.text('Sign in'));
    await settle(tester);
    expect(find.byType(QrView), findsOneWidget);
    expect(find.text('https://sign-in.example.test/device'), findsOneWidget);
  });

  testWidgets('Back leaves the step, not the app', (tester) async {
    final core = signedOut()..onSignInWait = () => Completer<Account>().future;
    await pumpApp(tester, core);
    await tester.tap(find.text('Sign in'));
    await settle(tester);
    await tester.binding.handlePopRoute();
    await settle(tester);
    expect(core.calls, contains('signIn.cancel'));
    expect(find.text('Sign in to Paperboat'), findsOneWidget);
    expect(find.text('ABCD-EFGH'), findsNothing);
  });

  testWidgets('a phone on its side scrolls to the button', (tester) async {
    await pumpApp(tester, signedOut(), size: const Size(640, 300));
    expect(tester.takeException(), isNull);
    await tester.ensureVisible(find.text('Sign in'));
    await tester.tap(find.text('Sign in'));
    await settle(tester);
    expect(tester.takeException(), isNull);
  });

  testWidgets('Cancel works while the code is still being fetched', (
    tester,
  ) async {
    final fetch = Completer<SignInStart>();
    final core = signedOut()..onSignInStart = () => fetch.future;
    await pumpApp(tester, core);
    await tester.tap(find.text('Sign in'));
    await settle(tester);
    expect(find.widgetWithText(OutlinedButton, 'Cancel'), findsOneWidget);

    await tester.tap(find.text('Cancel'));
    await settle(tester);
    expect(find.widgetWithText(FilledButton, 'Sign in'), findsOneWidget);
    expect(core.calls, contains('signIn.cancel'));

    // The code arrives after the cancel: it is dropped and the core is told again, never waited on.
    fetch.complete(
      const SignInStart(
        userCode: 'LATE-CODE',
        verificationUri: 'https://sign-in.example.test/device',
        verificationUriComplete: 'https://sign-in.example.test/device?code=L',
        expiresIn: 600,
      ),
    );
    await settle(tester);
    expect(find.text('LATE-CODE'), findsNothing);
    expect(core.calls.where((c) => c == 'signIn.cancel').length, 2);
    expect(core.calls, isNot(contains('signIn.wait')));
    expect(find.widgetWithText(FilledButton, 'Sign in'), findsOneWidget);
  });

  testWidgets('a revoked session returns to sign-in with the message', (
    tester,
  ) async {
    final core = FakeCore();
    await pumpApp(tester, core);
    expect(find.text('nas'), findsOneWidget);

    core.emit(const SessionEvent('This phone was signed out. Sign in again.'));
    await settle(tester);
    expect(find.text('Sign in to Paperboat'), findsOneWidget);
    expect(
      find.text('This phone was signed out. Sign in again.'),
      findsOneWidget,
    );
  });

  testWidgets('first launch goes straight to sign-in', (tester) async {
    await pumpApp(tester, signedOut(), stored: const {});
    expect(find.text('Sign in to Paperboat'), findsOneWidget);
  });

  testWidgets('a start failure shows its message and Try again', (
    tester,
  ) async {
    const message =
        'Paperboat could not start its network on this phone. Restart the app.';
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
    // The sign-in screen's device-name field stays under the dialog.
    final serverField = find.descendant(
      of: find.byType(AlertDialog),
      matching: find.byType(TextField),
    );
    await pumpApp(tester, core);
    await tester.tap(find.text('Use a different server'));
    await settle(tester);

    core.onSetServer = (url) async =>
        throw failure('invalid_request', 'Enter the server’s https address.');
    await tester.enterText(serverField, 'http://pb.example.test');
    await tester.tap(find.text('Use server'));
    await settle(tester);
    expect(find.text('Enter the server’s https address.'), findsOneWidget);

    core.onSetServer = (url) async => CoreState(
      signedIn: false,
      vpn: VpnState.off,
      serverUrl: 'https://pb.example.test',
      customServer: true,
    );
    await tester.enterText(serverField, 'pb.example.test');
    await tester.tap(find.text('Use server'));
    await settle(tester);
    expect(core.calls, contains('server.set https://pb.example.test'));
    expect(find.text('Server: https://pb.example.test'), findsOneWidget);

    await tester.tap(find.text('Change server'));
    await settle(tester);
    core.onSetServer = (url) async =>
        const CoreState(signedIn: false, vpn: VpnState.off);
    await tester.tap(find.text('Use Paperboat’s server'));
    await settle(tester);
    expect(core.calls, contains('server.set '));
    expect(find.textContaining('Server:'), findsNothing);
    expect(core.errorReports, isTrue); // on by default with every server
  });
}
