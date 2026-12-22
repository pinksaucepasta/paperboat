import 'dart:math';

import 'package:material_ui/material_ui.dart';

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

/// Online and relay colours. Material has no semantic green or amber, so these are fixed per brightness.
extension StatusColors on ColorScheme {
  Color get success => brightness == Brightness.dark
      ? const Color(0xFF6DD58C)
      : const Color(0xFF146C2E);

  Color get warning => brightness == Brightness.dark
      ? const Color(0xFFFFB95C)
      : const Color(0xFF8A5100);
}
