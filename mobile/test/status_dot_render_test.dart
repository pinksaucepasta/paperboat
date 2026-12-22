@Tags(['render'])
library;

import 'dart:ui' as ui;

import 'package:flutter/rendering.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';
import 'package:paperboat/theme/app_theme.dart';
import 'package:paperboat/widgets/status_dot.dart';

import 'screens_render_test.dart' show loadFonts;

/// The middle of the ink between two columns, in logical pixels, by weight.
double inkMiddle(List<int> rgba, int width, int from, int to, double ratio) {
  var sum = 0.0, weight = 0.0;
  for (var y = 0; y < rgba.length ~/ 4 ~/ width; y++) {
    for (var x = from; x < to; x++) {
      final at = (y * width + x) * 4;
      final ink = 3 * 255 - rgba[at] - rgba[at + 1] - rgba[at + 2];
      if (ink < 24) continue;
      sum += ink * (y + 0.5);
      weight += ink;
    }
  }
  return sum / weight / ratio;
}

void main() {
  setUpAll(loadFonts);

  // Rows snap to whole pixels, so the picture is measured, not the offsets.
  testWidgets('a dot sits on the middle of the letters beside it', (
    tester,
  ) async {
    // Sizes and line heights come with the theme in the tree, not with the theme alone.
    final styles = <String, TextStyle? Function(TextTheme)>{
      'title': (text) => text.titleMedium,
      'body': (text) => text.bodyMedium,
      'small': (text) => text.bodySmall,
    };
    final wrong = <String>[];
    for (final MapEntry(key: name, value: style) in styles.entries) {
      for (final letters in DotLetters.values) {
        // The densities phones and tablets have.
        for (final ratio in [2.0, 2.625, 3.0]) {
          Future<double> below(String letter) async {
            final key = GlobalKey();
            await tester.pumpWidget(
              MaterialApp(
                debugShowCheckedModeBanner: false,
                theme: buildTheme(brandScheme(Brightness.light)),
                home: Center(
                  child: RepaintBoundary(
                    key: key,
                    child: Material(
                      color: Colors.white,
                      child: SizedBox(
                        width: 48,
                        height: 32,
                        child: Row(
                          children: [
                            SizedBox(
                              width: 24,
                              child: Builder(
                                builder: (context) => Text(
                                  letter,
                                  style: style(Theme.of(context).textTheme)!
                                      .copyWith(color: Colors.black),
                                ),
                              ),
                            ),
                            StatusDot(
                              on: true,
                              color: Colors.black,
                              letters: letters,
                            ),
                          ],
                        ),
                      ),
                    ),
                  ),
                ),
              ),
            );
            await tester.pumpAndSettle();
            final boundary =
                key.currentContext!.findRenderObject()!
                    as RenderRepaintBoundary;
            final (rgba, width) = (await tester.runAsync(() async {
              final image = await boundary.toImage(pixelRatio: ratio);
              final data = await image.toByteData(
                format: ui.ImageByteFormat.rawRgba,
              );
              return (data!.buffer.asUint8List(), image.width);
            }))!;
            final split = (24 * ratio).round();
            return inkMiddle(rgba, width, split, width, ratio) -
                inkMiddle(rgba, width, 0, split, ratio);
          }

          final off = switch (letters) {
            DotLetters.small => await below('x'),
            DotLetters.capital => await below('H'),
            DotLetters.mixed => (await below('x') + await below('H')) / 2,
          };
          debugPrint(
            '$name ${letters.name} ${ratio}x: ${off.toStringAsFixed(2)}',
          );
          if (off.abs() > 0.5) {
            wrong.add('$name ${letters.name} ${ratio}x $off');
          }
        }
      }
    }
    expect(wrong, isEmpty);
  });
}
