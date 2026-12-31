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
        lastContact: j['lastContact'] is num
            ? DateTime.fromMillisecondsSinceEpoch(asInt(j['lastContact']))
            : null,
      ),
      'terminal.details' => TerminalDetailsEvent(
        asText(j['handle']) ?? '',
        TerminalDetails.fromJson(j),
      ),
      'transfer' => TransferEvent(Transfer.fromJson(j)),
      'inbox' => const InboxEvent(),
      'share' => ShareEvent([
        for (final f in asJsonList(j['files'])) LocalFile.fromJson(f),
      ]),
      'open' when j['page'] == 'files' => const OpenFilesEvent(),
      'open' when j['page'] == 'terminal' => OpenTerminalEvent(
        machineId: asText(j['machineId']) ?? '',
        sessionId: asText(j['id']) ?? '',
        name: asText(j['name']) ?? '',
        workspace: asText(j['workspace']) ?? '',
      ),
      'server' => ServerLinkEvent(asText(j['address']) ?? ''),
      'session' => SessionEvent(asText(j['message']) ?? ''),
      'update' => UpdateEvent(asText(j['message']) ?? ''),
      'reports' => ReportsEvent(
        j['allowed'] == true
            ? ReportsTo.paperboat
            : j['toServer'] == true
            ? ReportsTo.server
            : ReportsTo.nobody,
      ),
      'network' => NetworkEvent(j['online'] != false),
      'maintenance' => MaintenanceEvent(
        on: j['on'] == true,
        text: asText(j['text']) ?? '',
        expectedEnd: DateTime.tryParse(asText(j['expectedEnd']) ?? ''),
      ),
      'data.changed' => DataChangedEvent({
        if (j['kinds'] case final List<Object?> kinds)
          for (final k in kinds)
            if (k is String) k,
      }),
      'workspace' => WorkspaceEvent(
        id: asText(j['id']) ?? '',
        name: asText(j['name']) ?? '',
        message: asText(j['message']),
        error: asText(j['error']),
      ),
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
    this.lastContact,
  });
  final String handle;
  final TerminalPhase phase;
  final String? message;
  final ConnectionPath? path;

  /// While a silent link is kept: when the machine was last heard.
  final DateTime? lastContact;
}

/// What an open terminal shows now: its title, folder and program.
final class TerminalDetailsEvent extends CoreEvent {
  const TerminalDetailsEvent(this.handle, this.details);
  final String handle;
  final TerminalDetails details;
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

/// A `paperboat://server` link was opened: [address] is what it asks the app to sign in to. Nothing is changed
/// until the person has seen the address and agreed.
final class ServerLinkEvent extends CoreEvent {
  const ServerLinkEvent(this.address);
  final String address;
}

/// A "Claude needs you" notification was tapped: show that terminal.
final class OpenTerminalEvent extends CoreEvent {
  const OpenTerminalEvent({
    required this.machineId,
    required this.sessionId,
    required this.name,
    required this.workspace,
  });

  final String machineId;
  final String sessionId;
  final String name;

  /// The terminal's own: `personal` or a team.
  final String workspace;
}

/// A file notification was tapped: show the Files page.
final class OpenFilesEvent extends CoreEvent {
  const OpenFilesEvent();
}

/// The server revoked this device; go back to sign-in.
final class SessionEvent extends CoreEvent {
  const SessionEvent(this.message);
  final String message;
}

/// The server no longer accepts this app version; say so until it is updated.
final class UpdateEvent extends CoreEvent {
  const UpdateEvent(this.message);
  final String message;
}

/// Where error reports go from now on ([CoreState.reportsTo]).
final class ReportsEvent extends CoreEvent {
  const ReportsEvent(this.to);
  final ReportsTo to;
}

/// The server is under maintenance ([on]), with what the operator says about it, or it is over.
final class MaintenanceEvent extends CoreEvent {
  const MaintenanceEvent({required this.on, this.text = '', this.expectedEnd});
  final bool on;
  final String text;
  final DateTime? expectedEnd;
}

/// The workspace in use changed (a switch finished, or the saved one was gone); everything the app shows is another's.
final class WorkspaceEvent extends CoreEvent {
  const WorkspaceEvent({
    required this.id,
    required this.name,
    this.message,
    this.error,
  });
  final String id;
  final String name;

  /// Why it changed, when the user did not ask: "Your saved workspace is no longer available; showing Personal".
  final String? message;

  /// Why the new workspace's machines could not be loaded; the switch stands with empty lists.
  final String? error;
}

final class NetworkEvent extends CoreEvent {
  const NetworkEvent(this.online);
  final bool online;
}

/// The server says some of the account's data moved: [kinds] names it ('machines', 'terminals',
/// 'tunnels'); the app reads those again.
final class DataChangedEvent extends CoreEvent {
  const DataChangedEvent(this.kinds);
  final Set<String> kinds;
}
