import 'dart:async';

import 'package:material_ui/material_ui.dart';

import '../state/machines_model.dart' show LoadState;
import '../theme/motion.dart';

/// The one way a list or screen loads. While [state] is loading nothing shows for [Motion.skeletonDelay] (most
/// replies are faster), then [skeleton] fades in; when the data arrives the content cross-fades over it. A failure
/// shows [failed]. A screen with data to show keeps [LoadState.ready] while it refreshes and says so in its own
/// content, so rows never turn back into a skeleton.
class AsyncContent extends StatelessWidget {
  const AsyncContent({
    super.key,
    required this.state,
    required this.skeleton,
    required this.ready,
    required this.failed,
  });

  final LoadState state;

  /// Built from the real row's shape (the one skeleton of that row type).
  final Widget skeleton;
  final WidgetBuilder ready;
  final WidgetBuilder failed;

  @override
  Widget build(BuildContext context) {
    return AnimatedSwitcher(
      duration: Motion.of(context, Motion.fade),
      switchInCurve: Motion.enter,
      switchOutCurve: Motion.exit,
      layoutBuilder: (current, previous) => Stack(
        fit: StackFit.passthrough,
        children: [...previous, if (current != null) current],
      ),
      child: KeyedSubtree(
        key: ValueKey(state),
        child: switch (state) {
          LoadState.loading => DelayedSkeleton(child: skeleton),
          LoadState.ready => ready(context),
          LoadState.failed => failed(context),
        },
      ),
    );
  }
}

/// [child] (a skeleton) after [Motion.skeletonDelay], fading in; nothing before. For a list whose rows are built
/// by the screen itself (a sliver, or a ListView's children), where [AsyncContent] cannot wrap the content.
class DelayedSkeleton extends StatefulWidget {
  const DelayedSkeleton({super.key, required this.child});

  final Widget child;

  @override
  State<DelayedSkeleton> createState() => _DelayedSkeletonState();
}

class _DelayedSkeletonState extends State<DelayedSkeleton> {
  late final Timer _timer;
  var _shown = false;

  @override
  void initState() {
    super.initState();
    _timer = Timer(Motion.skeletonDelay, () {
      if (mounted) setState(() => _shown = true);
    });
  }

  @override
  void dispose() {
    _timer.cancel();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    return AnimatedOpacity(
      opacity: _shown ? 1 : 0,
      duration: Motion.of(context, Motion.fade),
      curve: Motion.enter,
      child: _shown ? widget.child : const SizedBox(width: double.infinity),
    );
  }
}
