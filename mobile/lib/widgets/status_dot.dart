import 'package:material_ui/material_ui.dart';

import '../theme/motion.dart';
import '../theme/space.dart';

/// What a status dot sits beside, and how far below the middle of the line the middle of those letters is, for the 12
/// to 16 px text dots are used with (test/status_dot_render_test.dart measures it in the rendered picture).
enum DotLetters {
  /// A word that starts with a capital: "Connected".
  capital(-0.35),

  /// A machine's name, always lowercase.
  small(0.9),

  /// A list with names of both kinds ("homelab", "Pixel 9"): one line for all its dots.
  mixed(0.3);

  const DotLetters(this.drop);
  final double drop;
}

/// The 8px status dot. Always sits beside a word: colour alone is not enough.
class StatusDot extends StatelessWidget {
  const StatusDot({
    super.key,
    required this.on,
    this.color,
    this.letters = DotLetters.capital,
  });

  final bool on;

  /// Overrides the online/offline colors, for other states.
  final Color? color;
  final DotLetters letters;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    return Transform.translate(
      // Not scale(drop): a text scaler takes no negative size.
      offset: Offset(
        0,
        letters.drop * MediaQuery.textScalerOf(context).scale(1),
      ),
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

/// A name with its status behind it: the dot, which a screen reader hears as [state]. No dot while [state] is ''.
class DotName extends StatelessWidget {
  const DotName(
    this.name, {
    super.key,
    required this.state,
    this.on = false,
    this.color,
    this.letters = DotLetters.mixed,
    this.style,
    this.tapSays = false,
    this.says = false,
  });

  final String name;
  final String state;
  final bool on;
  final Color? color;
  final DotLetters letters;

  /// The name's; titleMedium when null.
  final TextStyle? style;

  /// A tap on the dot shows [state], as the console's dots do: for a row with nowhere else to read it.
  final bool tapSays;

  /// [state] is also written behind the dot; the name is cut first.
  final bool says;

  @override
  Widget build(BuildContext context) {
    return Row(
      children: [
        Flexible(
          child: Text(
            name,
            maxLines: 1,
            overflow: TextOverflow.ellipsis,
            style: style ?? Theme.of(context).textTheme.titleMedium,
          ),
        ),
        if (state.isNotEmpty) _dot(),
        if (says && state.isNotEmpty)
          Padding(
            padding: const EdgeInsets.only(left: 6), // as the console's
            child: ExcludeSemantics(
              child: Text(
                state,
                maxLines: 1,
                style: Theme.of(context).textTheme.bodySmall?.copyWith(
                  color: Theme.of(context).colorScheme.onSurfaceVariant,
                ),
              ),
            ),
          ),
      ],
    );
  }

  Widget _dot() {
    final dot = Semantics(
      label: state,
      child: StatusDot(on: on, color: color, letters: letters),
    );
    if (!tapSays || says) {
      return Padding(
        padding: const EdgeInsets.only(left: Space.x2),
        child: dot,
      );
    }
    return Tooltip(
      message: state,
      triggerMode: TooltipTriggerMode.tap,
      excludeFromSemantics: true, // the dot already says it
      // The padding is the gap before the dot, and room for a finger.
      child: Padding(padding: const EdgeInsets.all(Space.x2), child: dot),
    );
  }
}
