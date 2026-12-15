import 'package:material_ui/material_ui.dart';

/// A 4dp unit, as Material's layout grid.
abstract final class Space {
  static const x1 = 4.0;
  static const x2 = 8.0;
  static const x3 = 12.0;
  static const x4 = 16.0;
  static const x6 = 24.0;
  static const x8 = 32.0;
}

/// Online and relay colours. Material has no semantic green or amber, so these are fixed per brightness.
extension StatusColors on ColorScheme {
  Color get success => brightness == Brightness.dark
      ? const Color(0xFF6DD58C)
      : const Color(0xFF146C2E);

  Color get warning => brightness == Brightness.dark
      ? const Color(0xFFFFB95C)
      : const Color(0xFF8A5100);
}
