import 'package:material_ui/material_ui.dart';

import '../../core/files_models.dart';
import '../../state/app_models.dart';
import '../../state/errors.dart';
import '../../theme/space.dart';
import '../../widgets/status_dot.dart';
import '../../widgets/copy.dart';
import '../format.dart';
import 'file_icon.dart';

/// A file another machine wants to send to one of yours: what, from where to where, Approve or Decline.
class RequestRow extends StatefulWidget {
  const RequestRow({super.key, required this.request});

  final FileRequest request;

  @override
  State<RequestRow> createState() => _RequestRowState();
}

class _RequestRowState extends State<RequestRow> {
  bool _busy = false;

  Future<void> _decide(bool approve) async {
    final r = widget.request;
    final files = AppScope.of(context).files;
    setState(() => _busy = true);
    try {
      await files.decide(r, approve: approve);
      if (mounted) {
        showMessage(
          context,
          approve
              ? 'Approved; it arrives in ${r.destinationName}’s Inbox'
              : 'Declined',
        );
      }
    } catch (e) {
      if (mounted) showMessage(context, errorText(e));
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    final r = widget.request;
    final expires = r.expiresAt;
    final details = [
      'From ${r.sourceName} to ${r.destinationName}',
      if (formatBytes(r.totalBytes).isNotEmpty) formatBytes(r.totalBytes),
      if (expires != null) 'expires ${untilText(expires, DateTime.now())}',
    ].join(' · ');
    return Padding(
      padding: const EdgeInsets.fromLTRB(
        Space.x4,
        Space.x2,
        Space.x4,
        Space.x2,
      ),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Row(
            children: [
              FileTile(name: r.files.isEmpty ? '' : r.files.first.name),
              const SizedBox(width: Space.x3),
              Expanded(
                child: MergeSemantics(
                  child: Column(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    children: [
                      Text(
                        r.title,
                        maxLines: 1,
                        overflow: TextOverflow.ellipsis,
                        style: text.titleMedium,
                      ),
                      Text(
                        details,
                        style: text.bodySmall?.copyWith(
                          color: cs.onSurfaceVariant,
                        ),
                      ),
                    ],
                  ),
                ),
              ),
            ],
          ),
          if (r.stored)
            Padding(
              padding: const EdgeInsets.only(top: Space.x1),
              child: Text(
                'Encrypted until it arrives.',
                style: text.bodySmall?.copyWith(color: cs.onSurfaceVariant),
              ),
            ),
          Align(
            alignment: Alignment.centerRight,
            child: Wrap(
              spacing: Space.x2,
              children: [
                TextButton(
                  onPressed: _busy ? null : () => _decide(false),
                  child: const Text('Decline'),
                ),
                FilledButton(
                  onPressed: _busy ? null : () => _decide(true),
                  child: const Text('Approve'),
                ),
              ],
            ),
          ),
        ],
      ),
    );
  }
}

/// A team's request to sync its config to one of the person's own machines: Decline or Accept.
class ConfigRequestRow extends StatefulWidget {
  const ConfigRequestRow({super.key, required this.request});

  final ConfigTeamSyncRequest request;

  @override
  State<ConfigRequestRow> createState() => _ConfigRequestRowState();
}

class _ConfigRequestRowState extends State<ConfigRequestRow> {
  bool _busy = false;

  Future<void> _answer(bool accept) async {
    final r = widget.request;
    final files = AppScope.of(context).files;
    setState(() => _busy = true);
    try {
      await files.answerConfigRequest(r, accept: accept);
      if (mounted) {
        showMessage(context, accept ? 'Accepted' : 'Declined');
      }
    } catch (e) {
      if (mounted) showMessage(context, errorText(e));
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    final r = widget.request;
    return Padding(
      padding: const EdgeInsets.fromLTRB(
        Space.x4,
        Space.x2,
        Space.x4,
        Space.x2,
      ),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Row(
            children: [
              ExcludeSemantics(
                child: CircleAvatar(
                  backgroundColor: cs.secondaryContainer,
                  foregroundColor: cs.onSecondaryContainer,
                  child: const Icon(Icons.sync),
                ),
              ),
              const SizedBox(width: Space.x3),
              Expanded(
                child: MergeSemantics(
                  child: Column(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    children: [
                      Text(
                        'Your team wants to sync its config here',
                        maxLines: 1,
                        overflow: TextOverflow.ellipsis,
                        style: text.titleMedium,
                      ),
                      Text(
                        r.details,
                        maxLines: 1,
                        overflow: TextOverflow.ellipsis,
                        style: text.bodySmall?.copyWith(
                          color: cs.onSurfaceVariant,
                        ),
                      ),
                    ],
                  ),
                ),
              ),
            ],
          ),
          Align(
            alignment: Alignment.centerRight,
            child: Wrap(
              spacing: Space.x2,
              children: [
                TextButton(
                  onPressed: _busy ? null : () => _answer(false),
                  child: const Text('Decline'),
                ),
                FilledButton(
                  onPressed: _busy ? null : () => _answer(true),
                  child: const Text('Accept'),
                ),
              ],
            ),
          ),
        ],
      ),
    );
  }
}

String _pauseText(ServerTransfer t) {
  // A removed machine has no name (console lib/files.ts waitingText).
  final holder = t.holderName.isEmpty ? 'a machine' : t.holderName;
  return switch (t.pauseReason) {
    'destination_offline' =>
      '${t.destinationName} is offline. It continues when it is back.',
    'waiting_uploading' =>
      'Not sent completely to $holder. If it isn’t still sending, send it again.',
    'waiting_approval' =>
      'Waiting until the owner of ${t.destinationName} accepts.',
    'waiting_holder_offline' =>
      '$holder keeps the files and is offline. They arrive when both machines are on.',
    'waiting_holder_signed_out' =>
      'Nobody allowed to send to ${t.destinationName} is signed in on $holder. Run pb login there.',
    'waiting_destination_offline' =>
      'Waiting on $holder for ${t.destinationName}. $holder must be on when ${t.destinationName} comes back.',
    'waiting_destination_starting' =>
      'Waiting on $holder until Paperboat has started on ${t.destinationName}.',
    'waiting_app' => 'Sending to ${t.destinationName}',
    'waiting_app_overdue' => 'Waiting for ${t.destinationName}',
    'waiting_app_holder_offline' => 'Waiting for $holder to come online',
    'waiting_delivering' => 'On its way from $holder.',
    'waiting_storage' => 'Waiting in storage for ${t.destinationName}.',
    'no_eligible_path' => 'These machines can’t connect directly and you have no relay. Connect them to the same network or add a relay.',
    _ => 'Paused',
  };
}

/// A transfer between machines that the server tracks: progress, or why it is paused or failed.
class ServerTransferRow extends StatefulWidget {
  const ServerTransferRow({super.key, required this.transfer});

  final ServerTransfer transfer;

  @override
  State<ServerTransferRow> createState() => _ServerTransferRowState();
}

class _ServerTransferRowState extends State<ServerTransferRow> {
  bool _busy = false;

  Future<void> _cancel() async {
    final t = widget.transfer;
    final files = AppScope.of(context).files;
    setState(() => _busy = true);
    try {
      await files.cancelSend(t);
      if (mounted) {
        showMessage(
          context,
          'Canceled. ${t.destinationName} doesn’t get the files.',
        );
      }
    } catch (e) {
      if (mounted) showMessage(context, errorText(e));
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    final t = widget.transfer;
    final sizes = t.totalBytes >= 0
        ? '${formatBytes(t.committedBytes)} of ${formatBytes(t.totalBytes)}'
        : formatBytes(t.committedBytes);
    final state = switch (t.state) {
      ServerTransferState.sending => 'Sending',
      ServerTransferState.paused => _pauseText(t),
      ServerTransferState.failed =>
        'Failed. Send the file again from ${t.sourceName}.',
    };
    // The dot says these two in full; a longer state says why.
    final plain = state == 'Sending' || state == 'Paused';
    return Container(
      constraints: const BoxConstraints(minHeight: 56),
      padding: const EdgeInsets.symmetric(
        horizontal: Space.x4,
        vertical: Space.x2,
      ),
      child: Row(
        children: [
          FileTile(name: t.files.isEmpty ? '' : t.files.first.name),
          const SizedBox(width: Space.x3),
          Expanded(
            child: MergeSemantics(
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  DotName(
                    t.title,
                    state: state,
                    // Files on their way to a phone are not a problem.
                    on:
                        t.state == ServerTransferState.sending ||
                        t.pauseReason == 'waiting_app',
                    color: t.state == ServerTransferState.failed
                        ? cs.error
                        : t.pauseReason == 'waiting_app'
                        ? null
                        : !plain && t.state == ServerTransferState.paused
                        ? cs.warning
                        : null,
                  ),
                  Text(
                    'To ${t.destinationName} · $sizes',
                    style: text.bodySmall?.copyWith(color: cs.onSurfaceVariant),
                  ),
                  if (!plain)
                    Text(
                      state,
                      style: text.bodySmall?.copyWith(
                        color: t.state == ServerTransferState.failed
                            ? cs.error
                            : cs.onSurfaceVariant,
                      ),
                    ),
                  if (t.state == ServerTransferState.sending) ...[
                    const SizedBox(height: Space.x2),
                    LinearProgressIndicator(value: t.progress),
                  ],
                ],
              ),
            ),
          ),
          if (t.canCancel)
            TextButton(
              onPressed: _busy ? null : _cancel,
              child: const Text('Cancel'),
            ),
        ],
      ),
    );
  }
}
