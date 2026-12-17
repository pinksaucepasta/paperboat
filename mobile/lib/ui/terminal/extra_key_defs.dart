/// Which latch a modifier key of the extra-keys row sets.
enum ExtraKeyModifier { ctrl, alt }

/// One key of the extra-keys rows. A catalog key has a stable [id] the saved rows refer to; a custom key
/// is the person's own text. [rowBreak] is not a key: it ends a row.
///
/// [key] is a name the native view encodes like the same hardware key (esc, tab, arrows, home, end, pageUp,
/// pageDown, insert, delete, backspace, f1 to f12); [text] is typed as text; [modifier] latches Ctrl or Alt.
/// [popup] is the key a swipe up on this one sends (Termux: ExtraKeysInfo.java:30-33, ExtraKeysView.java:430-441).
class ExtraKeyDef {
  const ExtraKeyDef._(
    this.id,
    this.label,
    this.semantics, {
    this.key,
    this.text,
    this.modifier,
    this.custom = false,
    this.enter = false,
    this.popup,
  });

  const ExtraKeyDef.named(
    String id,
    String label,
    String semantics, {
    String? key,
    String? text,
    ExtraKeyModifier? modifier,
    ExtraKeyDef? popup,
  }) : this._(
         id,
         label,
         semantics,
         key: key,
         text: text,
         modifier: modifier,
         popup: popup,
       );

  /// A key the person typed: [text] is sent with its escapes expanded (see [expandEscapes]), and Enter after it
  /// when [enter].
  const ExtraKeyDef.custom(
    String label,
    String text, {
    bool enter = false,
    ExtraKeyDef? popup,
  }) : this._(
         'custom',
         label,
         label,
         text: text,
         custom: true,
         enter: enter,
         popup: popup,
       );

  static const maxKeys = 64;
  static const maxRows = 4;
  static const maxLabel = 10;
  static const maxText = 256;

  /// Ends a row (Termux's matrix of rows, ExtraKeysInfo.java:45-48).
  static const rowBreak = ExtraKeyDef._('row', '↵', 'New row');

  final String id;
  final String label;

  /// What a screen reader says for the key.
  final String semantics;
  final String? key;
  final String? text;
  final ExtraKeyModifier? modifier;
  final bool custom;
  final bool enter;
  final ExtraKeyDef? popup;

  bool get isRowBreak => id == 'row';

  /// Keys that repeat while held (Termux ExtraKeysConstants.java:13-16: the arrows, backspace, delete, page keys).
  bool get repeats => _repeating.contains(key);

  /// What is typed for a text key.
  String get typed =>
      '${custom ? expandEscapes(text ?? '') : text ?? ''}${enter ? '\r' : ''}';

  ExtraKeyDef withPopup(ExtraKeyDef? next) => ExtraKeyDef._(
    id,
    label,
    semantics,
    key: key,
    text: text,
    modifier: modifier,
    custom: custom,
    enter: enter,
    popup: next,
  );

  /// The saved form: a plain catalog key is its id; a popup, or a custom key, is a map.
  Object toJson() {
    final p = popup?.toJson();
    if (custom) {
      return {'l': label, 't': text, 'e': enter, 'p': ?p};
    }
    return p == null ? id : {'id': id, 'p': p};
  }

  /// A saved key, or null when it is not one (an id the catalog no longer has, a malformed entry). A popup is
  /// itself a key without a popup.
  static ExtraKeyDef? fromJson(Object? value, {bool allowPopup = true}) {
    if (value is String) return _byId[value];
    if (value is! Map) return null;
    final popup = allowPopup && value['p'] != null
        ? fromJson(value['p'], allowPopup: false)
        : null;
    final id = value['id'];
    if (id is String) {
      final base = _byId[id];
      return base == null || base.isRowBreak ? base : base.withPopup(popup);
    }
    final label = value['l'];
    final text = value['t'];
    if (label is! String || text is! String) return null;
    if (label.isEmpty || label.length > maxLabel) return null;
    if (text.isEmpty || text.length > maxText) return null;
    return ExtraKeyDef.custom(
      label,
      text,
      enter: value['e'] == true,
      popup: popup,
    );
  }

  /// The text of a custom key with its escapes turned into characters: `\e` Escape, `\r` and `\n` Enter, `\t` Tab,
  /// `\\` a backslash, `\xNN` the character with that hexadecimal code. A phone keyboard cannot type these, and a
  /// tmux prefix or a Ctrl combination needs them. Anything else after a backslash stays as typed.
  static String expandEscapes(String text) {
    final out = StringBuffer();
    for (var i = 0; i < text.length; i++) {
      final c = text[i];
      if (c != r'\' || i + 1 >= text.length) {
        out.write(c);
        continue;
      }
      final next = text[i + 1];
      switch (next) {
        case 'e':
          out.write('\u001b');
        case 'r' || 'n':
          out.write('\r');
        case 't':
          out.write('\t');
        case r'\':
          out.write(r'\');
        case 'x':
          final digits = i + 4 <= text.length
              ? text.substring(i + 2, i + 4)
              : '';
          final hex = RegExp(r'^[0-9a-fA-F]{2}$').hasMatch(digits)
              ? int.parse(digits, radix: 16)
              : null;
          if (hex == null) {
            out.write(c);
            continue;
          }
          out.writeCharCode(hex);
          i += 2;
        default:
          out.write(c);
          continue;
      }
      i++;
    }
    return out.toString();
  }
}

const _repeating = {
  'up',
  'down',
  'left',
  'right',
  'backspace',
  'delete',
  'pageUp',
  'pageDown',
};

const _esc = ExtraKeyDef.named('esc', 'Esc', 'Escape', key: 'esc');
const _tab = ExtraKeyDef.named('tab', 'Tab', 'Tab', key: 'tab');
const _ctrl = ExtraKeyDef.named(
  'ctrl',
  'Ctrl',
  'Control',
  modifier: ExtraKeyModifier.ctrl,
);
const _alt = ExtraKeyDef.named(
  'alt',
  'Alt',
  'Alt',
  modifier: ExtraKeyModifier.alt,
);

const _arrows = [
  ExtraKeyDef.named('left', '←', 'Left arrow', key: 'left'),
  ExtraKeyDef.named('up', '↑', 'Up arrow', key: 'up'),
  ExtraKeyDef.named('down', '↓', 'Down arrow', key: 'down'),
  ExtraKeyDef.named('right', '→', 'Right arrow', key: 'right'),
];

const _navigation = [
  ExtraKeyDef.named('home', 'Home', 'Home', key: 'home'),
  ExtraKeyDef.named('end', 'End', 'End', key: 'end'),
  ExtraKeyDef.named('pageUp', 'PgUp', 'Page up', key: 'pageUp'),
  ExtraKeyDef.named('pageDown', 'PgDn', 'Page down', key: 'pageDown'),
  ExtraKeyDef.named('insert', 'Ins', 'Insert', key: 'insert'),
  ExtraKeyDef.named('delete', 'Del', 'Delete', key: 'delete'),
  ExtraKeyDef.named('backspace', '⌫', 'Backspace', key: 'backspace'),
];

const _functionKeys = [
  ExtraKeyDef.named('f1', 'F1', 'F1', key: 'f1'),
  ExtraKeyDef.named('f2', 'F2', 'F2', key: 'f2'),
  ExtraKeyDef.named('f3', 'F3', 'F3', key: 'f3'),
  ExtraKeyDef.named('f4', 'F4', 'F4', key: 'f4'),
  ExtraKeyDef.named('f5', 'F5', 'F5', key: 'f5'),
  ExtraKeyDef.named('f6', 'F6', 'F6', key: 'f6'),
  ExtraKeyDef.named('f7', 'F7', 'F7', key: 'f7'),
  ExtraKeyDef.named('f8', 'F8', 'F8', key: 'f8'),
  ExtraKeyDef.named('f9', 'F9', 'F9', key: 'f9'),
  ExtraKeyDef.named('f10', 'F10', 'F10', key: 'f10'),
  ExtraKeyDef.named('f11', 'F11', 'F11', key: 'f11'),
  ExtraKeyDef.named('f12', 'F12', 'F12', key: 'f12'),
];

/// The control characters a phone keyboard cannot type: one key sends the character itself.
const _controlKeys = [
  ExtraKeyDef.named('ctrl:c', '^C', 'Control C, interrupt', text: '\u0003'),
  ExtraKeyDef.named('ctrl:d', '^D', 'Control D, end of input', text: '\u0004'),
  ExtraKeyDef.named('ctrl:z', '^Z', 'Control Z, suspend', text: '\u001a'),
  ExtraKeyDef.named('ctrl:l', '^L', 'Control L, clear screen', text: '\u000c'),
  ExtraKeyDef.named('ctrl:a', '^A', 'Control A, line start', text: '\u0001'),
  ExtraKeyDef.named('ctrl:e', '^E', 'Control E, line end', text: '\u0005'),
  ExtraKeyDef.named(
    'ctrl:r',
    '^R',
    'Control R, search history',
    text: '\u0012',
  ),
  ExtraKeyDef.named('ctrl:u', '^U', 'Control U, erase line', text: '\u0015'),
  ExtraKeyDef.named('ctrl:w', '^W', 'Control W, erase word', text: '\u0017'),
  ExtraKeyDef.named('ctrl:k', '^K', 'Control K, erase to end', text: '\u000b'),
];

const _symbolNames = {
  '|': 'Pipe',
  '~': 'Tilde',
  '/': 'Slash',
  r'\': 'Backslash',
  '-': 'Dash',
  '_': 'Underscore',
  '=': 'Equals',
  '`': 'Backtick',
  "'": 'Single quote',
  '"': 'Double quote',
  ':': 'Colon',
  ';': 'Semicolon',
  '<': 'Less than',
  '>': 'Greater than',
  '(': 'Open parenthesis',
  ')': 'Close parenthesis',
  '[': 'Open bracket',
  ']': 'Close bracket',
  '{': 'Open brace',
  '}': 'Close brace',
  r'$': 'Dollar',
  '&': 'Ampersand',
  '*': 'Asterisk',
  '#': 'Hash',
  '@': 'At sign',
  '!': 'Exclamation mark',
  '^': 'Caret',
  '%': 'Percent',
  '+': 'Plus',
  '.': 'Period',
  ',': 'Comma',
  '?': 'Question mark',
};

final _symbols = [
  for (final e in _symbolNames.entries)
    ExtraKeyDef.named('sym:${e.key}', e.key, e.value, text: e.key),
];

/// The catalog the row is built from, in the groups the key picker shows.
final extraKeyGroups = <String, List<ExtraKeyDef>>{
  'Keys': [_esc, _tab, _ctrl, _alt, ..._navigation],
  'Arrows': _arrows,
  'Function keys': _functionKeys,
  'Control characters': _controlKeys,
  'Symbols': _symbols,
};

final _byId = {
  for (final group in extraKeyGroups.values)
    for (final k in group) k.id: k,
  ExtraKeyDef.rowBreak.id: ExtraKeyDef.rowBreak,
};

/// The rows as they first are: Termux's two rows (ESC / - HOME UP END PGUP, over TAB CTRL ALT LEFT DOWN RIGHT PGDN;
/// termux-shared TermuxPropertyConstants.java:329), with its swipe-up `|` on the dash. The slash also gets `~`, which
/// the old single row had and a phone keyboard buries.
final defaultExtraKeys = List<ExtraKeyDef>.unmodifiable([
  _esc,
  _byId['sym:/']!.withPopup(_byId['sym:~']),
  _byId['sym:-']!.withPopup(_byId['sym:|']),
  _navigation[0], // Home
  _arrows[1], // up
  _navigation[1], // End
  _navigation[2], // PgUp
  ExtraKeyDef.rowBreak,
  _tab,
  _ctrl,
  _alt,
  _arrows[0], // left
  _arrows[2], // down
  _arrows[3], // right
  _navigation[3], // PgDn
]);

/// The keys split into rows at each break; empty rows are dropped.
List<List<ExtraKeyDef>> extraKeyRows(List<ExtraKeyDef> keys) {
  final rows = <List<ExtraKeyDef>>[[]];
  for (final k in keys) {
    k.isRowBreak ? rows.add([]) : rows.last.add(k);
  }
  return [
    for (final r in rows)
      if (r.isNotEmpty) r,
  ];
}
