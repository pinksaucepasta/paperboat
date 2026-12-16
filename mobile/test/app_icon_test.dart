import 'dart:io';

import 'package:flutter_test/flutter_test.dart';

/// The launcher icon's background is the brand gradient (vertical, sky 0%, cobalt 55%, deep 100%), as the console
/// and marketing icons draw it. The drawable and brand/styles/brand.css must say the same thing.
void main() {
  final drawable = File(
    'android/app/src/main/res/drawable/ic_launcher_background.xml',
  ).readAsStringSync();
  final css = File('../brand/styles/brand.css').readAsStringSync();

  test('the adaptive background runs top to bottom with the brand stops', () {
    String attr(String name) =>
        RegExp('android:$name="([^"]+)"').firstMatch(drawable)!.group(1)!;
    expect(
      [attr('startX'), attr('startY'), attr('endX'), attr('endY')],
      ['0', '0', '0', '108'],
    );
    final stops = [
      for (final m in RegExp(
        r'android:offset="([\d.]+)"\s+android:color="#([0-9A-Fa-f]{8})"',
      ).allMatches(drawable))
        (double.parse(m.group(1)!), m.group(2)!.toLowerCase()),
    ];
    expect(stops, [(0.0, 'ff4275f8'), (0.55, 'ff1d52eb'), (1.0, 'ff0f3dd8')]);
  });

  test('those stops are brand.css', () {
    expect(css, contains('--sky: #4275f8'));
    expect(css, contains('--cobalt: #1d52eb'));
    expect(css, contains('--deep: #0f3dd8'));
    expect(
      css,
      contains(
        '--brand-gradient: linear-gradient(to bottom, var(--sky) 0%, var(--cobalt) 55%, var(--deep) 100%)',
      ),
    );
  });

  test('every launcher layer exists, including the themed one', () {
    final adaptive = File(
      'android/app/src/main/res/mipmap-anydpi-v26/ic_launcher.xml',
    ).readAsStringSync();
    for (final layer in ['background', 'foreground', 'monochrome']) {
      expect(
        adaptive,
        contains('<$layer android:drawable="@drawable/ic_launcher_$layer"'),
      );
    }
  });

  test('no resource file has "--" inside an XML comment (aapt refuses it)', () {
    final comment = RegExp(r'<!--(.*?)-->', dotAll: true);
    for (final f
        in Directory('android/app/src/main/res')
            .listSync(recursive: true)
            .whereType<File>()
            .where((f) => f.path.endsWith('.xml'))) {
      for (final m in comment.allMatches(f.readAsStringSync())) {
        expect(m.group(1), isNot(contains('--')), reason: f.path);
      }
    }
  });
}
