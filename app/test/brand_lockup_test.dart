import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';
import 'package:paperboat/theme/app_theme.dart';
import 'package:paperboat/widgets/brand_mark.dart';

void main() {
  for (final dark in [false, true]) {
    testWidgets(
      'the logo is ${dark ? 'white' : 'blue'} on ${dark ? 'dark' : 'light'}',
      (tester) async {
        final theme = ThemeData(
          brightness: dark ? Brightness.dark : Brightness.light,
        );
        await tester.pumpWidget(
          MaterialApp(theme: theme, home: const BrandLockup()),
        );
        expect(
          tester.widget<BrandMark>(find.byType(BrandMark)).color,
          dark ? theme.colorScheme.onSurface : brandBlue,
        );
      },
    );
  }
}
