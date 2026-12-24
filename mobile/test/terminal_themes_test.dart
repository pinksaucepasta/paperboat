import 'dart:io';

import 'package:flutter_test/flutter_test.dart';
import 'package:paperboat/state/settings.dart';
import 'package:paperboat/ui/terminal/terminal_prefs.dart';
import 'package:paperboat/ui/terminal/terminal_themes.dart';

void main() {
  test('the app has the console\'s themes, colour for colour', () {
    final ts = File('../console/lib/terminal/themes.ts').readAsStringSync();
    final entry = RegExp(
      r'theme\(\s*"([^"]+)",\s*"([^"]+)",\s*"(dark|light)",\s*'
      r'\["(#\w+)", "(#\w+)", "(#\w+)", "(#\w+)"\],\s*"([^"]+)",\s*\)',
    );
    int hex(String c) => int.parse(c.substring(1), radix: 16);
    final console = entry.allMatches(ts).toList();
    expect(console, isNotEmpty);
    expect(terminalThemes.length, console.length);
    for (final (i, m) in console.indexed) {
      final t = terminalThemes[i];
      expect(t.id, m[1]);
      expect(t.name, m[2]);
      expect(t.dark, m[3] == 'dark');
      expect(t.background, hex(m[4]!), reason: t.id);
      expect(t.foreground, hex(m[5]!), reason: t.id);
      expect(t.cursor, hex(m[6]!), reason: t.id);
      expect(t.selection, hex(m[7]!), reason: t.id);
      expect(t.ansi, m[8]!.split(' ').map(hex).toList(), reason: t.id);
    }
  });

  test('Automatic follows the appearance; a chosen theme wins; an unknown id is Automatic', () {
    expect(resolveTerminalTheme(null, dark: true).id, 'paperboat-dark');
    expect(resolveTerminalTheme(null, dark: false).id, 'paperboat-light');
    expect(resolveTerminalTheme('nord', dark: false).id, 'nord');
    expect(resolveTerminalTheme('gone', dark: true).id, 'paperboat-dark');
  });

  test('this phone\'s theme, else the account default, else Automatic; both are kept', () async {
    final store = MemorySettingsStore();
    final prefs = await TerminalPrefs.load(store);
    Future<TerminalPrefs> reload() async {
      await Future<void>.delayed(Duration.zero);
      return TerminalPrefs.load(store);
    }

    expect(prefs.themeId, automaticTheme);
    prefs.setAccountTheme('nord');
    expect((await reload()).themeId, 'nord');
    prefs.setOwnTheme('dracula');
    expect((await reload()).themeId, 'dracula');
    prefs.setOwnTheme(automaticTheme);
    expect((await reload()).themeId, automaticTheme);
    prefs.setOwnTheme(null);
    expect((await reload()).themeId, 'nord');
    await store.write('terminal.theme', 'removed-theme');
    expect((await reload()).themeId, 'nord');
  });
}
