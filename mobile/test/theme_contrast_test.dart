import 'dart:io';

import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';
import 'package:paperboat/theme/app_theme.dart';
import 'package:paperboat/theme/space.dart';

double ratio(Color a, Color b) {
  final la = a.computeLuminance(), lb = b.computeLuminance();
  final hi = la > lb ? la : lb, lo = la > lb ? lb : la;
  return (hi + 0.05) / (lo + 0.05);
}

void main() {
  for (final brightness in Brightness.values) {
    test(
      'every text, icon and dot colour the app uses meets WCAG AA ($brightness)',
      () {
        final cs = brandScheme(brightness);
        // (foreground, background, minimum): 4.5 for text, 3 for icons, dots, outlines and other graphics.
        final pairs = <(String, Color, Color, double)>[
          ('onSurface on surface', cs.onSurface, cs.surface, 4.5),
          ('onSurfaceVariant on surface', cs.onSurfaceVariant, cs.surface, 4.5),
          (
            'onSurface on surfaceContainerLowest',
            cs.onSurface,
            cs.surfaceContainerLowest,
            4.5,
          ),
          (
            'onSurface on surfaceContainerLow',
            cs.onSurface,
            cs.surfaceContainerLow,
            4.5,
          ),
          (
            'onSurfaceVariant on surfaceContainerLow',
            cs.onSurfaceVariant,
            cs.surfaceContainerLow,
            4.5,
          ),
          (
            'onSurface on surfaceContainerHigh (extra keys)',
            cs.onSurface,
            cs.surfaceContainerHigh,
            4.5,
          ),
          (
            'onSurfaceVariant on surfaceContainerHigh',
            cs.onSurfaceVariant,
            cs.surfaceContainerHigh,
            4.5,
          ),
          (
            'onSurface on surfaceContainerHighest (cards)',
            cs.onSurface,
            cs.surfaceContainerHighest,
            4.5,
          ),
          (
            'onSurfaceVariant on surfaceContainerHighest',
            cs.onSurfaceVariant,
            cs.surfaceContainerHighest,
            4.5,
          ),
          (
            'error on surfaceContainerHighest (VPN card failure)',
            cs.error,
            cs.surfaceContainerHighest,
            4.5,
          ),
          ('onPrimary on primary', cs.onPrimary, cs.primary, 4.5),
          (
            'onPrimaryContainer on primaryContainer',
            cs.onPrimaryContainer,
            cs.primaryContainer,
            4.5,
          ),
          (
            'onSecondaryContainer on secondaryContainer',
            cs.onSecondaryContainer,
            cs.secondaryContainer,
            4.5,
          ),
          (
            'onSurface on secondaryContainer (selected rows)',
            cs.onSurface,
            cs.secondaryContainer,
            4.5,
          ),
          (
            'onSurfaceVariant on secondaryContainer',
            cs.onSurfaceVariant,
            cs.secondaryContainer,
            4.5,
          ),
          (
            'onTertiaryContainer on tertiaryContainer',
            cs.onTertiaryContainer,
            cs.tertiaryContainer,
            4.5,
          ),
          (
            'onErrorContainer on errorContainer',
            cs.onErrorContainer,
            cs.errorContainer,
            4.5,
          ),
          (
            'onErrorContainer icon and button outline on errorContainer',
            cs.onErrorContainer,
            cs.errorContainer,
            3,
          ),
          (
            'onTertiaryContainer icon on tertiaryContainer (warning notice)',
            cs.onTertiaryContainer,
            cs.tertiaryContainer,
            3,
          ),
          (
            'onPrimaryContainer icon on primaryContainer (success card)',
            cs.onPrimaryContainer,
            cs.primaryContainer,
            3,
          ),
          (
            'onSurface on surface (app bar, selected row text)',
            cs.onSurface,
            cs.surface,
            4.5,
          ),
          ('onError on error', cs.onError, cs.error, 4.5),
          (
            'onInverseSurface on inverseSurface (snackbars)',
            cs.onInverseSurface,
            cs.inverseSurface,
            4.5,
          ),
          (
            'primary on surface (links, text buttons)',
            cs.primary,
            cs.surface,
            4.5,
          ),
          (
            'primary on secondaryContainer (selected tab)',
            cs.primary,
            cs.secondaryContainer,
            4.5,
          ),
          ('error on surface', cs.error, cs.surface, 4.5),
          ('success on surface', cs.success, cs.surface, 3),
          ('warning on surface', cs.warning, cs.surface, 3),
          (
            'success on surfaceContainerHighest (dot on a card)',
            cs.success,
            cs.surfaceContainerHighest,
            3,
          ),
          (
            'warning on surfaceContainerHighest',
            cs.warning,
            cs.surfaceContainerHighest,
            3,
          ),
          (
            'error on surfaceContainerHighest as a dot',
            cs.error,
            cs.surfaceContainerHighest,
            3,
          ),
          ('offline dot (outline) on surface', cs.outline, cs.surface, 3),
          (
            'offline dot (outline) on surfaceContainerHighest',
            cs.outline,
            cs.surfaceContainerHighest,
            3,
          ),
          ('outline on surface (borders, switches)', cs.outline, cs.surface, 3),
        ];
        final failing = [
          for (final (name, fg, bg, min) in pairs)
            if (ratio(fg, bg) < min)
              '$name: ${ratio(fg, bg).toStringAsFixed(2)} < $min',
        ];
        expect(failing, isEmpty);
      },
    );
  }

  test(
    'the app bar is one plain surface and a selected row keeps its text',
    () {
      for (final b in Brightness.values) {
        final cs = brandScheme(b);
        final theme = buildTheme(cs);
        // AppBar paints surfaceContainer once a list scrolls under it unless the theme names a background.
        expect(theme.appBarTheme.backgroundColor, cs.surface);
        expect(theme.appBarTheme.scrolledUnderElevation, 0);
        // ListTile paints selected text and icons primary unless the theme says otherwise.
        expect(theme.listTileTheme.selectedColor, cs.onSurface);
      }
    },
  );

  test('no text in lib/ui is set below 12sp', () {
    final small = RegExp(r'(fontSize:|mono\(size:)\s*(\d+(\.\d+)?)');
    final found = <String>[];
    for (final f in Directory('lib/ui').listSync(recursive: true)) {
      if (f is! File || !f.path.endsWith('.dart')) continue;
      for (final m in small.allMatches(f.readAsStringSync())) {
        if (double.parse(m.group(2)!) < 12) {
          found.add('${f.path}: ${m.group(0)}');
        }
      }
    }
    expect(found, isEmpty);
  });

  test('a selected row is told from the ground it sits on', () {
    // Selection is a pale wash plus the label's weight and icon; the wash alone is subtle by design (M3), but visible.
    for (final b in Brightness.values) {
      final cs = brandScheme(b);
      expect(ratio(cs.secondaryContainer, cs.surface), greaterThan(1.1));
    }
  });
}
