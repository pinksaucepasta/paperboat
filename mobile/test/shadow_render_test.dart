import 'dart:ui' as ui;

import 'package:flutter/rendering.dart'
    show RenderRepaintBoundary, debugDisableShadows;
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';

// Item 9 of the light-mode review: the FAB and the popup menu showed a thick black outline in the screenshots. The
// theme gives them no border; flutter_test paints elevation shadows as solid black blocks (debugDisableShadows), and
// these two are the M3 components that cast one. This proves it and guards the render flows that switch it off.
void main() {
  Future<int> redJustOutsideFab(WidgetTester tester) async {
    final key = GlobalKey();
    await tester.pumpWidget(
      MaterialApp(
        home: RepaintBoundary(
          key: key,
          child: Scaffold(
            backgroundColor: const Color(0xFFFFFFFF),
            body: Center(
              child: FloatingActionButton(
                onPressed: () {},
                child: const Icon(Icons.add),
              ),
            ),
          ),
        ),
      ),
    );
    final fab = tester.getRect(find.byType(FloatingActionButton));
    final boundary = tester.renderObject<RenderRepaintBoundary>(
      find.byKey(key),
    );
    final data = (await tester.runAsync(() async {
      final image = await boundary.toImage();
      return image.toByteData(format: ui.ImageByteFormat.rawRgba);
    }))!;
    final x = (fab.left - 2).round();
    final y = fab.center.dy.round();
    return data.getUint8((y * boundary.size.width.round() + x) * 4);
  }

  testWidgets('the black ring is the test binding painting a shadow solid', (
    tester,
  ) async {
    // The binding's default: shadows are painted as solid blocks.
    final solid = await redJustOutsideFab(tester);
    addTearDown(() => debugDisableShadows = true);
    debugDisableShadows = false;
    final soft = await redJustOutsideFab(tester);
    expect(solid, lessThan(40), reason: 'a solid black block next to the FAB');
    expect(soft, greaterThan(solid + 40), reason: 'a soft shadow is lighter');
  });
}
