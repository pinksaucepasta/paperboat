import 'package:flutter/services.dart';
import 'package:material_ui/material_ui.dart';

import 'tokens.dart';

const _geist = 'Geist';
const _figtree = 'Figtree';
const _mono = 'JetBrainsMono';

FontWeight _weight(double w) => FontWeight.values[(w / 100).round() - 1];

TextStyle _style(
  String family,
  double size,
  double line,
  double weight, {
  double tracking = 0,
}) => TextStyle(
  fontFamily: family,
  fontSize: size,
  height: line / size,
  fontWeight: _weight(weight),
  fontVariations: [FontVariation('wght', weight)],
  letterSpacing: tracking * size,
);

/// Text styles that are not part of the Material text theme.
abstract final class AppText {
  /// Addresses, codes and names: JetBrains Mono, a step below the body.
  static TextStyle mono({double size = 14, double weight = 400}) =>
      _style(_mono, size, size * 1.43, weight);

  /// The wordmark: Figtree, 600 on light grounds and 500 reversed on blue.
  static TextStyle wordmark(double size, {bool reversed = false}) =>
      _style(_figtree, size, size, reversed ? 500 : 600, tracking: -0.025);
}

TextTheme _textTheme() => TextTheme(
  displayMedium: _style(_mono, 36, 44, 500),
  displaySmall: _style(_figtree, 28, 34, 600, tracking: -0.03),
  headlineSmall: _style(_figtree, 22, 28, 600, tracking: -0.02),
  titleLarge: _style(_figtree, 18, 24, 500, tracking: -0.01),
  titleMedium: _style(_geist, 15, 22, 500),
  titleSmall: _style(_geist, 13, 18, 500),
  bodyLarge: _style(_geist, 15, 22, 400),
  bodyMedium: _style(_geist, 15, 22, 400),
  bodySmall: _style(_geist, 13, 18, 400),
  labelLarge: _style(_geist, 15, 22, 500),
  labelMedium: _style(_geist, 13, 18, 500),
  labelSmall: _style(_geist, 12, 16, 500),
);

ThemeData buildTheme(Brightness brightness) {
  final t = brightness == Brightness.dark ? Tokens.dark : Tokens.light;
  final snackAction = brightness == Brightness.dark
      ? Tokens.light.brandInk
      : Tokens.dark.brandInk;
  final scheme = ColorScheme(
    brightness: brightness,
    primary: Tokens.brand,
    onPrimary: t.primaryForeground,
    secondary: t.secondary,
    onSecondary: t.foreground,
    secondaryContainer: t.accent,
    onSecondaryContainer: t.foreground,
    error: t.destructive,
    onError: Tokens.light.primaryForeground,
    surface: t.background,
    onSurface: t.foreground,
    onSurfaceVariant: t.mutedForeground,
    surfaceTint: Colors.transparent,
    surfaceContainerLowest: t.background,
    surfaceContainerLow: t.surface,
    surfaceContainer: t.surface,
    surfaceContainerHigh: t.popover,
    surfaceContainerHighest: t.accent,
    outline: t.mutedForeground,
    outlineVariant: t.border,
  );
  // A 2px blue ring on focus, for D-pad use; [rest] is the border otherwise.
  WidgetStateProperty<BorderSide?> ring([BorderSide? rest]) =>
      WidgetStateProperty.resolveWith<BorderSide?>(
        (states) => states.contains(WidgetState.focused)
            ? BorderSide(color: t.brandInk, width: 2)
            : rest,
      );
  final shape = RoundedRectangleBorder(
    borderRadius: BorderRadius.circular(Radii.lg),
  );
  ButtonStyle button(ButtonStyle style, [BorderSide? rest]) =>
      style.copyWith(side: ring(rest));

  return ThemeData(
    useMaterial3: true,
    brightness: brightness,
    colorScheme: scheme,
    scaffoldBackgroundColor: t.background,
    canvasColor: t.background,
    fontFamily: _geist,
    textTheme: _textTheme().apply(
      bodyColor: t.foreground,
      displayColor: t.foreground,
    ),
    dividerTheme: DividerThemeData(color: t.divider, thickness: 1, space: 1),
    focusColor: t.brandInk.withValues(alpha: 0.12),
    pageTransitionsTheme: const PageTransitionsTheme(
      builders: {
        TargetPlatform.android: PredictiveBackPageTransitionsBuilder(),
      },
    ),
    appBarTheme: AppBarTheme(
      backgroundColor: t.background,
      foregroundColor: t.foreground,
      surfaceTintColor: Colors.transparent,
      elevation: 0,
      scrolledUnderElevation: 0,
      centerTitle: false,
      // The status and navigation bars follow the theme, so switching it never leaves unreadable icons.
      systemOverlayStyle: SystemUiOverlayStyle(
        statusBarColor: Colors.transparent,
        statusBarIconBrightness: brightness == Brightness.dark
            ? Brightness.light
            : Brightness.dark,
        statusBarBrightness: brightness,
        systemNavigationBarColor: t.background,
        systemNavigationBarIconBrightness: brightness == Brightness.dark
            ? Brightness.light
            : Brightness.dark,
      ),
      titleTextStyle: _style(
        _figtree,
        18,
        24,
        500,
        tracking: -0.01,
      ).copyWith(color: t.foreground),
    ),
    navigationBarTheme: NavigationBarThemeData(
      backgroundColor: t.background,
      surfaceTintColor: Colors.transparent,
      indicatorColor: t.accent,
      height: 68,
      labelTextStyle: WidgetStateProperty.resolveWith(
        (states) => _style(_geist, 13, 18, 500).copyWith(
          color: states.contains(WidgetState.selected)
              ? t.foreground
              : t.mutedForeground,
        ),
      ),
      iconTheme: WidgetStateProperty.resolveWith(
        (states) => IconThemeData(
          size: 24,
          color: states.contains(WidgetState.selected)
              ? t.foreground
              : t.mutedForeground,
        ),
      ),
    ),
    navigationRailTheme: NavigationRailThemeData(
      backgroundColor: t.background,
      indicatorColor: t.accent,
      selectedIconTheme: IconThemeData(color: t.foreground),
      unselectedIconTheme: IconThemeData(color: t.mutedForeground),
      selectedLabelTextStyle: _style(
        _geist,
        13,
        18,
        500,
      ).copyWith(color: t.foreground),
      unselectedLabelTextStyle: _style(
        _geist,
        13,
        18,
        500,
      ).copyWith(color: t.mutedForeground),
    ),
    filledButtonTheme: FilledButtonThemeData(
      style: button(
        FilledButton.styleFrom(
          minimumSize: const Size(64, 48),
          shape: shape,
          textStyle: _style(_geist, 15, 22, 500),
        ),
      ),
    ),
    outlinedButtonTheme: OutlinedButtonThemeData(
      style: button(
        OutlinedButton.styleFrom(
          minimumSize: const Size(64, 48),
          shape: shape,
          foregroundColor: t.foreground,
          side: BorderSide(color: t.border),
          textStyle: _style(_geist, 15, 22, 500),
        ),
        BorderSide(color: t.border),
      ),
    ),
    textButtonTheme: TextButtonThemeData(
      style: button(
        TextButton.styleFrom(
          minimumSize: const Size(48, 48),
          shape: shape,
          foregroundColor: t.brandInk,
          textStyle: _style(_geist, 15, 22, 500),
        ),
      ),
    ),
    iconButtonTheme: IconButtonThemeData(
      style: button(
        IconButton.styleFrom(
          minimumSize: const Size(48, 48),
          foregroundColor: t.foreground,
        ),
      ),
    ),
    segmentedButtonTheme: SegmentedButtonThemeData(
      style: SegmentedButton.styleFrom(
        foregroundColor: t.mutedForeground,
        selectedForegroundColor: t.foreground,
        selectedBackgroundColor: t.accent,
        side: BorderSide(color: t.border),
      ),
    ),
    switchTheme: SwitchThemeData(
      thumbColor: const WidgetStatePropertyAll(Colors.white),
      trackColor: WidgetStateProperty.resolveWith(
        (states) => states.contains(WidgetState.selected)
            ? Tokens.brand
            : t.mutedForeground.withValues(alpha: 0.5),
      ),
      trackOutlineColor: const WidgetStatePropertyAll(Colors.transparent),
    ),
    progressIndicatorTheme: ProgressIndicatorThemeData(
      color: t.brandInk,
      linearTrackColor: t.accent,
    ),
    bottomSheetTheme: BottomSheetThemeData(
      backgroundColor: t.popover,
      surfaceTintColor: Colors.transparent,
      showDragHandle: true,
      shape: const RoundedRectangleBorder(
        borderRadius: BorderRadius.vertical(top: Radius.circular(Radii.sheet)),
      ),
    ),
    snackBarTheme: SnackBarThemeData(
      behavior: SnackBarBehavior.floating,
      backgroundColor: brightness == Brightness.dark
          ? Tokens.light.background
          : Tokens.dark.background,
      contentTextStyle: _style(_geist, 15, 22, 400).copyWith(
        color: brightness == Brightness.dark
            ? Tokens.light.foreground
            : Tokens.dark.foreground,
      ),
      actionTextColor: snackAction,
      shape: shape,
    ),
    textSelectionTheme: TextSelectionThemeData(
      cursorColor: t.brandInk,
      selectionColor: t.brandInk.withValues(alpha: 0.25),
    ),
  );
}
