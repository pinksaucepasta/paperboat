import 'package:flutter/rendering.dart' show RenderParagraph;
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';
import 'package:paperboat/core/events.dart';
import 'package:paperboat/core/models.dart';
import 'package:paperboat/state/app_models.dart';
import 'package:paperboat/state/session_model.dart';
import 'package:paperboat/ui/settings_screen.dart';
import 'package:paperboat/ui/update_banner.dart';
import 'package:paperboat/ui/workspace_switcher.dart';

import 'fake_core.dart';
import 'harness.dart';

const grace = Account(id: 'a2', email: 'grace@example.test');

const adaSaved = SavedAccount(
  id: 'slot-ada',
  accountId: 'a1',
  email: 'ada@example.test',
  displayName: 'Ada',
);
const graceSaved = SavedAccount(
  id: 'slot-grace',
  accountId: 'a2',
  email: 'grace@example.test',
  serverUrl: 'https://pb.selfhost.test',
  customServer: true,
);

/// Ada in use, Grace signed in on the device too.
FakeCore twoAccounts() => FakeCore()
  ..savedAccounts = [
    const SavedAccount(
      id: 'slot-ada',
      accountId: 'a1',
      email: 'ada@example.test',
      displayName: 'Ada',
      current: true,
    ),
    graceSaved,
  ]
  ..accountStates = {
    'slot-grace': const CoreState(
      signedIn: true,
      account: grace,
      vpn: VpnState.off,
    ),
    '': const CoreState(signedIn: false, vpn: VpnState.off),
  };

Future<void> openSwitcher(WidgetTester tester) async {
  await tester.tap(find.byTooltip('Open navigation menu'));
  await settle(tester);
  await tester.tap(find.byType(WorkspaceTile));
  await settle(tester);
}

final inSheet = find.byType(BottomSheet);

/// Grace's setting as read while she was in use: her address shows.
const graceShown = {'emailShown': 'a2'};

void main() {
  // One flag for the whole phone showed a hidden address in the row of another account.
  testWidgets('each account row follows its own Hide my email', (tester) async {
    await pumpApp(tester, twoAccounts());
    await openSwitcher(tester);
    Finder row(String text) =>
        find.descendant(of: inSheet, matching: find.text(text));
    expect(row('ada@example.test'), findsOneWidget);
    // Never read for Grace: hidden.
    expect(row('grace@example.test'), findsNothing);
    expect(row('Hidden email'), findsOneWidget);
  });

  // One account per device: using another meant signing out and in again, and the switcher only knew workspaces.
  testWidgets(
    'the switcher lists the accounts and switches without a sign-in',
    (tester) async {
      final core = twoAccounts();
      final models = await pumpApp(tester, core, stored: graceShown);
      await openSwitcher(tester);
      expect(
        find.descendant(of: inSheet, matching: find.text('Ada')),
        findsOneWidget,
      );
      // Another server says so under the account.
      expect(
        find.descendant(of: inSheet, matching: find.text('pb.selfhost.test')),
        findsOneWidget,
      );

      await tester.tap(
        find.descendant(of: inSheet, matching: find.text('grace@example.test')),
      );
      await settle(tester);
      expect(core.calls, contains('account.switch slot-grace'));
      expect(core.calls, isNot(contains('signIn.start')));
      expect(models.session.phase, SessionPhase.signedIn);
      expect(models.session.account?.email, 'grace@example.test');
      expect(inSheet, findsNothing);
    },
  );

  // Switching was only in the drawer's workspace sheet; Settings showed the account and nothing to do with it.
  testWidgets('Settings: the account card lists the accounts and switches', (
    tester,
  ) async {
    final core = twoAccounts();
    final models = await pumpApp(tester, core, stored: graceShown);
    final cacheScope = models.pages.scope;
    await tester.tap(find.byTooltip('Account and settings'));
    await settle(tester);
    await tester.tap(find.widgetWithIcon(ListTile, Icons.unfold_more));
    await settle(tester);
    expect(core.calls, contains('accounts.list'));
    expect(
      find.descendant(of: inSheet, matching: find.text('Add account')),
      findsOneWidget,
    );
    // The account in use is marked; the other one switches without a sign-in.
    await tester.tap(
      find.descendant(of: inSheet, matching: find.text('grace@example.test')),
    );
    await settle(tester);
    expect(core.calls, contains('account.switch slot-grace'));
    expect(core.calls, isNot(contains('signIn.start')));
    expect(models.session.account?.email, 'grace@example.test');
    // The first account's list pages are gone from the cache.
    expect(models.pages.scope, greaterThan(cacheScope));
    expect(inSheet, findsNothing);
    // The app starts over in the account switched to, as at launch: Settings showed the account left, so it closes
    // with the sheet (it used to look open only because the animated pop outlasted the test's wait).
    expect(find.byType(SettingsScreen), findsNothing);
    expect(find.byTooltip('Account and settings'), findsOneWidget);
  });

  // ListTile.selected paints the row's text in the primary colour; the check marks the account, the text stays normal.
  testWidgets('Settings: the account in use has a check and normal text', (
    tester,
  ) async {
    await pumpApp(tester, twoAccounts(), stored: graceShown);
    await tester.tap(find.byTooltip('Account and settings'));
    await settle(tester);
    await tester.tap(find.widgetWithIcon(ListTile, Icons.unfold_more));
    await settle(tester);
    final ada = find.descendant(of: inSheet, matching: find.text('Ada'));
    expect(
      find.descendant(of: inSheet, matching: find.byIcon(Icons.check)),
      findsOneWidget,
    );
    expect(
      tester.renderObject<RenderParagraph>(ada).text.style?.color,
      Theme.of(tester.element(ada)).colorScheme.onSurface,
    );
  });

  testWidgets('Settings: a refused switch says why and stays in the sheet', (
    tester,
  ) async {
    final core = twoAccounts()..accountStates.remove('slot-grace');
    final models = await pumpApp(tester, core, stored: graceShown);
    core.emit(const VpnEvent(VpnState(VpnPhase.on, address: '100.127.0.1')));
    await settle(tester);
    expect(models.vpn.state.phase, VpnPhase.on);
    await tester.tap(find.byTooltip('Account and settings'));
    await settle(tester);
    await tester.tap(find.widgetWithIcon(ListTile, Icons.unfold_more));
    await settle(tester);
    await tester.tap(
      find.descendant(of: inSheet, matching: find.text('grace@example.test')),
    );
    await settle(tester);
    expect(
      find.text('This account is no longer signed in on this phone.'),
      findsOneWidget,
    );
    expect(inSheet, findsOneWidget);
    expect(models.session.account?.email, 'ada@example.test');
    // The VPN is stopped before the core is asked, so the state shown is read again (the fake core says off); and
    // the list too: the account the core no longer has is gone from it.
    expect(models.vpn.state.phase, VpnPhase.off);
    expect(
      find.descendant(of: inSheet, matching: find.text('grace@example.test')),
      findsNothing,
    );
  });

  testWidgets('a refused switch says why and stays in the account', (
    tester,
  ) async {
    final core = twoAccounts()..accountStates.remove('slot-grace');
    final models = await pumpApp(tester, core, stored: graceShown);
    await openSwitcher(tester);
    await tester.tap(
      find.descendant(of: inSheet, matching: find.text('grace@example.test')),
    );
    await settle(tester);
    expect(
      find.text('This account is no longer signed in on this phone.'),
      findsOneWidget,
    );
    expect(models.session.account?.email, 'ada@example.test');
  });

  testWidgets(
    'Add account signs in one more, and the saved ones stay one tap away',
    (tester) async {
      final core = twoAccounts();
      final models = await pumpApp(tester, core, stored: graceShown);
      await openSwitcher(tester);
      await tester.tap(find.text('Add account'));
      await settle(tester);
      expect(core.calls, contains('account.switch '));
      expect(find.text('Sign in to Paperboat'), findsOneWidget);

      // Ada and Grace are still signed in: going back needs no sign-in.
      core.savedAccounts = [adaSaved, graceSaved];
      core.accountStates['slot-ada'] = const CoreState(
        signedIn: true,
        account: ada,
        vpn: VpnState.off,
      );
      await models
          .start(); // the sign-in screen reads the accounts when it opens
      await settle(tester);
      expect(
        find.text('Or continue with an account on this phone'),
        findsOneWidget,
      );
      await tester.tap(find.text('Ada'));
      await settle(tester);
      expect(core.calls, contains('account.switch slot-ada'));
      expect(models.session.account?.email, 'ada@example.test');
    },
  );

  testWidgets('signing out of one account opens the one used last', (
    tester,
  ) async {
    final core = twoAccounts()
      ..afterSignOut = const CoreState(
        signedIn: true,
        account: grace,
        vpn: VpnState.off,
      )
      ..onSignOut = () async =>
          'This phone is signed out, but its server was unreachable.';
    final models = await pumpApp(tester, core, stored: graceShown);
    await models.signOut();
    await settle(tester);
    expect(models.session.phase, SessionPhase.signedIn);
    expect(models.session.account?.email, 'grace@example.test');
    expect(
      find.text('This phone is signed out, but its server was unreachable.'),
      findsOneWidget,
    );
  });

  testWidgets('the last sign-out goes to sign-in with no saved accounts', (
    tester,
  ) async {
    final core = FakeCore();
    final models = await pumpApp(tester, core, stored: graceShown);
    await models.signOut();
    await settle(tester);
    expect(models.session.phase, SessionPhase.signedOut);
    expect(find.text('Sign in to Paperboat'), findsOneWidget);
    expect(
      find.text('Or continue with an account on this phone'),
      findsNothing,
    );
  });

  // The server refusing this app version showed "Run `pb update`" and nothing lasting.
  testWidgets('a refused app version keeps a banner up at Home', (
    tester,
  ) async {
    final core = FakeCore();
    await pumpApp(tester, core, stored: graceShown);
    expect(find.textContaining('no longer supported'), findsNothing);
    core.emit(
      const UpdateEvent(
        'This version of the Paperboat app is no longer supported. Update the app, then try again.',
      ),
    );
    await settle(tester);
    expect(
      find.text(
        'This version of Paperboat is no longer supported. Update the app.',
      ),
      findsOneWidget,
    );
  });

  testWidgets('the update banner opens where the app is downloaded from', (
    tester,
  ) async {
    final core = FakeCore();
    final models = await pumpApp(tester, core, stored: graceShown);
    const url = 'https://downloads.example.test/app-release.apk';
    await tester.pumpWidget(
      AppScope(
        models: models,
        child: const MaterialApp(
          home: Scaffold(body: UpdateBanner(downloadUrl: url)),
        ),
      ),
    );
    await tester.tap(find.text('Update'));
    expect(core.calls, contains('browser.open $url'));
  });

  testWidgets(
    'the error reports switch reaches the core, at start and on change',
    (tester) async {
      final core = FakeCore();
      final models = await pumpApp(
        tester,
        core,
        stored: {'errorReports': 'off'},
      );
      expect(models.settings.errorReports, isFalse);
      expect(core.errorReports, isFalse);
      models.settings.setErrorReports(true);
      await settle(tester);
      expect(core.errorReports, isTrue);
      expect(core.calls.where((c) => c.startsWith('reporting.set')), [
        'reporting.set false',
        'reporting.set true',
      ]);
    },
  );
}
