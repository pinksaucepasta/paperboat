import 'package:flutter_test/flutter_test.dart';
import 'package:integration_test/integration_test.dart';

import '../test/screens_flow.dart';

/// Runs the redesigned screens on a real emulator, in light, dark and wallpaper colours, with the fake core, and takes a
/// screenshot of each (`flutter drive --driver=test_driver/integration_test.dart`). The CI job uploads them. The quick
/// renders in test/screens_render_test.dart use the same flow.
void main() {
  final binding = IntegrationTestWidgetsFlutterBinding.ensureInitialized();

  // Name, theme mode, and whether the colours come from the wallpaper (Material You) instead of the brand blue.
  for (final (theme, mode, wallpaper) in [
    ('light', 'light', false),
    ('dark', 'dark', false),
    ('wallpaper-light', 'light', true),
    ('wallpaper-dark', 'dark', true),
  ]) {
    testWidgets('screens in $theme', (tester) async {
      var converted = false; // the surface is converted once per test
      final failures = await screensFlow(
        tester,
        mode: mode,
        wallpaper: wallpaper,
        capture: (name) async {
          if (!converted) {
            await binding.convertFlutterSurfaceToImage();
            converted = true;
            await tester.pump();
          }
          await binding.takeScreenshot('$theme-$name');
        },
      );
      expect(failures, isEmpty);
    });
  }
}
