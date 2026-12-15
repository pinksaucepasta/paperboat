import 'package:material_ui/material_ui.dart';

import '../theme/space.dart';

enum ReasonTone { neutral, error, success }

/// A filled card that says what is wrong and what to do about it: icon, a title, one fix sentence, an optional action.
class ReasonCard extends StatelessWidget {
  const ReasonCard({
    super.key,
    required this.icon,
    required this.title,
    this.fix,
    this.action,
    this.tone = ReasonTone.neutral,
  });

  final IconData icon;
  final String title;
  final String? fix;
  final Widget? action;
  final ReasonTone tone;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    final (wash, ink) = switch (tone) {
      ReasonTone.neutral => (cs.surfaceContainerHighest, cs.onSurfaceVariant),
      ReasonTone.error => (cs.errorContainer, cs.onErrorContainer),
      ReasonTone.success => (cs.primaryContainer, cs.onPrimaryContainer),
    };
    return Card(
      color: wash,
      elevation: 0,
      margin: EdgeInsets.zero,
      child: Padding(
        padding: const EdgeInsets.all(Space.x4),
        child: Row(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            ExcludeSemantics(
              child: Padding(
                padding: const EdgeInsets.only(top: 2),
                child: Icon(icon, color: ink),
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
                        Text(
                          title,
                          style: text.titleMedium?.copyWith(
                            color: tone == ReasonTone.neutral
                                ? cs.onSurface
                                : ink,
                          ),
                        ),
                        if (fix != null) ...[
                          const SizedBox(height: Space.x1),
                          Text(
                            fix!,
                            style: text.bodyMedium?.copyWith(color: ink),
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
      ),
    );
  }
}
