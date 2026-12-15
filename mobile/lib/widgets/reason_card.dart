import 'package:material_ui/material_ui.dart';

import '../theme/tokens.dart';

/// A filled panel that says what is wrong and what to do about it: icon, a title, one fix sentence, an optional action.
class ReasonCard extends StatelessWidget {
  const ReasonCard({
    super.key,
    required this.icon,
    required this.title,
    this.fix,
    this.action,
    this.tone,
  });

  final IconData icon;
  final String title;
  final String? fix;
  final Widget? action;

  /// The icon and wash colour; the muted ink when null.
  final Color? tone;

  @override
  Widget build(BuildContext context) {
    final t = Tokens.of(context);
    final text = Theme.of(context).textTheme;
    final ink = tone ?? t.mutedForeground;
    return Container(
      width: double.infinity,
      padding: const EdgeInsets.all(Space.x4),
      decoration: BoxDecoration(
        color: tone == null ? t.surface : tone!.withValues(alpha: 0.1),
        borderRadius: BorderRadius.circular(Radii.lg),
      ),
      child: Row(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          ExcludeSemantics(
            child: Padding(
              padding: const EdgeInsets.only(top: 2),
              child: Icon(icon, size: 22, color: ink),
            ),
          ),
          const SizedBox(width: Space.x3),
          Expanded(
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                MergeSemantics(
                  child: Column(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    children: [
                      Text(title, style: text.titleMedium),
                      if (fix != null) ...[
                        const SizedBox(height: Space.x1),
                        Text(
                          fix!,
                          style: text.bodyMedium?.copyWith(
                            color: t.mutedForeground,
                          ),
                        ),
                      ],
                    ],
                  ),
                ),
                if (action != null) ...[
                  const SizedBox(height: Space.x3),
                  action!,
                ],
              ],
            ),
          ),
        ],
      ),
    );
  }
}
