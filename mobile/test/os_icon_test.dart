import 'package:flutter/foundation.dart';
import 'package:flutter_svg/flutter_svg.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';
import 'package:paperboat/core/licences.dart';
import 'package:paperboat/widgets/os_icon.dart';

void main() {
  testWidgets(
    'each known OS shows its own mark, tinted; any other shows a computer',
    (tester) async {
      const marks = {
        'linux': 'assets/icons/linux.svg',
        'darwin': 'assets/icons/apple.svg',
        'macos': 'assets/icons/apple.svg',
        'windows': 'assets/icons/windows.svg',
        'android': 'assets/icons/android.svg',
      };
      for (final MapEntry(key: os, value: asset) in marks.entries) {
        await tester.pumpWidget(
          MaterialApp(
            home: Scaffold(body: OsIcon(os, color: Colors.red)),
          ),
        );
        final svg = tester.widget<SvgPicture>(find.byType(SvgPicture));
        expect(
          (svg.bytesLoader as SvgAssetLoader).assetName,
          asset,
          reason: os,
        );
        expect(
          svg.colorFilter,
          const ColorFilter.mode(Colors.red, BlendMode.srcIn),
        );
      }
      await tester.pumpWidget(
        const MaterialApp(home: Scaffold(body: OsIcon('plan9'))),
      );
      expect(find.byType(SvgPicture), findsNothing);
      expect(find.byIcon(Icons.computer_outlined), findsOneWidget);
    },
  );

  test('the licences page lists the bundled fonts and OS marks', () async {
    TestWidgetsFlutterBinding.ensureInitialized();
    registerLicences();
    final names = <String>{};
    await for (final entry in LicenseRegistry.licenses) {
      names.addAll(entry.packages);
    }
    expect(
      names,
      containsAll([
        'Figtree (font)',
        'JetBrains Mono (font)',
        'Simple Icons (OS marks)',
      ]),
    );
  });
}
