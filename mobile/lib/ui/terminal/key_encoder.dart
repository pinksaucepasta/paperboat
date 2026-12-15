import 'dart:convert';
import 'dart:typed_data';

/// Keys on the extra-keys row that are not plain characters.
enum NamedKey { esc, tab, up, down, right, left, home, end, pageUp, pageDown }

/// The bytes a terminal expects for a typed character. Ctrl turns letters and a few
/// symbols into control codes; Alt sends Escape first.
Uint8List encodeText(String char, {bool ctrl = false, bool alt = false}) {
  var text = char;
  if (ctrl && char.length == 1) {
    final code = _control(char.codeUnitAt(0));
    if (code != null) text = String.fromCharCode(code);
  }
  return Uint8List.fromList([if (alt) 0x1b, ...utf8.encode(text)]);
}

int? _control(int c) {
  if (c >= 0x61 && c <= 0x7a) return c & 0x1f; // a-z
  if (c >= 0x40 && c <= 0x5f) return c & 0x1f; // @ A-Z [ \ ] ^ _
  return switch (c) {
    0x20 => 0, // space
    0x2f => 0x1f, // /
    0x3f => 0x7f, // ?
    _ => null,
  };
}

/// The bytes for a named key. With Ctrl or Alt held, cursor keys use xterm's
/// `ESC [ 1 ; m X` form so programs see the modifiers.
Uint8List encodeNamed(NamedKey key, {bool ctrl = false, bool alt = false}) {
  final modifier = 1 + (alt ? 2 : 0) + (ctrl ? 4 : 0);
  String csi(String body, String last) => modifier == 1
      ? '\x1b[$body$last'
      : '\x1b[${body.isEmpty ? '1' : body};$modifier$last';
  final text = switch (key) {
    NamedKey.esc => '\x1b',
    NamedKey.tab => '\t',
    NamedKey.up => csi('', 'A'),
    NamedKey.down => csi('', 'B'),
    NamedKey.right => csi('', 'C'),
    NamedKey.left => csi('', 'D'),
    NamedKey.home => csi('', 'H'),
    NamedKey.end => csi('', 'F'),
    NamedKey.pageUp => csi('5', '~'),
    NamedKey.pageDown => csi('6', '~'),
  };
  final prefix = alt && (key == NamedKey.esc || key == NamedKey.tab);
  return Uint8List.fromList([if (prefix) 0x1b, ...utf8.encode(text)]);
}
