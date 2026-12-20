import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:paperboat/ui/terminal/extra_key_defs.dart';
import 'package:paperboat/ui/terminal/extra_keys.dart';

void main() {
  // The swipe-up mark of "/" ("~") and "-" ("|") was laid out in the corner of the label's own box, so it was drawn
  // over the label: the "broken glyphs" in the extra-keys row. It belongs in the corner of the key.
  testWidgets('a swipe-up mark does not overlap the label of its key', (
    tester,
  ) async {
    await tester.pumpWidget(
      MaterialApp(
        home: Scaffold(
          body: ExtraKeys(
            keys: defaultExtraKeys,
            ctrl: false,
            alt: false,
            onKey: (_) {},
            onText: (_) {},
            onModifiers: (a, b, c, d) {},
          ),
        ),
      ),
    );
    for (final (label, mark) in [('/', '~'), ('-', '|')]) {
      final key = tester.getRect(
        find.ancestor(
          of: find.text(label),
          matching: find.byType(AnimatedContainer),
        ),
      );
      final labelBox = tester.getRect(find.text(label));
      final markBox = tester.getRect(find.text(mark));
      expect(labelBox.overlaps(markBox), isFalse, reason: '$label over $mark');
      expect(
        markBox.center.dx > key.center.dx && markBox.center.dy < key.center.dy,
        isTrue,
        reason: 'the $mark mark is in the top-right corner of the key',
      );
    }
  });
}
