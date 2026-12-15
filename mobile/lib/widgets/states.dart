import 'package:flutter/material.dart';
import 'package:phosphor_flutter/phosphor_flutter.dart';

import '../theme/tokens.dart';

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
    final t = Tokens.of(context);
    return Center(
      child: Padding(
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
                    ?.copyWith(color: t.mutedForeground),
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
    final t = Tokens.of(context);
    final text = Theme.of(context).textTheme;
    return Center(
      child: SingleChildScrollView(
        padding: const EdgeInsets.all(Space.x6),
        child: Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            PhosphorIcon(icon, size: 32, color: t.mutedForeground),
            const SizedBox(height: Space.x3),
            Text(title, style: text.titleMedium, textAlign: TextAlign.center),
            if (detail != null) ...[
              const SizedBox(height: Space.x1),
              Text(
                detail!,
                style: text.bodyMedium?.copyWith(color: t.mutedForeground),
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

/// A quiet strip across the top of the app while the phone has no network.
class OfflineBanner extends StatelessWidget {
  const OfflineBanner({super.key});

  @override
  Widget build(BuildContext context) {
    final t = Tokens.of(context);
    return Semantics(
      liveRegion: true,
      container: true,
      child: Container(
        width: double.infinity,
        color: t.surface,
        padding: const EdgeInsets.symmetric(
          horizontal: Space.x4,
          vertical: Space.x2,
        ),
        child: Row(
          children: [
            PhosphorIcon(
              PhosphorIconsRegular.wifiSlash,
              size: 18,
              color: t.mutedForeground,
            ),
            const SizedBox(width: Space.x3),
            Expanded(
              child: Text(
                'You are offline.',
                style: Theme.of(context).textTheme.bodySmall
                    ?.copyWith(color: t.mutedForeground),
              ),
            ),
          ],
        ),
      ),
    );
  }
}
