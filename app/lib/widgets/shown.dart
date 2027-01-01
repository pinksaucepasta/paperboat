import 'dart:async';

import 'package:flutter/widgets.dart';

/// Knows whether the widget is what the person is looking at: on the chosen page of an IndexedStack, and on the route in
/// front. What is not shown does not fetch; [onShown] is where it catches up.
mixin Shown<T extends StatefulWidget> on State<T> {
  var _shown = false;

  bool get shown => _shown;

  /// It came into view, the first time too.
  void onShown() {}

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    final now =
        Visibility.of(context) && (ModalRoute.isCurrentOf(context) ?? true);
    if (now == _shown) return;
    _shown = now;
    if (now) onShown();
  }
}

/// Runs [onTick] every [every] while [child] is shown and the app is in front, and nothing otherwise: for what the core
/// has no event for.
class PollWhileShown extends StatefulWidget {
  const PollWhileShown({
    super.key,
    this.every = const Duration(seconds: 30),
    required this.onTick,
    required this.child,
  });

  final Duration every;
  final VoidCallback onTick;
  final Widget child;

  @override
  State<PollWhileShown> createState() => _PollWhileShownState();
}

class _PollWhileShownState extends State<PollWhileShown>
    with Shown<PollWhileShown> {
  Timer? _timer;
  late final AppLifecycleListener _life;

  @override
  void initState() {
    super.initState();
    _life = AppLifecycleListener(onStateChange: (_) => _sync());
  }

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    _sync();
  }

  void _sync() {
    final life = WidgetsBinding.instance.lifecycleState;
    final front = life == null || life == AppLifecycleState.resumed;
    if (!shown || !front) {
      _timer?.cancel();
      _timer = null;
    } else {
      _timer ??= Timer.periodic(widget.every, (_) => widget.onTick());
    }
  }

  @override
  void dispose() {
    _timer?.cancel();
    _life.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) => widget.child;
}
