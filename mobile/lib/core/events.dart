import 'models.dart';

/// One message of the `paperboat/events` stream (CONTRACT.md §1).
sealed class CoreEvent {
  const CoreEvent();

  /// Null for a message with an unknown `type`; the core may grow new ones.
  static CoreEvent? parse(Object? raw) {
    final j = asJson(raw);
    return switch (j['type']) {
      'vpn' => VpnEvent(VpnState.fromJson(j)),
      'terminal' => TerminalEvent(
        handle: asText(j['handle']) ?? '',
        phase: parseTerminalPhase(j['state']),
        message: asText(j['message']),
        path: ConnectionPath.parse(j['path']),
      ),
      'transfer' => TransferEvent(Transfer.fromJson(j)),
      'inbox' => const InboxEvent(),
      'share' => ShareEvent([
        for (final f in asJsonList(j['files'])) LocalFile.fromJson(f),
      ]),
      'session' => SessionEvent(asText(j['message']) ?? ''),
      'network' => NetworkEvent(j['online'] != false),
      _ => null,
    };
  }
}

final class VpnEvent extends CoreEvent {
  const VpnEvent(this.state);
  final VpnState state;
}

final class TerminalEvent extends CoreEvent {
  const TerminalEvent({
    required this.handle,
    required this.phase,
    this.message,
    this.path,
  });
  final String handle;
  final TerminalPhase phase;
  final String? message;
  final ConnectionPath? path;
}

final class TransferEvent extends CoreEvent {
  const TransferEvent(this.transfer);
  final Transfer transfer;
}

/// The inbox changed; reload it.
final class InboxEvent extends CoreEvent {
  const InboxEvent();
}

/// Files shared into the running app from another app.
final class ShareEvent extends CoreEvent {
  const ShareEvent(this.files);
  final List<LocalFile> files;
}

/// The server revoked this device; go back to sign-in.
final class SessionEvent extends CoreEvent {
  const SessionEvent(this.message);
  final String message;
}

final class NetworkEvent extends CoreEvent {
  const NetworkEvent(this.online);
  final bool online;
}
