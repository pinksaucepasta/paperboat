import 'dart:async';

import 'package:material_ui/material_ui.dart';
import 'package:flutter/services.dart';

import '../state/settings.dart';

/// Material 3 motion tokens (UX reference §3). One place for durations and curves.
abstract final class Motion {
  static const short2 = Duration(milliseconds: 100);
  static const short3 = Duration(milliseconds: 150);
  static const short4 = Duration(milliseconds: 200);
  static const medium1 = Duration(milliseconds: 250);
  static const medium2 = Duration(milliseconds: 300);

  /// How long a load runs before its skeleton shows: a reply faster than this never flashes one.
  static const skeletonDelay = medium2;

  /// Content and skeleton cross-fade, and a skeleton fades in, over this.
  static const fade = short4;

  static const enter = Cubic(0.05, 0.7, 0.1, 1.0);
  static const exit = Cubic(0.3, 0.0, 0.8, 0.15);
  static const standard = Cubic(0.2, 0.0, 0.0, 1.0);

  /// True when Android's "remove animations" is on.
  static bool reduced(BuildContext context) =>
      MediaQuery.disableAnimationsOf(context);

  /// [duration], or zero when animations are off.
  static Duration of(BuildContext context, Duration duration) =>
      reduced(context) ? Duration.zero : duration;
}

/// [AnimatedSize] that is left out while animations are off: with a zero duration it throws when its child changes
/// size.
class MotionSize extends StatelessWidget {
  const MotionSize({
    super.key,
    this.alignment = Alignment.center,
    required this.child,
  });

  final AlignmentGeometry alignment;
  final Widget child;

  @override
  Widget build(BuildContext context) => Motion.reduced(context)
      ? child
      : AnimatedSize(
          duration: Motion.short4,
          alignment: alignment,
          child: child,
        );
}

/// Best-effort haptics behind the Settings switch (UX reference §3 map).
/// Never awaited on the UI path.
class Haptics {
  const Haptics(this._settings);

  final Settings _settings;

  void selection() => _run(HapticFeedback.selectionClick);
  void light() => _run(HapticFeedback.lightImpact);
  void medium() => _run(HapticFeedback.mediumImpact);

  void _run(Future<void> Function() feedback) {
    if (!_settings.haptics) return;
    unawaited(feedback().catchError((Object _) {}));
  }
}
