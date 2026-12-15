import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:paperboat/theme/app_theme.dart';
import 'package:paperboat/theme/icons.dart';
import 'package:paperboat/theme/tokens.dart';

import 'fake_core.dart';
import 'harness.dart';

Future<void> openSettings(WidgetTester tester) async {
  await tester.tap(find.text('Settings'));
  await settle(tester);
}

Color scaffoldColor(WidgetTester tester) =>
    Theme.of(tester.element(find.byType(Scaffold).first))
        .scaffoldBackgroundColor;

void main() {
  testWidgets('shows the account, phone, server and version', (tester) async {
    await pumpApp(tester, FakeCore());
    await openSettings(tester);
    expect(find.text('ada@example.test'), findsOneWidget);
    expect(find.text('Pixel 9'), findsOneWidget);
    expect(find.text('https://server.example.test'), findsOneWidget);
    expect(find.text('0.1.0 (1)'), findsOneWidget);
    expect(find.text('Signed in on this phone as a Phone'), findsOneWidget);
  });

  testWidgets('the theme follows the system and can be set', (tester) async {
    final models = await pumpApp(tester, FakeCore());
    expect(scaffoldColor(tester), Tokens.light.background);

    await openSettings(tester);
    await tester.tap(find.text('Dark'));
    await settle(tester);
    expect(scaffoldColor(tester), Tokens.dark.background);
    expect(models.settings.themeMode, ThemeMode.dark);

    await tester.tap(find.text('Light'));
    await settle(tester);
    expect(scaffoldColor(tester), Tokens.light.background);
  });

  testWidgets('the theme choices show the current one and apply at once', (
    tester,
  ) async {
    final handle = tester.ensureSemantics();
    final models = await pumpApp(tester, FakeCore());
    await openSettings(tester);
    expect(find.bySemanticsLabel('System theme'), findsOneWidget);
    expect(find.byIcon(PhIcons.check), findsOneWidget); // the chosen card
    await tester.tap(find.text('Light'));
    await settle(tester);
    expect(models.settings.themeMode, ThemeMode.light);
    expect(find.bySemanticsLabel('Light theme'), findsOneWidget);
    await tester.tap(find.text('System'));
    await settle(tester);
    expect(models.settings.themeMode, ThemeMode.system);
    handle.dispose();
  });

  testWidgets('every theme keeps readable status and navigation bar icons', (
    tester,
  ) async {
    final dark = buildTheme(Brightness.dark).appBarTheme.systemOverlayStyle!;
    final light = buildTheme(Brightness.light).appBarTheme.systemOverlayStyle!;
    expect(dark.statusBarIconBrightness, Brightness.light);
    expect(light.statusBarIconBrightness, Brightness.dark);
    expect(dark.systemNavigationBarColor, Tokens.dark.background);
    expect(light.systemNavigationBarColor, Tokens.light.background);
  });

  testWidgets('a saved dark theme starts dark', (tester) async {
    await pumpApp(
      tester,
      FakeCore(),
      stored: const {'onboarded': 'yes', 'themeMode': 'dark'},
    );
    expect(scaffoldColor(tester), Tokens.dark.background);
    expect(find.text('nas'), findsOneWidget);
  });

  test('both themes use the console tokens', () {
    final light = buildTheme(Brightness.light);
    final dark = buildTheme(Brightness.dark);
    expect(light.colorScheme.primary, Tokens.brand);
    expect(dark.colorScheme.surface, Tokens.dark.background);
    expect(light.colorScheme.onSurface, Tokens.light.foreground);
    expect(light.textTheme.bodyMedium?.fontFamily, 'Geist');
    expect(light.textTheme.titleLarge?.fontFamily, 'Figtree');
  });

  testWidgets('terminal text size steps and is saved', (tester) async {
    final models = await pumpApp(tester, FakeCore());
    await openSettings(tester);
    expect(find.text('14'), findsOneWidget);
    await tester.tap(find.byTooltip('Larger terminal text'));
    await settle(tester);
    expect(find.text('15'), findsOneWidget);
    expect(models.settings.fontSize, 15);
    await tester.tap(find.byTooltip('Smaller terminal text'));
    await tester.tap(find.byTooltip('Smaller terminal text'));
    await settle(tester);
    expect(models.settings.fontSize, 13);
  });

  testWidgets('vibration feedback can be turned off', (tester) async {
    final models = await pumpApp(tester, FakeCore());
    await openSettings(tester);
    expect(models.settings.haptics, isTrue);
    await tester.tap(find.text('Vibration feedback'));
    await settle(tester);
    expect(models.settings.haptics, isFalse);
  });

  testWidgets('Sign out asks first, then signs out and returns to sign-in', (
    tester,
  ) async {
    final core = FakeCore();
    await pumpApp(tester, core);
    await openSettings(tester);
    await tester.scrollUntilVisible(find.text('Sign out'), 200);
    await tester.tap(find.text('Sign out'));
    await settle(tester);
    expect(find.text('Sign out of Paperboat on this phone?'), findsOneWidget);

    await tester.tap(find.text('Cancel'));
    await settle(tester);
    expect(core.calls, isNot(contains('signOut')));

    await tester.tap(find.text('Sign out'));
    await settle(tester);
    await tester.tap(find.widgetWithText(TextButton, 'Sign out'));
    await settle(tester);
    expect(core.calls, contains('signOut'));
    expect(find.text('Sign in to Paperboat'), findsOneWidget);
  });

  testWidgets('a sign-out that fails says why and stays signed in', (
    tester,
  ) async {
    final core = FakeCore()
      ..onSignOut = () async => throw failure(
        'network',
        'Paperboat could not sign out. Check the connection.',
      );
    await pumpApp(tester, core);
    await openSettings(tester);
    await tester.scrollUntilVisible(find.text('Sign out'), 200);
    await tester.tap(find.text('Sign out'));
    await settle(tester);
    await tester.tap(find.widgetWithText(TextButton, 'Sign out'));
    await settle(tester);
    expect(
      find.text('Paperboat could not sign out. Check the connection.'),
      findsOneWidget,
    );
    expect(find.text('Sign in to Paperboat'), findsNothing);
  });
}
