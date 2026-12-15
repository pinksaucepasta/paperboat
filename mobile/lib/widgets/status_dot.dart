import 'package:material_ui/material_ui.dart';

import '../theme/motion.dart';
import '../theme/space.dart';

/// The 8px status dot. Always sits beside a word: colour alone is not enough.
class StatusDot extends StatelessWidget {
  const StatusDot({super.key, required this.on, this.color});

  final bool on;

  /// Overrides the online/offline colours, for other states.
  final Color? color;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    return ExcludeSemantics(
      child: AnimatedContainer(
        duration: Motion.of(context, Motion.short3),
        width: 8,
        height: 8,
        decoration: BoxDecoration(
          shape: BoxShape.circle,
          color:
              color ??
              (on ? cs.success : cs.onSurfaceVariant.withValues(alpha: 0.35)),
        ),
      ),
    );
  }
}
