import 'package:material_ui/material_ui.dart';

import '../theme/motion.dart';
import '../theme/space.dart';

/// The 8px status dot. Always sits beside a word: colour alone is not enough. It sits on the middle of that word's
/// lowercase letters; centred on the line it would read as too high.
class StatusDot extends StatelessWidget {
  const StatusDot({super.key, required this.on, this.color});

  final bool on;

  /// Overrides the online/offline colours, for other states.
  final Color? color;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    return Transform.translate(
      // 0.08 of the text's size, from Roboto's metrics (JetBrains Mono's are the same): within 0.2 px for the 12 to
      // 16 px text it is used beside.
      offset: Offset(0, MediaQuery.textScalerOf(context).scale(1.1)),
      child: ExcludeSemantics(
        child: AnimatedContainer(
          duration: Motion.of(context, Motion.short3),
          width: 8,
          height: 8,
          decoration: BoxDecoration(
            shape: BoxShape.circle,
            color: color ?? (on ? cs.success : cs.outline), // 3:1 on the ground
          ),
        ),
      ),
    );
  }
}
