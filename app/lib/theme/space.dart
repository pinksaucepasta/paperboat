import 'dart:math';

import 'package:material_ui/material_ui.dart';

import 'app_theme.dart';

/// A 4dp unit, as Material's layout grid.
abstract final class Space {
  static const x1 = 4.0;
  static const x2 = 8.0;
  static const x3 = 12.0;
  static const x4 = 16.0;
  static const x6 = 24.0;
  static const x8 = 32.0;

  /// How wide a page's content gets on a tablet; wider lines are hard to read.
  static const page = 720.0;

  /// Room under a list whose page has a floating button, so the last row can scroll clear of it.
  static const fab = 88.0;

  /// The padding of a list that sets its own: [bottom] above Android's navigation bar, which the app draws under.
  static EdgeInsets list(BuildContext context, {double bottom = x4}) =>
      EdgeInsets.only(bottom: bottom + MediaQuery.paddingOf(context).bottom);

  /// [list] for a list that fills a whole screen: its rows keep to [page], and the sides still scroll.
  static EdgeInsets screen(BuildContext context) =>
      list(context) +
      EdgeInsets.symmetric(
        horizontal: max(0.0, (MediaQuery.sizeOf(context).width - page) / 2),
      );
}

/// Online and relay colors. Material has no semantic green or amber, so these are fixed per brightness.
extension StatusColors on ColorScheme {
  Color get success => brightness == Brightness.dark
      ? const Color(0xFF6DD58C)
      : const Color(0xFF146C2E);

  Color get warning => brightness == Brightness.dark
      ? const Color(0xFFFFB95C)
      : const Color(0xFF8A5100);
}

/// The console's path colors (globals.css --path-*) and the warning of its used-up bar, in sRGB. With wallpaper colors
/// on (any scheme whose primary is not Paperboat's), the three path colors are shades of that scheme's primary in the
/// same dark-to-light order and steps as the fixed blues.
extension UsageColors on ColorScheme {
  bool get _dark => brightness == Brightness.dark;
  bool get _brand => primary == brandScheme(brightness).primary;
  Color _pathShade(double lightBlack, double lightWhite, double darkBlack) {
    if (_dark) {
      return darkBlack == 0
          ? primary
          : Color.lerp(primary, const Color(0xFF000000), darkBlack)!;
    }
    return lightBlack > 0
        ? Color.lerp(primary, const Color(0xFF000000), lightBlack)!
        : Color.lerp(primary, const Color(0xFFFFFFFF), lightWhite)!;
  }

  Color get pathDirect => _brand
      ? Color(_dark ? 0xFF2E64EA : 0xFF0B3FD8)
      : _pathShade(0.16, 0, 0.46);
  Color get pathRelay => _brand
      ? Color(_dark ? 0xFF6496F4 : 0xFF437BF3)
      : _pathShade(0, 0.25, 0.24);
  Color get pathEdge =>
      _brand ? Color(_dark ? 0xFFA0C2FC : 0xFF80ADFF) : _pathShade(0, 0.48, 0);
  Color get pathOther => onSurfaceVariant.withValues(alpha: 0.5);
  Color get usedUp => Color(_dark ? 0xFFF7AC4D : 0xFFE48E26);
}
