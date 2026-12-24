import 'package:material_ui/material_ui.dart';

import '../theme/space.dart';
import '../ui/format.dart';

/// "Couldn't load X." with Retry, or the core's sentence under it.
class LoadError extends StatelessWidget {
  const LoadError({
    super.key,
    required this.what,
    required this.onRetry,
    this.message,
  });

  final String what;
  final String? message;
  final VoidCallback onRetry;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    // Scrolls when a long core message does not fit the room the screen gives it.
    return Center(
      child: SingleChildScrollView(
        padding: const EdgeInsets.all(Space.x6),
        child: Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            Semantics(
              liveRegion: true,
              child: Text(
                'Couldn’t load $what.',
                style: Theme.of(context).textTheme.titleMedium,
                textAlign: TextAlign.center,
              ),
            ),
            if (message != null) ...[
              const SizedBox(height: Space.x2),
              Text(
                message!,
                style: Theme.of(context).textTheme.bodySmall
                    ?.copyWith(color: cs.onSurfaceVariant),
                textAlign: TextAlign.center,
              ),
            ],
            const SizedBox(height: Space.x4),
            OutlinedButton(onPressed: onRetry, child: const Text('Retry')),
          ],
        ),
      ),
    );
  }
}

/// A list that has never had items: icon, title, one line, the action.
class EmptyState extends StatelessWidget {
  const EmptyState({
    super.key,
    required this.icon,
    required this.title,
    this.detail,
    this.action,
  });

  final IconData icon;
  final String title;
  final String? detail;
  final Widget? action;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    return Center(
      child: SingleChildScrollView(
        padding: const EdgeInsets.all(Space.x6),
        child: Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            Icon(icon, size: 32, color: cs.onSurfaceVariant),
            const SizedBox(height: Space.x3),
            Text(title, style: text.titleMedium, textAlign: TextAlign.center),
            if (detail != null) ...[
              const SizedBox(height: Space.x1),
              Text(
                detail!,
                style: text.bodyMedium?.copyWith(color: cs.onSurfaceVariant),
                textAlign: TextAlign.center,
              ),
            ],
            if (action != null) ...[const SizedBox(height: Space.x4), action!],
          ],
        ),
      ),
    );
  }
}

/// A quiet strip across the top of the app while the device has no network.
class OfflineBanner extends StatelessWidget {
  const OfflineBanner({super.key});

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    return Semantics(
      liveRegion: true,
      container: true,
      child: Container(
        width: double.infinity,
        color: cs.surfaceContainerLow,
        padding: const EdgeInsets.symmetric(
          horizontal: Space.x4,
          vertical: Space.x2,
        ),
        child: Row(
          children: [
            Icon(Icons.wifi_off, size: 18, color: cs.onSurfaceVariant),
            const SizedBox(width: Space.x3),
            Expanded(
              child: Text(
                'You are offline.',
                style: Theme.of(context).textTheme.bodySmall
                    ?.copyWith(color: cs.onSurfaceVariant),
              ),
            ),
          ],
        ),
      ),
    );
  }
}

/// Across the top while the server is under maintenance: a state, not a failure, with nothing to press. What the app
/// lists stays below it, and it goes away by itself.
class MaintenanceBanner extends StatelessWidget {
  const MaintenanceBanner({super.key, this.text = '', this.expectedEnd});

  final String text;
  final DateTime? expectedEnd;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final style = Theme.of(context).textTheme.bodySmall
        ?.copyWith(color: cs.onSecondaryContainer);
    final back = expectedBack(expectedEnd, DateTime.now());
    return Semantics(
      liveRegion: true,
      container: true,
      child: Container(
        width: double.infinity,
        color: cs.secondaryContainer,
        padding: const EdgeInsets.symmetric(
          horizontal: Space.x4,
          vertical: Space.x2,
        ),
        child: Row(
          children: [
            Icon(Icons.construction, size: 18, color: cs.onSecondaryContainer),
            const SizedBox(width: Space.x3),
            Expanded(
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Text(
                    ['Paperboat is under maintenance.', ?back].join(' '),
                    style: style,
                  ),
                  if (text.isNotEmpty) Text(text, style: style),
                ],
              ),
            ),
          ],
        ),
      ),
    );
  }
}
