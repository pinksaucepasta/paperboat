import 'package:flutter/gestures.dart';
import 'package:material_ui/material_ui.dart';

/// Opens the navigation drawer on a swipe to the right that starts in the left half of [child], as Slack and Gmail do.
/// Flutter's own drawer swipe covers only the first 20 dp, which Android's back gesture takes for itself. What scrolls
/// sideways inside [child] keeps its swipes, and a swipe to the left is never claimed here.
class DrawerSwipe extends StatefulWidget {
  const DrawerSwipe({super.key, required this.child});

  final Widget child;

  @override
  State<DrawerSwipe> createState() => _DrawerSwipeState();
}

class _DrawerSwipeState extends State<DrawerSwipe> {
  /// How far the finger goes, after the swipe is recognised, before the drawer opens under it.
  static const _enough = 24.0;

  double _start = 0;
  bool _done = false;

  void _begin(DragStartDetails d) {
    _start = d.globalPosition.dx;
    _done = _start > MediaQuery.sizeOf(context).width / 2;
  }

  void _move(DragUpdateDetails d) {
    if (_done || d.globalPosition.dx - _start < _enough) return;
    _done = true;
    Scaffold.of(context).openDrawer();
  }

  @override
  Widget build(BuildContext context) => RawGestureDetector(
    behavior: HitTestBehavior.translucent,
    // The menu button does the same for a screen reader.
    excludeFromSemantics: true,
    gestures: {
      _RightDrag: GestureRecognizerFactoryWithHandlers<_RightDrag>(
        _RightDrag.new,
        (drag) => drag
          ..gestureSettings = MediaQuery.maybeGestureSettingsOf(context)
          ..onStart = _begin
          ..onUpdate = _move,
      ),
    },
    child: widget.child,
  );
}

/// A horizontal drag that claims the finger only once it moved to the right.
class _RightDrag extends HorizontalDragGestureRecognizer {
  @override
  bool hasSufficientGlobalDistanceToAccept(
    PointerDeviceKind pointerDeviceKind,
    double? deviceTouchSlop,
  ) =>
      globalDistanceMoved > 0 &&
      super.hasSufficientGlobalDistanceToAccept(
        pointerDeviceKind,
        deviceTouchSlop,
      );
}
