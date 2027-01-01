import 'dart:async';

import 'package:flutter_test/flutter_test.dart';
import 'package:paperboat/core/core.dart';
import 'package:paperboat/core/models.dart';

import 'fake_core.dart';
import 'harness.dart';

void main() {
  testWidgets('the sign-in code is kept out of screenshots while it shows', (
    tester,
  ) async {
    final wait = Completer<Account>();
    final core = FakeCore()
      ..state = const CoreState(signedIn: false, vpn: VpnState.off)
      ..onSignInWait = () => wait.future;
    await pumpApp(tester, core);
    expect(core.protection, isEmpty);

    await tester.tap(find.text('Sign in'));
    await settle(tester);
    expect(find.text('ABCD-EFGH'), findsOneWidget);
    expect(core.protection.values, [ScreenProtection.secure]);

    await tester.tap(find.text('Cancel'));
    wait.completeError(failure('cancelled', 'Sign-in was cancelled.'));
    await settle(tester);
    expect(core.protection, isEmpty);
  });

  testWidgets('an open terminal is kept out of recents until it closes', (
    tester,
  ) async {
    final core = FakeCore();
    await pumpApp(tester, core);
    await tester.tap(find.text('nas'));
    await settle(tester);
    await tester.tap(find.text('New terminal'));
    await settle(tester);
    expect(core.protection.values, [ScreenProtection.recents]);

    await tester.pageBack();
    await settle(tester);
    expect(core.protection, isEmpty);
  });
}
