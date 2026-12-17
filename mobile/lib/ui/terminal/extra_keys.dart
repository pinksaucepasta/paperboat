import 'package:material_ui/material_ui.dart';

import '../../state/app_models.dart';
import '../../theme/app_theme.dart';
import '../../theme/motion.dart';
import '../../theme/space.dart';
import 'extra_key_defs.dart';

/// The person's keys (Esc, Tab, Ctrl, Alt, arrows and the symbols a phone keyboard hides by default), then Paste
/// and the keyboard button. Ctrl and Alt latch for the next key typed on the row or on Android's keyboard; the
/// native view owns the latch and says when a key used it up, so [ctrl] and [alt] only show it.
class ExtraKeys extends StatelessWidget {
  const ExtraKeys({
    super.key,
    required this.keys,
    required this.ctrl,
    required this.alt,
    required this.onKey,
    required this.onText,
    required this.onModifiers,
    required this.onPaste,
    required this.onKeyboard,
  });

  final List<ExtraKeyDef> keys;
  final bool ctrl;
  final bool alt;
  final void Function(String key) onKey;
  final void Function(String text) onText;
  final void Function(bool ctrl, bool alt) onModifiers;
  final VoidCallback onPaste;
  final VoidCallback onKeyboard;

  void _press(BuildContext context, ExtraKeyDef k) {
    AppScope.of(context).haptics.selection();
    final key = k.key;
    key != null ? onKey(key) : onText(k.typed);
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
              children: [for (final k in keys) _chip(context, k)],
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

  Widget _chip(BuildContext context, ExtraKeyDef k) {
    final modifier = k.modifier;
    if (modifier == null) {
      return _KeyChip(
        label: k.label,
        semantics: k.semantics,
        onTap: () => _press(context, k),
      );
    }
    final isCtrl = modifier == ExtraKeyModifier.ctrl;
    return _KeyChip(
      label: k.label,
      semantics: k.semantics,
      active: isCtrl ? ctrl : alt,
      toggle: true,
      onTap: () => _latch(context, toggleCtrl: isCtrl),
    );
  }
}

class _KeyChip extends StatefulWidget {
  const _KeyChip({
    required this.label,
    required this.semantics,
    required this.onTap,
    this.active = false,
    this.toggle = false,
  });

  final String label;
  final String semantics;
  final VoidCallback onTap;
  final bool active;

  /// A latch (Ctrl, Alt): a screen reader says whether it is on.
  final bool toggle;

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
      toggled: widget.toggle ? active : null,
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
