import 'package:material_ui/material_ui.dart';

import '../../core/models.dart';
import '../../theme/motion.dart';
import '../../theme/space.dart';

/// What a terminal that is not attached says. While it connects there is nothing else to see, so it has the whole view;
/// later (reconnecting, closed, lost) it is a bar at the bottom, and the last output stays readable above it. An attached
/// one has the bar only while the core says something about it (keys that were not sent).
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

  /// The terminal theme's colors: the card is the terminal's own ground, not the app's.
  final Color background;
  final Color foreground;

  @override
  Widget build(BuildContext context) {
    return AnimatedSwitcher(
      duration: Motion.of(context, Motion.short4),
      child: phase == TerminalPhase.attached && message == null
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
      TerminalPhase.attached => message ?? '',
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
      TerminalPhase.ended => ('Close tab', onClose),
      _ => null,
    };
    final spinner = SizedBox.square(
      dimension: 24,
      child: CircularProgressIndicator(strokeWidth: 3, color: fg),
    );
    final text = Theme.of(context).textTheme;
    if (phase == TerminalPhase.connecting) {
      return Container(
        color: background,
        alignment: Alignment.center,
        padding: const EdgeInsets.all(Space.x6),
        child: Semantics(
          liveRegion: true,
          container: true,
          child: Column(
            mainAxisSize: MainAxisSize.min,
            children: [
              spinner,
              const SizedBox(height: Space.x3),
              Text(title, style: text.titleMedium?.copyWith(color: fg)),
            ],
          ),
        ),
      );
    }
    return Align(
      alignment: Alignment.bottomCenter,
      child: Semantics(
        liveRegion: true,
        container: true,
        child: Container(
          decoration: BoxDecoration(
            color: background,
            border: Border(top: BorderSide(color: fg.withValues(alpha: 0.16))),
          ),
          padding: const EdgeInsets.symmetric(
            horizontal: Space.x4,
            vertical: Space.x3,
          ),
          child: Row(
            children: [
              if (busy) ...[spinner, const SizedBox(width: Space.x3)],
              Expanded(
                child: Column(
                  mainAxisSize: MainAxisSize.min,
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    Text(title, style: text.titleSmall?.copyWith(color: fg)),
                    if (detail != null)
                      Text(
                        detail,
                        style: text.bodySmall?.copyWith(
                          color: fg.withValues(alpha: 0.72),
                        ),
                      ),
                  ],
                ),
              ),
              if (button != null) ...[
                const SizedBox(width: Space.x3),
                OutlinedButton(
                  style: OutlinedButton.styleFrom(
                    foregroundColor: fg,
                    side: BorderSide(color: fg.withValues(alpha: 0.4)),
                  ),
                  onPressed: button.$2,
                  child: Text(button.$1),
                ),
              ],
            ],
          ),
        ),
      ),
    );
  }
}
