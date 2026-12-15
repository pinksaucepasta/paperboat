import 'package:material_ui/material_ui.dart';

/// Paperboat's blue: the console's `--brand` (console/app/globals.css, oklch(0.513 0.236 264.4)) in sRGB.
/// The default colour scheme is generated from it, and the logo uses it.
const brandBlue = Color(0xFF1D52EB);

/// Text styles that are not part of the Material text theme. Body text is the Android system font.
abstract final class AppText {
  /// Addresses, codes and names: JetBrains Mono, as in the console and the terminal.
  static TextStyle mono({double size = 14, double weight = 400}) => TextStyle(
    fontFamily: 'JetBrainsMono',
    fontSize: size,
    height: 1.43,
    fontWeight: FontWeight.values[(weight / 100).round() - 1],
  );

  /// The wordmark, set as the brand guidelines say: Figtree, 600 on light grounds and 500 reversed on blue.
  static TextStyle wordmark(double size, {bool reversed = false}) => TextStyle(
    fontFamily: 'Figtree',
    fontSize: size,
    height: 1,
    fontWeight: reversed ? FontWeight.w500 : FontWeight.w600,
    letterSpacing: -0.025 * size,
  );
}

/// The default scheme: Material's tonal palette generated from the brand blue.
ColorScheme brandScheme(Brightness brightness) => ColorScheme.fromSeed(
  seedColor: brandBlue,
  brightness: brightness,
  // Fidelity keeps the primary at the brand's own chroma; the default variant turns it into a dull slate.
  dynamicSchemeVariant: DynamicSchemeVariant.fidelity,
);

/// Material 3 with the Expressive typography and button variants (material_ui 1.14; navigation, switches and
/// cards have no Expressive variant there yet, so they stay standard Material 3). Everything else is the
/// component default: shapes, motion, state layers, system font. Predictive back is on for page routes.
ThemeData buildTheme(ColorScheme scheme) {
  const expressive = StyleVariant.material3Expressive;
  return ThemeData(
    useMaterial3: true,
    colorScheme: scheme,
    typography: Typography.material2025(colorScheme: scheme),
    pageTransitionsTheme: const PageTransitionsTheme(
      builders: {
        TargetPlatform.android: PredictiveBackPageTransitionsBuilder(),
      },
    ),
    filledButtonTheme: const FilledButtonThemeData(variant: expressive),
    outlinedButtonTheme: const OutlinedButtonThemeData(variant: expressive),
    textButtonTheme: const TextButtonThemeData(variant: expressive),
    iconButtonTheme: const IconButtonThemeData(variant: expressive),
    snackBarTheme: const SnackBarThemeData(behavior: SnackBarBehavior.floating),
    bottomSheetTheme: const BottomSheetThemeData(showDragHandle: true),
  );
}
