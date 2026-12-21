import 'package:material_ui/material_ui.dart';

import '../../core/models.dart';
import '../../theme/motion.dart';
import '../../theme/space.dart';

/// The state card over the terminal's last output: Connecting, Reconnecting, closed or lost.
/// Flat 92% colour of the terminal theme, no blur.
class TerminalOverlay extends StatelessWidget {
  const TerminalOverlay({
    super.key,
    required this.phase,
    required this.online,
    required this.onReconnect,
    required this.onClose,
    required this.background,
    required this.foreground,
    this.message,
  });

  final TerminalPhase phase;
  final bool online;
  final String? message;
  final VoidCallback onReconnect;
  final VoidCallback onClose;

  /// The terminal theme's colours: the card is the terminal's own ground, not the app's.
  final Color background;
  final Color foreground;

  @override
  Widget build(BuildContext context) {
    return AnimatedSwitcher(
      duration: Motion.of(context, Motion.short4),
      child: phase == TerminalPhase.attached
          ? const SizedBox.shrink(key: ValueKey('attached'))
          : _Card(
              key: ValueKey(phase),
              phase: phase,
              online: online,
              message: message,
              onReconnect: onReconnect,
              onClose: onClose,
              background: background,
              foreground: foreground,
            ),
    );
  }
}

class _Card extends StatelessWidget {
  const _Card({
    super.key,
    required this.phase,
    required this.online,
    required this.onReconnect,
    required this.onClose,
    required this.background,
    required this.foreground,
    this.message,
  });

  final TerminalPhase phase;
  final bool online;
  final String? message;
  final VoidCallback onReconnect;
  final VoidCallback onClose;
  final Color background;
  final Color foreground;

  @override
  Widget build(BuildContext context) {
    final fg = foreground;
    final title = switch (phase) {
      TerminalPhase.connecting => 'Connecting',
      TerminalPhase.reconnecting when !online =>
        'You are offline. Reconnecting when the network is back.',
      TerminalPhase.reconnecting =>
        message == null ? 'Reconnecting' : 'Reconnecting: $message',
      TerminalPhase.closed || TerminalPhase.ended => 'Terminal closed',
      TerminalPhase.failed => 'Connection lost',
      TerminalPhase.attached => '',
    };
    final busy =
        phase == TerminalPhase.connecting ||
        phase == TerminalPhase.reconnecting;
    // A closed terminal says why when the core did ("Switched to Acme; reopen this terminal there.").
    final detail =
        phase == TerminalPhase.failed || phase == TerminalPhase.closed
        ? message
        : null;
    final button = switch (phase) {
      TerminalPhase.reconnecting => ('Reconnect now', onReconnect),
      TerminalPhase.closed ||
      TerminalPhase.failed => ('Reconnect', onReconnect),
      TerminalPhase.ended => ('Close terminal', onClose),
      _ => null,
    };
    return Container(
      color: background.withValues(alpha: 0.92),
      alignment: Alignment.center,
      padding: const EdgeInsets.all(Space.x6),
      child: Semantics(
        liveRegion: true,
        container: true,
        child: Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            if (busy) ...[
              SizedBox(
                width: 28,
                height: 28,
                child: CircularProgressIndicator(strokeWidth: 3, color: fg),
              ),
              const SizedBox(height: Space.x3),
            ],
            Text(
              title,
              textAlign: TextAlign.center,
              style: Theme.of(context).textTheme.titleMedium
                  ?.copyWith(color: fg),
            ),
            if (detail != null) ...[
              const SizedBox(height: Space.x2),
              Text(
                detail,
                textAlign: TextAlign.center,
                style: Theme.of(context).textTheme.bodySmall
                    ?.copyWith(color: fg.withValues(alpha: 0.62)),
              ),
            ],
            if (button != null) ...[
              const SizedBox(height: Space.x4),
              OutlinedButton(
                style: OutlinedButton.styleFrom(
                  foregroundColor: fg,
                  side: BorderSide(color: fg.withValues(alpha: 0.16)),
                ),
                onPressed: button.$2,
                child: Text(button.$1),
              ),
            ],
          ],
        ),
      ),
    );
  }
}
