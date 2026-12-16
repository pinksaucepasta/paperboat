import 'package:material_ui/material_ui.dart';

import '../../state/app_models.dart';
import '../../theme/app_theme.dart';
import '../../theme/motion.dart';
import '../../theme/space.dart';

/// A key of the row. [key] is a name the native view encodes like the same hardware key
/// (esc, tab, up, down, left, right, home, end, pageUp, pageDown); [text] is typed as text.
class _Key {
  const _Key(this.label, this.semantics, {this.key, this.text});
  final String label;
  final String semantics;
  final String? key;
  final String? text;
}

const _keys = [
  _Key('Esc', 'Escape', key: 'esc'),
  _Key('Tab', 'Tab', key: 'tab'),
  // Ctrl and Alt sit here, between Tab and the arrows.
  _Key('←', 'Left arrow', key: 'left'),
  _Key('↑', 'Up arrow', key: 'up'),
  _Key('↓', 'Down arrow', key: 'down'),
  _Key('→', 'Right arrow', key: 'right'),
  _Key('|', 'Pipe', text: '|'),
  _Key('~', 'Tilde', text: '~'),
  _Key('/', 'Slash', text: '/'),
  _Key('Home', 'Home', key: 'home'),
  _Key('End', 'End', key: 'end'),
  _Key('PgUp', 'Page up', key: 'pageUp'),
  _Key('PgDn', 'Page down', key: 'pageDown'),
];

/// Esc, Tab, Ctrl, Alt, arrows and the symbols a phone keyboard hides. Ctrl and Alt latch
/// for the next key typed on the row or on Android's keyboard; the native view owns the
/// latch and says when a key used it up, so [ctrl] and [alt] only show it.
class ExtraKeys extends StatelessWidget {
  const ExtraKeys({
    super.key,
    required this.ctrl,
    required this.alt,
    required this.onKey,
    required this.onText,
    required this.onModifiers,
    required this.onPaste,
    required this.onKeyboard,
  });

  final bool ctrl;
  final bool alt;
  final void Function(String key) onKey;
  final void Function(String text) onText;
  final void Function(bool ctrl, bool alt) onModifiers;
  final VoidCallback onPaste;
  final VoidCallback onKeyboard;

  void _press(BuildContext context, _Key k) {
    AppScope.of(context).haptics.selection();
    final key = k.key;
    key != null ? onKey(key) : onText(k.text!);
  }

  void _latch(BuildContext context, {required bool toggleCtrl}) {
    final haptics = AppScope.of(context).haptics;
    final nextCtrl = toggleCtrl ? !ctrl : ctrl;
    final nextAlt = toggleCtrl ? alt : !alt;
    if (toggleCtrl ? nextCtrl : nextAlt) {
      haptics.light();
    } else {
      haptics.selection();
    }
    onModifiers(nextCtrl, nextAlt);
  }

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    return Container(
      height: 56,
      decoration: BoxDecoration(
        color: cs.surfaceContainerLow,
        border: Border(top: BorderSide(color: cs.outlineVariant)),
      ),
      child: Row(
        children: [
          Expanded(
            child: ListView(
              scrollDirection: Axis.horizontal,
              padding: const EdgeInsets.symmetric(
                horizontal: Space.x2,
                vertical: 3,
              ),
              children: [
                for (final k in _keys.take(2)) _chip(context, k),
                _KeyChip(
                  label: 'Ctrl',
                  semantics: 'Control',
                  active: ctrl,
                  onTap: () => _latch(context, toggleCtrl: true),
                ),
                _KeyChip(
                  label: 'Alt',
                  semantics: 'Alt',
                  active: alt,
                  onTap: () => _latch(context, toggleCtrl: false),
                ),
                for (final k in _keys.skip(2)) _chip(context, k),
              ],
            ),
          ),
          IconButton(
            tooltip: 'Paste',
            onPressed: onPaste,
            icon: const Icon(Icons.content_paste, size: 22),
          ),
          IconButton(
            tooltip: 'Show keyboard',
            onPressed: onKeyboard,
            icon: const Icon(Icons.keyboard_outlined, size: 22),
          ),
        ],
      ),
    );
  }

  Widget _chip(BuildContext context, _Key k) => _KeyChip(
    label: k.label,
    semantics: k.semantics,
    onTap: () => _press(context, k),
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
    final cs = Theme.of(context).colorScheme;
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
          borderRadius: BorderRadius.circular(12),
          onTap: widget.onTap,
          onFocusChange: (f) => setState(() => _focused = f),
          child: AnimatedContainer(
            duration: Motion.of(context, Motion.short2),
            constraints: const BoxConstraints(minWidth: 48, minHeight: 48),
            padding: const EdgeInsets.symmetric(horizontal: Space.x3),
            alignment: Alignment.center,
            decoration: BoxDecoration(
              color: active ? cs.primary : cs.secondaryContainer,
              borderRadius: BorderRadius.circular(12),
              border: _focused ? Border.all(color: cs.primary, width: 2) : null,
            ),
            child: Text(
              widget.label,
              style: AppText.mono(weight: 500).copyWith(
                color: active ? cs.onPrimary : cs.onSecondaryContainer,
              ),
            ),
          ),
        ),
      ),
    );
  }
}
