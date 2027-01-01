import 'package:dynamic_color_testing/dynamic_color_testing.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';
import 'package:paperboat/core/events.dart';
import 'package:paperboat/core/models.dart';
import 'package:paperboat/theme/app_theme.dart';

import 'fake_core.dart';
import 'harness.dart';

Future<void> openSettings(WidgetTester tester) async {
  await tester.tap(find.byTooltip('Account and settings'));
  await settle(tester);
}

/// Scrolls the settings list until [finder] is on the screen, as a person would.
Future<void> reveal(WidgetTester tester, Finder finder) async {
  await tester.scrollUntilVisible(finder, 200);
  await tester.ensureVisible(finder);
  await settle(tester);
}

Color scaffoldColor(WidgetTester tester) =>
    Theme.of(tester.element(find.byType(Scaffold).first))
        .scaffoldBackgroundColor;

void main() {
  testWidgets('shows the account', (tester) async {
    await pumpApp(tester, FakeCore());
    await openSettings(tester);
    expect(find.text('ada@example.test'), findsOneWidget);
  });

  testWidgets('hiding the email is kept on the account and hides it here', (
    tester,
  ) async {
    final core = FakeCore();
    await pumpApp(tester, core);
    await openSettings(tester);
    await reveal(tester, find.text('Hide my email'));
    await tester.tap(find.text('Hide my email'));
    await settle(tester);
    expect(core.calls, contains('account.setHideEmail true'));
    await tester.scrollUntilVisible(find.text('Hidden email'), -200);
    expect(find.text('ada@example.test'), findsNothing);

    // Changed in the console: the app reads it again.
    core
      ..emailHidden = false
      ..emit(const DataChangedEvent({'preferences'}));
    await settle(tester);
    expect(find.text('ada@example.test'), findsOneWidget);
  });

  testWidgets('a failed read of Hide my email shows no address', (
    tester,
  ) async {
    final core = FakeCore()
      ..hideEmailError = failure('unavailable', 'Offline.');
    await pumpApp(tester, core);
    await openSettings(tester);
    expect(find.text('Hidden email'), findsOneWidget);
    expect(find.text('ada@example.test'), findsNothing);
  });

  testWidgets('the theme follows the system and can be set', (tester) async {
    final models = await pumpApp(tester, FakeCore());
    expect(scaffoldColor(tester), brandScheme(Brightness.light).surface);

    await openSettings(tester);
    await tester.tap(find.text('Dark'));
    await settle(tester);
    expect(scaffoldColor(tester), brandScheme(Brightness.dark).surface);
    expect(models.settings.themeMode, ThemeMode.dark);

    await tester.tap(find.text('Light'));
    await settle(tester);
    expect(scaffoldColor(tester), brandScheme(Brightness.light).surface);
  });

  testWidgets('the theme choices show the current one and apply at once', (
    tester,
  ) async {
    final models = await pumpApp(tester, FakeCore());
    await openSettings(tester);
    Set<ThemeMode> chosen() => tester
        .widget<SegmentedButton<ThemeMode>>(
          find.byType(SegmentedButton<ThemeMode>),
        )
        .selected;
    expect(chosen(), {ThemeMode.system});
    await tester.tap(find.text('Light'));
    await settle(tester);
    expect(models.settings.themeMode, ThemeMode.light);
    expect(chosen(), {ThemeMode.light});
    await tester.tap(find.text('System'));
    await settle(tester);
    expect(models.settings.themeMode, ThemeMode.system);
  });

  testWidgets('a saved dark theme starts dark', (tester) async {
    await pumpApp(tester, FakeCore(), stored: const {'themeMode': 'dark'});
    expect(scaffoldColor(tester), brandScheme(Brightness.dark).surface);
    expect(find.text('nas'), findsOneWidget);
  });

  test('the default scheme is the brand blue, light and dark', () {
    for (final brightness in Brightness.values) {
      final theme = buildTheme(brandScheme(brightness));
      expect(theme.colorScheme, brandScheme(brightness));
      expect(theme.colorScheme.brightness, brightness);
      // Light's primary is the brand's cobalt; dark's is the lighter blue that holds contrast on near-black.
      expect(
        theme.colorScheme.primary,
        brightness == Brightness.light ? brandBlue : isNot(brandBlue),
      );
      expect(theme.useMaterial3, isTrue);
    }
  });

  testWidgets(
    'wallpaper colours are offered where the OS has them and applied',
    (tester) async {
      DynamicColorTestingUtils.setMockDynamicColors(
        corePalette: SampleCorePalettes.green,
      );
      final models = await pumpApp(tester, FakeCore());
      expect(scaffoldColor(tester), brandScheme(Brightness.light).surface);
      final brandPrimary = Theme.of(tester.element(find.byType(Scaffold).first))
          .colorScheme
          .primary;

      await openSettings(tester);
      expect(find.text('Use wallpaper colors'), findsOneWidget);
      await tester.tap(find.text('Use wallpaper colors'));
      await settle(tester);
      expect(models.settings.dynamicColor, isTrue);
      expect(
        Theme.of(tester.element(find.byType(Scaffold).first))
            .colorScheme
            .primary,
        isNot(brandPrimary),
      );

      await tester.tap(find.text('Use wallpaper colors'));
      await settle(tester);
      expect(models.settings.dynamicColor, isFalse);
      expect(
        Theme.of(tester.element(find.byType(Scaffold).first))
            .colorScheme
            .primary,
        brandPrimary,
      );
    },
  );

  testWidgets('wallpaper colours are hidden where the OS has none', (
    tester,
  ) async {
    await pumpApp(tester, FakeCore());
    await openSettings(tester);
    expect(find.text('Use wallpaper colors'), findsNothing);
  });

  testWidgets('being signed out while Settings is open returns to sign-in', (
    tester,
  ) async {
    final core = FakeCore();
    await pumpApp(tester, core);
    await openSettings(tester);
    expect(find.text('Appearance'), findsOneWidget);
    core.emit(const SessionEvent('This phone was signed out. Sign in again.'));
    await settle(tester);
    expect(find.text('Sign in to Paperboat'), findsOneWidget);
  });

  testWidgets('terminal text size steps and is saved', (tester) async {
    final models = await pumpApp(tester, FakeCore());
    await openSettings(tester);
    await reveal(tester, find.text('Terminal settings'));
    await tester.tap(find.text('Terminal settings'));
    await settle(tester);
    expect(find.text('14'), findsOneWidget);
    await tester.tap(find.byTooltip('Larger terminal text'));
    await settle(tester);
    expect(find.text('15'), findsOneWidget);
    expect(models.settings.fontSize, 15);
    await tester.tap(find.byTooltip('Smaller terminal text'));
    await tester.tap(find.byTooltip('Smaller terminal text'));
    await settle(tester);
    // Steps are a tenth of the size, at least 1: 15 − 2 = 13, 13 − 1 = 12.
    expect(models.settings.fontSize, 12);
  });

  testWidgets('vibration feedback can be turned off', (tester) async {
    final models = await pumpApp(tester, FakeCore());
    await openSettings(tester);
    expect(models.settings.haptics, isTrue);
    await reveal(tester, find.text('Vibration feedback'));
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
    await reveal(tester, find.text('Sign out'));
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
    await reveal(tester, find.text('Sign out'));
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

  testWidgets('the phone IP is in Settings, not on the home', (tester) async {
    final core = FakeCore();
    await pumpApp(tester, core);
    core.emit(const VpnEvent(VpnState(VpnPhase.on, address: '100.127.0.1')));
    await settle(tester);
    expect(find.text('100.127.0.1'), findsNothing);
    await openSettings(tester);
    expect(find.text('100.127.0.1'), findsOneWidget);
    await tester.tap(find.byTooltip('Copy app IP'));
    await settle(tester);
    expect(find.text('App IP copied'), findsOneWidget);
  });

  testWidgets('Settings does not name this phone: it is a machine', (
    tester,
  ) async {
    await pumpApp(tester, FakeCore());
    await openSettings(tester);
    expect(find.text('This phone'), findsNothing);
    expect(find.text('Pixel 9'), findsNothing);
  });
}
