import 'package:material_ui/material_ui.dart';

import '../theme/motion.dart';

/// Placeholder bars that shimmer while data loads. Still when animations are off.
class Skeleton extends StatefulWidget {
  const Skeleton({super.key, this.width, this.height = 14});

  final double? width;
  final double height;

  @override
  State<Skeleton> createState() => _SkeletonState();
}

class _SkeletonState extends State<Skeleton>
    with SingleTickerProviderStateMixin {
  late final AnimationController _controller = AnimationController(
    vsync: this,
    duration: const Duration(milliseconds: 1200),
  );

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    if (Motion.reduced(context)) {
      _controller.stop();
    } else if (!_controller.isAnimating) {
      _controller.repeat();
    }
  }

  @override
  void dispose() {
    _controller.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    return ExcludeSemantics(
      child: RepaintBoundary(
        child: AnimatedBuilder(
          animation: _controller,
          builder: (context, _) {
            final x = -1.0 + 3.0 * _controller.value;
            return Container(
              width: widget.width,
              height: widget.height,
              decoration: BoxDecoration(
                borderRadius: BorderRadius.circular(8),
                gradient: LinearGradient(
                  begin: Alignment(x - 1, 0),
                  end: Alignment(x + 1, 0),
                  colors: [
                    cs.surfaceContainerHigh,
                    cs.surfaceContainerHighest,
                    cs.surfaceContainerHigh,
                  ],
                  stops: const [0.2, 0.5, 0.8],
                ),
              ),
            );
          },
        ),
      ),
    );
  }
}
