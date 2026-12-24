import 'dart:async';

import 'package:flutter/gestures.dart';
import 'package:flutter/semantics.dart';
import 'package:material_ui/material_ui.dart';

import '../../state/app_models.dart';
import '../../theme/app_theme.dart';
import '../../theme/motion.dart';
import 'extra_key_defs.dart';

/// How long a key is held before it repeats or a modifier locks (Android's long-press time, as Termux
/// ExtraKeysView.java:224) and how often a repeating key fires then (Termux DEFAULT_LONG_PRESS_REPEAT_DELAY, :144).
const _repeatEvery = Duration(milliseconds: 80);

/// A row is 37.5 dp tall at the default scale, as Termux's (activity_termux.xml:101): a terminal wants the screen, and
/// the key-height setting makes the rows taller. A key never gets narrower than this before the row scrolls.
const _rowHeight = 37.5;
const _minKeyWidth = 40.0;

/// What is drawn on a key: its label, or an icon for the arrows (text arrows look bad on phones).
class ExtraKeyFace extends StatelessWidget {
  const ExtraKeyFace(this.def, {super.key, required this.style});

  final ExtraKeyDef def;
  final TextStyle style;

  static const _icons = {
    'left': Icons.arrow_back,
    'up': Icons.arrow_upward,
    'down': Icons.arrow_downward,
    'right': Icons.arrow_forward,
  };

  @override
  Widget build(BuildContext context) {
    final icon = def.custom ? null : _icons[def.key];
    if (icon == null) return Text(def.label, maxLines: 1, style: style);
    return Icon(icon, size: (style.fontSize ?? 14) * 1.3, color: style.color);
  }
}

/// The person's keys in rows (Termux's two rows by default). Keys share a
/// row's width equally, as Termux's grid does (ExtraKeysView.java:472-482). Ctrl and Alt latch for the next key
/// typed on the rows or on Android's keyboard, and a long press locks them until they are tapped off; the
/// native view owns the latch and says when a key used it up, so [ctrl] and [alt] only show it. Arrows, Backspace,
/// Delete and the page keys repeat while held; a key with a swipe-up key sends it on a swipe.
class ExtraKeys extends StatelessWidget {
  const ExtraKeys({
    super.key,
    required this.keys,
    required this.ctrl,
    required this.alt,
    this.ctrlLocked = false,
    this.altLocked = false,
    this.scale = 1.0,
    required this.onKey,
    required this.onText,
    required this.onModifiers,
    this.leading,
  });

  /// A fixed control before the keys.
  final Widget? leading;
  final List<ExtraKeyDef> keys;
  final bool ctrl;
  final bool alt;
  final bool ctrlLocked;
  final bool altLocked;

  /// How much taller or shorter than the default the rows are.
  final double scale;
  final void Function(String key) onKey;
  final void Function(String text) onText;
  final void Function(bool ctrl, bool alt, bool ctrlLock, bool altLock)
  onModifiers;

  void _press(BuildContext context, ExtraKeyDef k) {
    final key = k.key;
    key != null ? onKey(key) : onText(k.typed);
  }

  /// A tap on Ctrl or Alt turns its latch on or off (and a lock off); [lock] is a long press: on and locked, or off.
  void _modifier(
    BuildContext context,
    ExtraKeyModifier modifier, {
    required bool lock,
  }) {
    final haptics = AppScope.of(context).haptics;
    final isCtrl = modifier == ExtraKeyModifier.ctrl;
    final on = isCtrl ? ctrl : alt;
    final next = !on;
    lock ? haptics.medium() : (next ? haptics.light() : haptics.selection());
    final nextCtrl = isCtrl ? next : ctrl;
    final nextAlt = isCtrl ? alt : next;
    onModifiers(
      nextCtrl,
      nextAlt,
      isCtrl ? next && lock : ctrl && ctrlLocked,
      isCtrl ? alt && altLocked : next && lock,
    );
  }

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final rows = extraKeyRows(keys);
    final height = _rowHeight * scale;
    return Container(
      decoration: BoxDecoration(
        color: cs.surfaceContainerLow,
        border: Border(top: BorderSide(color: cs.outlineVariant)),
      ),
      padding: const EdgeInsets.symmetric(vertical: 2),
      child: Row(
        children: [
          ?leading,
          Expanded(
            child: Column(
              mainAxisSize: MainAxisSize.min,
              children: [
                for (final row in rows)
                  SizedBox(
                    height: height,
                    child: _KeyRow(
                      keys: row,
                      ctrl: ctrl,
                      alt: alt,
                      ctrlLocked: ctrlLocked,
                      altLocked: altLocked,
                      onPress: (k) => _press(context, k),
                      onModifier: (m, {required lock}) =>
                          _modifier(context, m, lock: lock),
                    ),
                  ),
              ],
            ),
          ),
        ],
      ),
    );
  }
}

/// One row: its keys share the width equally; when they would be narrower than [_minKeyWidth] the row scrolls.
class _KeyRow extends StatelessWidget {
  const _KeyRow({
    required this.keys,
    required this.ctrl,
    required this.alt,
    required this.ctrlLocked,
    required this.altLocked,
    required this.onPress,
    required this.onModifier,
  });

  final List<ExtraKeyDef> keys;
  final bool ctrl;
  final bool alt;
  final bool ctrlLocked;
  final bool altLocked;
  final void Function(ExtraKeyDef key) onPress;
  final void Function(ExtraKeyModifier modifier, {required bool lock})
  onModifier;

  @override
  Widget build(BuildContext context) {
    Widget cell(ExtraKeyDef k) {
      final modifier = k.modifier;
      final isCtrl = modifier == ExtraKeyModifier.ctrl;
      return _KeyCell(
        def: k,
        active: modifier == null ? false : (isCtrl ? ctrl : alt),
        locked: modifier == null ? false : (isCtrl ? ctrlLocked : altLocked),
        onPress: () =>
            modifier == null ? onPress(k) : onModifier(modifier, lock: false),
        onPopup: k.popup == null ? null : () => onPress(k.popup!),
        onLongPress: modifier == null
            ? null
            : () => onModifier(modifier, lock: true),
      );
    }

    return LayoutBuilder(
      builder: (context, box) {
        if (keys.length * _minKeyWidth <= box.maxWidth) {
          return Row(
            children: [for (final k in keys) Expanded(child: cell(k))],
          );
        }
        return ListView(
          scrollDirection: Axis.horizontal,
          children: [
            for (final k in keys)
              SizedBox(width: _minKeyWidth + 8, child: cell(k)),
          ],
        );
      },
    );
  }
}

/// One key: a tap presses it, a hold repeats it (arrows, Backspace, Delete, page keys) or locks Ctrl and Alt, a
/// swipe up sends its popup key. Gestures come from raw pointers, as Termux's touch listener does
/// (ExtraKeysView.java:420-470): a held key keeps getting the pointer whatever it moves over.
class _KeyCell extends StatefulWidget {
  const _KeyCell({
    required this.def,
    required this.active,
    required this.locked,
    required this.onPress,
    this.onPopup,
    this.onLongPress,
  });

  final ExtraKeyDef def;
  final bool active;
  final bool locked;
  final VoidCallback onPress;
  final VoidCallback? onPopup;
  final VoidCallback? onLongPress;

  @override
  State<_KeyCell> createState() => _KeyCellState();
}

class _KeyCellState extends State<_KeyCell> {
  Timer? _hold;
  Timer? _repeat;
  OverlayEntry? _popup;
  bool _down = false;
  bool _held =
      false; // the hold already did its work, so the release is not a tap
  bool _moved = false; // the finger travelled (a scroll of the row): no tap
  Offset _origin = Offset.zero;

  bool get _isModifier => widget.def.modifier != null;

  void _haptic() => AppScope.of(context).haptics.selection();

  void _stop() {
    _hold?.cancel();
    _repeat?.cancel();
    _hold = _repeat = null;
  }

  void _hidePopup() {
    _popup?.remove();
    _popup = null;
  }

  void _onDown(PointerDownEvent e) {
    setState(() => _down = true);
    _held = false;
    _moved = false;
    _origin = e.localPosition;
    _stop();
    final repeats = widget.def.repeats;
    final locks = _isModifier;
    if (!repeats && !locks) return;
    _hold = Timer(kLongPressTimeout, () {
      _held = true;
      if (repeats) {
        widget.onPress();
        _repeat = Timer.periodic(_repeatEvery, (_) => widget.onPress());
      } else {
        widget.onLongPress?.call();
      }
    });
  }

  void _onMove(PointerMoveEvent e) {
    // Above the key's top edge: the popup shows; back over the key it goes away (Termux :430-441).
    if (widget.onPopup != null) {
      if (_popup == null && e.localPosition.dy < 0) {
        _stop();
        _showPopup();
      } else if (_popup != null && e.localPosition.dy >= 0) {
        _hidePopup();
      }
    }
    // A drag past the touch slop is a scroll of the row (or a miss), not a press or a hold.
    if (_popup == null &&
        !_moved &&
        (e.localPosition - _origin).distance > kTouchSlop) {
      _moved = true;
      _stop();
    }
  }

  void _onUp(PointerUpEvent e) {
    final popupShown = _popup != null;
    _stop();
    _hidePopup();
    setState(() => _down = false);
    if (popupShown) {
      _haptic();
      widget.onPopup?.call();
    } else if (!_held && !_moved) {
      _haptic();
      widget.onPress();
    }
  }

  void _onCancel(PointerCancelEvent e) {
    _stop();
    _hidePopup();
    setState(() => _down = false);
  }

  void _showPopup() {
    final popup = widget.def.popup;
    final box = context.findRenderObject();
    if (popup == null || box is! RenderBox) return;
    final origin = box.localToGlobal(Offset.zero);
    final size = box.size;
    final cs = Theme.of(context).colorScheme;
    _popup = OverlayEntry(
      builder: (context) => Positioned(
        left: origin.dx,
        top: origin.dy - size.height - 6,
        width: size.width,
        height: size.height,
        child: IgnorePointer(
          child: Material(
            color: cs.primary,
            elevation: 4,
            borderRadius: BorderRadius.circular(8),
            child: Center(
              child: ExtraKeyFace(
                popup,
                style: AppText.mono(weight: 500).copyWith(color: cs.onPrimary),
              ),
            ),
          ),
        ),
      ),
    );
    Overlay.of(context).insert(_popup!);
    AppScope.of(context).haptics.light();
  }

  @override
  void dispose() {
    _stop();
    _hidePopup();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final def = widget.def;
    final on = widget.active;
    final popup = def.popup;
    final actions = <CustomSemanticsAction, VoidCallback>{
      if (popup != null)
        CustomSemanticsAction(label: 'Send ${popup.semantics}'): () =>
            widget.onPopup?.call(),
      if (widget.onLongPress != null)
        CustomSemanticsAction(
          label: on ? 'Turn ${def.semantics} off' : 'Lock ${def.semantics}',
        ): widget.onLongPress!,
    };
    return Semantics(
      button: true,
      toggled: _isModifier ? on : null,
      label: def.semantics,
      value: widget.locked ? 'locked' : null,
      excludeSemantics: true,
      onTap: widget.onPress,
      customSemanticsActions: actions,
      child: Listener(
        behavior: HitTestBehavior.opaque,
        onPointerDown: _onDown,
        onPointerMove: _onMove,
        onPointerUp: _onUp,
        onPointerCancel: _onCancel,
        child: Padding(
          padding: const EdgeInsets.all(2),
          child: AnimatedContainer(
            duration: Motion.of(context, Motion.short2),
            alignment: Alignment.center,
            decoration: BoxDecoration(
              color: on || _down ? cs.primary : cs.surfaceContainerHigh,
              borderRadius: BorderRadius.circular(10),
              border: widget.locked
                  ? Border(bottom: BorderSide(color: cs.onPrimary, width: 3))
                  : null,
            ),
            // The stack fills the key: left to shrink to the label, the swipe-up mark below sat in the corner of the
            // label's own box and was drawn over it ("/" over "\", "-" beside "|"), which read as a broken font.
            child: Stack(
              fit: StackFit.expand,
              children: [
                Center(
                  // With large text "PgUp" is wider than its key.
                  child: FittedBox(
                    fit: BoxFit.scaleDown,
                    child: ExtraKeyFace(
                      def,
                      style: AppText.mono(weight: 500).copyWith(
                        color: on || _down ? cs.onPrimary : cs.onSurface,
                      ),
                    ),
                  ),
                ),
                // A small mark in the corner says a swipe up does something.
                if (popup != null)
                  Positioned(
                    top: 1,
                    right: 3,
                    child: ExcludeSemantics(
                      child: ExtraKeyFace(
                        popup,
                        style: AppText.mono(size: 12).copyWith(
                          color:
                              (on || _down ? cs.onPrimary : cs.onSurfaceVariant)
                                  .withValues(alpha: 0.6),
                        ),
                      ),
                    ),
                  ),
              ],
            ),
          ),
        ),
      ),
    );
  }
}
