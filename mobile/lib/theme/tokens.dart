import 'package:material_ui/material_ui.dart';

/// The console's design tokens (console/app/globals.css), OKLCH converted to sRGB.
/// Neutrals are pure greys; blue appears only where it means something.
@immutable
class Tokens {
  const Tokens({
    required this.background,
    required this.foreground,
    required this.surface,
    required this.card,
    required this.popover,
    required this.accent,
    required this.secondary,
    required this.mutedForeground,
    required this.border,
    required this.divider,
    required this.primaryForeground,
    required this.brandInk,
    required this.destructive,
    required this.success,
    required this.amber,
    required this.terminalBackground,
    required this.terminalForeground,
  });

  static const brandFrom = Color(0xFF4275F8);
  static const brand = Color(0xFF1D52EB);
  static const brandTo = Color(0xFF0F3DD8);
  static const hull = Color(0xFFEAF0FF);

  static const light = Tokens(
    background: Color(0xFFFFFFFF),
    foreground: Color(0xFF0D0D0D),
    surface: Color(0xFFF7F7F7),
    card: Color(0xFFFFFFFF),
    popover: Color(0xFFFFFFFF),
    accent: Color(0xFFF0F0F0),
    secondary: Color(0xFFF4F4F4),
    mutedForeground: Color(0xFF6C6C6C),
    border: Color(0xFFE7E7E7),
    divider: Color(0xFFEEEEEE),
    primaryForeground: Color(0xFFFAFAFA),
    brandInk: Color(0xFF1D52EB),
    destructive: Color(0xFFDC2627),
    success: Color(0xFF10AE65),
    amber: Color(0xFFE48E26),
    terminalBackground: Color(0xFFFFFFFF),
    terminalForeground: Color(0xFF0D0D0D),
  );

  static const dark = Tokens(
    background: Color(0xFF121212),
    foreground: Color(0xFFF5F5F5),
    surface: Color(0xFF191919),
    card: Color(0xFF191919),
    popover: Color(0xFF1C1C1C),
    accent: Color(0xFF242424),
    secondary: Color(0xFF222222),
    mutedForeground: Color(0xFF9B9B9B),
    border: Color(0xFF252525),
    divider: Color(0xFF1E1E1E),
    primaryForeground: Color(0xFFFCFCFC),
    brandInk: Color(0xFF5287FF),
    destructive: Color(0xFFF75D5C),
    success: Color(0xFF22C373),
    amber: Color(0xFFF7AC4D),
    terminalBackground: Color(0xFF121212),
    terminalForeground: Color(0xFFF5F5F5),
  );

  final Color background;
  final Color foreground;

  /// Filled panels; the console uses these instead of outlines.
  final Color surface;
  final Color card;
  final Color popover;
  final Color accent;
  final Color secondary;
  final Color mutedForeground;
  final Color border;

  /// Lines between list rows.
  final Color divider;
  final Color primaryForeground;

  /// Blue for text, links and focus on this theme's background.
  final Color brandInk;
  final Color destructive;

  /// Online and connected.
  final Color success;

  /// Relay and edge paths.
  final Color amber;
  final Color terminalBackground;
  final Color terminalForeground;

  static Tokens of(BuildContext context) =>
      Theme.of(context).brightness == Brightness.dark ? dark : light;
}

/// Console radii (`--radius` 10px).
abstract final class Radii {
  static const sm = 6.0;
  static const md = 8.0;
  static const lg = 10.0;
  static const xl = 14.0;
  static const sheet = 18.0;
}

/// A 4px unit, as the console's Tailwind spacing.
abstract final class Space {
  static const x1 = 4.0;
  static const x2 = 8.0;
  static const x3 = 12.0;
  static const x4 = 16.0;
  static const x6 = 24.0;
  static const x8 = 32.0;
}
