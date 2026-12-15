import 'package:flutter_test/flutter_test.dart';
import 'package:paperboat/ui/terminal/key_encoder.dart';

void main() {
  group('typed characters', () {
    test('Ctrl+C is 0x03', () {
      expect(encodeText('c', ctrl: true), [0x03]);
      expect(encodeText('C', ctrl: true), [0x03]);
    });

    test('Ctrl+D and Ctrl+Z are 0x04 and 0x1a', () {
      expect(encodeText('d', ctrl: true), [0x04]);
      expect(encodeText('z', ctrl: true), [0x1a]);
    });

    test('Ctrl+/ is 0x1f and Ctrl+Space is NUL', () {
      expect(encodeText('/', ctrl: true), [0x1f]);
      expect(encodeText(' ', ctrl: true), [0x00]);
    });

    test('Alt+x is ESC x', () {
      expect(encodeText('x', alt: true), [0x1b, 0x78]);
    });

    test('Ctrl+Alt+C is ESC then 0x03', () {
      expect(encodeText('c', ctrl: true, alt: true), [0x1b, 0x03]);
    });

    test('a plain character is its UTF-8 bytes', () {
      expect(encodeText('|'), [0x7c]);
      expect(encodeText('é'), [0xc3, 0xa9]);
    });

    test('Ctrl leaves characters without a control code alone', () {
      expect(encodeText('1', ctrl: true), [0x31]);
    });
  });

  group('named keys', () {
    test('Esc and Tab', () {
      expect(encodeNamed(NamedKey.esc), [0x1b]);
      expect(encodeNamed(NamedKey.tab), [0x09]);
    });

    test('arrows are ESC [ A to D', () {
      expect(encodeNamed(NamedKey.up), [0x1b, 0x5b, 0x41]);
      expect(encodeNamed(NamedKey.down), [0x1b, 0x5b, 0x42]);
      expect(encodeNamed(NamedKey.right), [0x1b, 0x5b, 0x43]);
      expect(encodeNamed(NamedKey.left), [0x1b, 0x5b, 0x44]);
    });

    test('Home, End, PgUp and PgDn', () {
      expect(encodeNamed(NamedKey.home), '\x1b[H'.codeUnits);
      expect(encodeNamed(NamedKey.end), '\x1b[F'.codeUnits);
      expect(encodeNamed(NamedKey.pageUp), '\x1b[5~'.codeUnits);
      expect(encodeNamed(NamedKey.pageDown), '\x1b[6~'.codeUnits);
    });

    test('modifiers use the xterm ESC [ 1 ; m form', () {
      expect(encodeNamed(NamedKey.up, ctrl: true), '\x1b[1;5A'.codeUnits);
      expect(encodeNamed(NamedKey.left, alt: true), '\x1b[1;3D'.codeUnits);
      expect(
        encodeNamed(NamedKey.right, ctrl: true, alt: true),
        '\x1b[1;7C'.codeUnits,
      );
      expect(encodeNamed(NamedKey.pageUp, ctrl: true), '\x1b[5;5~'.codeUnits);
    });

    test('Alt+Esc and Alt+Tab send Escape first', () {
      expect(encodeNamed(NamedKey.esc, alt: true), [0x1b, 0x1b]);
      expect(encodeNamed(NamedKey.tab, alt: true), [0x1b, 0x09]);
    });
  });
}
