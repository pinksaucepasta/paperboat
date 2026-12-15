import 'dart:typed_data';

import 'package:flutter/material.dart';
import 'package:phosphor_flutter/phosphor_flutter.dart';

import '../../state/app_models.dart';
import '../../theme/app_theme.dart';
import '../../theme/motion.dart';
import '../../theme/tokens.dart';
import 'key_encoder.dart';

typedef _Make = Uint8List Function(bool ctrl, bool alt);

class _Key {
  const _Key(this.label, this.semantics, this.make);
  final String label;
  final String semantics;
  final _Make make;
}

Uint8List _named(NamedKey k, bool ctrl, bool alt) =>
    encodeNamed(k, ctrl: ctrl, alt: alt);
Uint8List _text(String c, bool ctrl, bool alt) =>
    encodeText(c, ctrl: ctrl, alt: alt);

final _keys = [
  _Key('Esc', 'Escape', (c, a) => _named(NamedKey.esc, c, a)),
  _Key('Tab', 'Tab', (c, a) => _named(NamedKey.tab, c, a)),
  // Ctrl and Alt sit here, between Tab and the arrows.
  _Key('←', 'Left arrow', (c, a) => _named(NamedKey.left, c, a)),
  _Key('↑', 'Up arrow', (c, a) => _named(NamedKey.up, c, a)),
  _Key('↓', 'Down arrow', (c, a) => _named(NamedKey.down, c, a)),
  _Key('→', 'Right arrow', (c, a) => _named(NamedKey.right, c, a)),
  _Key('|', 'Pipe', (c, a) => _text('|', c, a)),
  _Key('~', 'Tilde', (c, a) => _text('~', c, a)),
  _Key('/', 'Slash', (c, a) => _text('/', c, a)),
  _Key('Home', 'Home', (c, a) => _named(NamedKey.home, c, a)),
  _Key('End', 'End', (c, a) => _named(NamedKey.end, c, a)),
  _Key('PgUp', 'Page up', (c, a) => _named(NamedKey.pageUp, c, a)),
  _Key('PgDn', 'Page down', (c, a) => _named(NamedKey.pageDown, c, a)),
];

/// Esc, Tab, Ctrl, Alt, arrows and the symbols a phone keyboard hides. Ctrl and Alt latch
/// for the next key; the native view is told so the next key typed on Android's keyboard
/// carries them too.
class ExtraKeys extends StatefulWidget {
  const ExtraKeys({
    super.key,
    required this.onBytes,
    required this.onModifiers,
    required this.onPaste,
    required this.onKeyboard,
  });

  final void Function(Uint8List bytes) onBytes;
  final void Function(bool ctrl, bool alt) onModifiers;
  final VoidCallback onPaste;
  final VoidCallback onKeyboard;

  @override
  State<ExtraKeys> createState() => _ExtraKeysState();
}

class _ExtraKeysState extends State<ExtraKeys> {
  bool _ctrl = false;
  bool _alt = false;

  void _press(_Make make) {
    AppScope.of(context).haptics.selection();
    widget.onBytes(make(_ctrl, _alt));
    if (_ctrl || _alt) _setModifiers(false, false);
  }

  void _setModifiers(bool ctrl, bool alt) {
    setState(() {
      _ctrl = ctrl;
      _alt = alt;
    });
    widget.onModifiers(ctrl, alt);
  }

  void _latch({required bool ctrl}) {
    final haptics = AppScope.of(context).haptics;
    final nextCtrl = ctrl ? !_ctrl : _ctrl;
    final nextAlt = ctrl ? _alt : !_alt;
    if (ctrl ? nextCtrl : nextAlt) {
      haptics.light();
    } else {
      haptics.selection();
    }
    _setModifiers(nextCtrl, nextAlt);
  }

  @override
  Widget build(BuildContext context) {
    final t = Tokens.of(context);
    return Container(
      height: 56,
      decoration: BoxDecoration(
        color: t.surface,
        border: Border(top: BorderSide(color: t.divider)),
      ),
      child: Row(
        children: [
          Expanded(
            child: ListView(
              scrollDirection: Axis.horizontal,
              padding: const EdgeInsets.symmetric(
                horizontal: Space.x2,
                vertical: 4,
              ),
              children: [
                for (final k in _keys.take(2)) _chip(k),
                _KeyChip(
                  label: 'Ctrl',
                  semantics: 'Control',
                  active: _ctrl,
                  onTap: () => _latch(ctrl: true),
                ),
                _KeyChip(
                  label: 'Alt',
                  semantics: 'Alt',
                  active: _alt,
                  onTap: () => _latch(ctrl: false),
                ),
                for (final k in _keys.skip(2)) _chip(k),
              ],
            ),
          ),
          IconButton(
            tooltip: 'Paste',
            onPressed: widget.onPaste,
            icon: const PhosphorIcon(
              PhosphorIconsRegular.clipboardText,
              size: 22,
            ),
          ),
          IconButton(
            tooltip: 'Show keyboard',
            onPressed: widget.onKeyboard,
            icon: const PhosphorIcon(PhosphorIconsRegular.keyboard, size: 22),
          ),
        ],
      ),
    );
  }

  Widget _chip(_Key k) => _KeyChip(
    label: k.label,
    semantics: k.semantics,
    onTap: () => _press(k.make),
  );
}

class _KeyChip extends StatefulWidget {
  const _KeyChip({
    required this.label,
    required this.semantics,
    required this.onTap,
    this.active = false,
  });

  final String label;
  final String semantics;
  final VoidCallback onTap;
  final bool active;

  @override
  State<_KeyChip> createState() => _KeyChipState();
}

class _KeyChipState extends State<_KeyChip> {
  bool _focused = false;

  @override
  Widget build(BuildContext context) {
    final t = Tokens.of(context);
    final active = widget.active;
    return Semantics(
      button: true,
      toggled: widget.label == 'Ctrl' || widget.label == 'Alt' ? active : null,
      label: widget.semantics,
      excludeSemantics: true,
      onTap: widget.onTap,
      child: Padding(
        padding: const EdgeInsets.symmetric(horizontal: 2),
        child: InkWell(
          borderRadius: BorderRadius.circular(Radii.md),
          onTap: widget.onTap,
          onFocusChange: (f) => setState(() => _focused = f),
          child: AnimatedContainer(
            duration: Motion.of(context, Motion.short2),
            constraints: const BoxConstraints(minWidth: 48, minHeight: 48),
            padding: const EdgeInsets.symmetric(horizontal: Space.x3),
            alignment: Alignment.center,
            decoration: BoxDecoration(
              color: active ? Tokens.brand : t.accent,
              borderRadius: BorderRadius.circular(Radii.md),
              border: _focused ? Border.all(color: t.brandInk, width: 2) : null,
            ),
            child: Text(
              widget.label,
              style: AppText.mono(weight: 500)
                  .copyWith(color: active ? t.primaryForeground : t.foreground),
            ),
          ),
        ),
      ),
    );
  }
}
