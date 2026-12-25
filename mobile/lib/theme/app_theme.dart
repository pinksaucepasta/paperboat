import 'package:material_ui/material_ui.dart';

/// Paperboat's blue: the console's `--brand` (packages/ui/styles/globals.css, oklch(0.513 0.236 264.4)) in sRGB.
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

/// The default scheme, built from the brand's own colours (brand/styles/brand.css, and the console's neutral greys in
/// dark): neutral surfaces, the brand blue for primary actions only, and a pale blue wash for what is selected.
/// ColorScheme.fromSeed turned the blue into loud periwinkle containers with dark-navy text on them everywhere.
/// test/theme_contrast_test.dart holds every text/background pair of it to WCAG AA.
ColorScheme brandScheme(Brightness brightness) => brightness == Brightness.light
    ? const ColorScheme(
        brightness: Brightness.light,
        primary: brandBlue, // --cobalt
        onPrimary: Color(0xFFFFFFFF),
        primaryContainer: Color(0xFFDCE6FF), // --hull, a touch deeper
        onPrimaryContainer: Color(0xFF0B2A8F),
        secondary: Color(0xFF4A4A48),
        onSecondary: Color(0xFFFFFFFF),
        secondaryContainer: Color(0xFFDCE6FF), // selected: a pale blue wash
        onSecondaryContainer: Color(0xFF10204D),
        tertiary: Color(0xFF8A5100), // --warn
        onTertiary: Color(0xFFFFFFFF),
        tertiaryContainer: Color(0xFFFDF0D8),
        onTertiaryContainer: Color(0xFF4A2C00),
        error: Color(0xFFC4271F),
        onError: Color(0xFFFFFFFF),
        errorContainer: Color(0xFFFDE8E6),
        onErrorContainer: Color(0xFF5C0B07),
        surface: Color(0xFFFAFAF9), // --ground
        onSurface: Color(0xFF141414), // --ink
        onSurfaceVariant: Color(0xFF5F5F5D),
        surfaceContainerLowest: Color(0xFFFFFFFF), // --paper
        surfaceContainerLow: Color(0xFFF6F6F5), // --surface
        surfaceContainer: Color(0xFFF1F1EF),
        surfaceContainerHigh: Color(0xFFECECEA), // --surface-strong
        surfaceContainerHighest: Color(0xFFE6E6E3),
        surfaceDim: Color(0xFFE6E6E3),
        surfaceBright: Color(0xFFFFFFFF),
        outline: Color(0xFF767673),
        outlineVariant: Color(0xFFE1E1DE), // --rule
        shadow: Color(0xFF000000),
        scrim: Color(0xFF000000),
        inverseSurface: Color(0xFF2A2A2A),
        onInverseSurface: Color(0xFFFAFAF9),
        inversePrimary: Color(0xFFA8C4FE),
        surfaceTint: Color(0x00000000),
      )
    : const ColorScheme(
        brightness: Brightness.dark,
        primary: Color(0xFF7EA3FB), // the brand's sky, lifted for a dark ground
        onPrimary: Color(0xFF06133A),
        primaryContainer: Color(0xFF1C2C5C),
        onPrimaryContainer: Color(0xFFDBE6FF),
        secondary: Color(0xFFC4C4C4),
        onSecondary: Color(0xFF1A1A1A),
        secondaryContainer: Color(0xFF26314F),
        onSecondaryContainer: Color(0xFFE3EBFF),
        tertiary: Color(0xFFFFB95C),
        onTertiary: Color(0xFF3D2400),
        tertiaryContainer: Color(0xFF4A3000),
        onTertiaryContainer: Color(0xFFFFE0B2),
        error: Color(0xFFF2706B),
        onError: Color(0xFF3B0905),
        errorContainer: Color(0xFF5C1612),
        onErrorContainer: Color(0xFFFFDAD6),
        surface: Color(0xFF121212), // the console's dark background
        onSurface: Color(0xFFF5F5F5),
        onSurfaceVariant: Color(0xFFA3A3A3),
        surfaceContainerLowest: Color(0xFF0D0D0D),
        surfaceContainerLow: Color(0xFF181818),
        surfaceContainer: Color(0xFF1D1D1D),
        surfaceContainerHigh: Color(0xFF262626),
        surfaceContainerHighest: Color(0xFF303030),
        surfaceDim: Color(0xFF121212),
        surfaceBright: Color(0xFF303030),
        outline: Color(0xFF878787),
        outlineVariant: Color(0xFF2E2E2E),
        shadow: Color(0xFF000000),
        scrim: Color(0xFF000000),
        inverseSurface: Color(0xFFE8E8E8),
        onInverseSurface: Color(0xFF1A1A1A),
        inversePrimary: Color(0xFF1D52EB),
        surfaceTint: Color(0x00000000),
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
    // Every search box (widgets/search_field.dart and Home's): 48 high, flat, its own spacing from what is in it.
    searchBarTheme: const SearchBarThemeData(
      elevation: WidgetStatePropertyAll(0),
      padding: WidgetStatePropertyAll(EdgeInsets.zero),
      constraints: BoxConstraints(minHeight: 48),
    ),
    // One plain bar on every screen: AppBar tints itself with surfaceContainer once a list scrolls under it.
    appBarTheme: AppBarThemeData(
      backgroundColor: scheme.surface,
      scrolledUnderElevation: 0,
    ),
    // A selected row keeps its normal text; the check says it is chosen (ListTile paints selected text primary).
    listTileTheme: ListTileThemeData(selectedColor: scheme.onSurface),
    snackBarTheme: const SnackBarThemeData(behavior: SnackBarBehavior.floating),
    bottomSheetTheme: const BottomSheetThemeData(showDragHandle: true),
  );
}
