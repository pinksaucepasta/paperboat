import 'dart:io';

import 'package:flutter_test/flutter_test.dart';

/// The screens under lib/ui get motion, loading, sheets, dialogs and colour from the shared files (lib/theme,
/// lib/widgets), so every screen moves and looks alike. A screen with its own is found here.
void main() {
  // What a screen must not do, and the shared thing that does it.
  final rules = <RegExp, String>{
    RegExp(r'\bAnimatedSize\b'):
        'it throws with animations off: use MotionSize (lib/theme/motion.dart)',
    RegExp(r'\bAnimationController\b'): 'its own animation: use an implicit animation, or a widget in lib/widgets',
    RegExp(r'\bPageRouteBuilder\b|\bPageTransitionSwitcher\b'): 'its own transition: routes take the theme\'s PageTransitionsTheme; screens swap through ScreenSwitcher',
    RegExp(r'(?<![A-Za-z])Skeleton\('): 'its own skeleton: use AsyncContent/DelayedSkeleton with a row skeleton from lib/widgets/row_skeletons.dart',
    RegExp(r'\bshowModalBottomSheet\b|\bshowBottomSheet\b'): 'its own sheet: use showSheet or showListSheet (lib/widgets/sheets.dart)',
    RegExp(r'\bshowDialog\b|\bshowGeneralDialog\b'):
        'its own dialog: use showAppDialog (lib/widgets/sheets.dart)',
    RegExp(r'\bColors\.|\bColor\(0x|\bColor\.from'): 'a colour of its own: take it from Theme.of(context).colorScheme (or the terminal theme)',
  };

  // Terminal colour themes are data (the console's 18), not the app's palette.
  const allowed = {'lib/ui/terminal/terminal_themes.dart'};

  test('no screen has its own motion, skeleton, sheet, dialog or colour', () {
    final problems = <String>[];
    final files = Directory('lib/ui')
        .listSync(recursive: true)
        .whereType<File>()
        .where((f) => f.path.endsWith('.dart'));
    for (final file in files) {
      final path = file.path.replaceAll(r'\', '/');
      if (allowed.contains(path)) continue;
      final lines = file.readAsLinesSync();
      for (var i = 0; i < lines.length; i++) {
        final line = lines[i].trimLeft();
        if (line.startsWith('//')) continue;
        for (final MapEntry(key: rule, value: why) in rules.entries) {
          if (rule.hasMatch(line)) problems.add('$path:${i + 1}: $why');
        }
      }
    }
    expect(problems, isEmpty, reason: problems.join('\n'));
  });
}
