import 'package:material_ui/material_ui.dart';

import '../theme/space.dart';
import 'copy.dart';

enum ReasonTone { neutral, error, success, warning }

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
      ReasonTone.warning => (cs.tertiaryContainer, cs.onTertiaryContainer),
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
                mainAxisSize: MainAxisSize.min,
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  MergeSemantics(
                    child: Column(
                      mainAxisSize: MainAxisSize.min,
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
                    // In the card's ink: the theme's own outline does not show on the wash.
                    OutlinedButtonTheme(
                      data: OutlinedButtonThemeData(
                        style: OutlinedButton.styleFrom(
                          foregroundColor: ink,
                          side: BorderSide(color: ink),
                        ),
                      ),
                      child: action!,
                    ),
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

/// The one way a failure looks: what failed, the core's sentence as it is (it carries the support reference),
/// Retry when there is something to retry, and Copy details to send the reference on.
class ProblemCard extends StatelessWidget {
  const ProblemCard({
    super.key,
    required this.title,
    this.message,
    this.onRetry,
    this.retryLabel = 'Retry',
  });

  final String title;
  final String? message;
  final VoidCallback? onRetry;
  final String retryLabel;

  @override
  Widget build(BuildContext context) {
    final detail = message == null || message == title ? null : message;
    // The text button on the error wash takes the error role: the default one is blue on pink.
    final onError = Theme.of(context).colorScheme.onErrorContainer;
    return Semantics(
      liveRegion: true,
      child: ReasonCard(
        icon: Icons.error_outline,
        title: title,
        fix: detail,
        tone: ReasonTone.error,
        action: Wrap(
          spacing: Space.x2,
          children: [
            if (onRetry != null)
              OutlinedButton(onPressed: onRetry, child: Text(retryLabel)),
            if (detail != null)
              TextButton.icon(
                style: TextButton.styleFrom(foregroundColor: onError),
                onPressed: () => copyText(context, detail, 'error details'),
                icon: const Icon(Icons.content_copy),
                label: const Text('Copy details'),
              ),
          ],
        ),
      ),
    );
  }
}
