import 'package:material_ui/material_ui.dart';

import '../../core/models.dart';
import '../../state/app_models.dart';
import '../../state/errors.dart';
import '../../state/files_model.dart';
import '../../state/machines_model.dart';
import '../../theme/space.dart';
import '../../widgets/copy.dart';
import '../../widgets/reason_card.dart';
import '../../widgets/section_header.dart';
import '../../widgets/skeleton.dart';
import '../../widgets/states.dart';
import '../../widgets/tap_row.dart';
import '../format.dart';
import 'choose_machine_sheet.dart';
import 'file_icon.dart';
import 'transfer_row.dart';

/// The Files tab: send files, running transfers, and this device's Inbox.
class FilesScreen extends StatelessWidget {
  const FilesScreen({super.key});

  Future<void> _send(BuildContext context) async {
    final models = AppScope.of(context);
    try {
      final files = await models.files.pick();
      if (files.isEmpty || !context.mounted) return;
      await chooseMachineAndSend(context, files);
    } catch (e) {
      if (context.mounted) showMessage(context, errorText(e));
    }
  }

  @override
  Widget build(BuildContext context) {
    final models = AppScope.of(context);
    return ListenableBuilder(
      listenable: Listenable.merge([models.files, models.machines]),
      builder: (context, _) {
        final files = models.files;
        return RefreshIndicator(
          onRefresh: files.loadInbox,
          child: ListView(
            physics: const AlwaysScrollableScrollPhysics(),
            children: [
              _SendCard(onSend: () => _send(context)),
              if (files.transfers.isNotEmpty) ...[
                const SectionHeader('Transfers'),
                for (final tr in files.transfers)
                  TransferRow(
                    transfer: tr,
                    machineName:
                        models.machines.byId(tr.machineId)?.alias ??
                        'a machine',
                  ),
              ],
              SectionHeader(
                'Inbox',
                trailing: files.receiving ? const _Receiving() : null,
              ),
              if (files.receiveError != null)
                _ReceiveError(message: files.receiveError!),
              ..._inbox(context, files),
            ],
          ),
        );
      },
    );
  }

  List<Widget> _inbox(BuildContext context, FilesModel files) {
    switch (files.inboxState) {
      case LoadState.loading:
        return [
          for (var i = 0; i < 3; i++)
            const TapRow(
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Skeleton(width: 160, height: 16),
                  SizedBox(height: Space.x2),
                  Skeleton(width: 100, height: 13),
                ],
              ),
            ),
        ];
      case LoadState.failed:
        return [
          SizedBox(
            height: 200,
            child: LoadError(
              what: 'the Inbox',
              message: files.inboxError,
              onRetry: files.loadInbox,
            ),
          ),
        ];
      case LoadState.ready:
        if (files.inbox.isEmpty) {
          return [const _EmptyInbox()];
        }
        return [for (final f in files.inbox) _InboxRow(file: f)];
    }
  }
}

/// Receiving files failed: what the core says (the path and the support reference), copyable to send to support.
class _ReceiveError extends StatelessWidget {
  const _ReceiveError({required this.message});

  final String message;

  @override
  Widget build(BuildContext context) {
    return Padding(
      padding: const EdgeInsets.fromLTRB(
        Space.x4,
        Space.x2,
        Space.x4,
        Space.x2,
      ),
      child: Semantics(
        liveRegion: true,
        child: ReasonCard(
          icon: Icons.error_outline,
          title: 'Receiving files failed',
          fix: message,
          tone: ReasonTone.error,
          action: TextButton.icon(
            onPressed: () => copyText(context, message, 'error details'),
            icon: const Icon(Icons.content_copy),
            label: const Text('Copy details'),
          ),
        ),
      ),
    );
  }
}

class _EmptyInbox extends StatelessWidget {
  const _EmptyInbox();

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    return Padding(
      padding: const EdgeInsets.all(Space.x6),
      child: Column(
        children: [
          Icon(Icons.inbox_outlined, size: 32, color: cs.onSurfaceVariant),
          const SizedBox(height: Space.x3),
          Text(
            'This device’s Inbox is empty',
            style: text.titleMedium,
            textAlign: TextAlign.center,
          ),
          const SizedBox(height: Space.x1),
          Text(
            'Files a machine sends to this device arrive here.',
            style: text.bodyMedium?.copyWith(color: cs.onSurfaceVariant),
            textAlign: TextAlign.center,
          ),
        ],
      ),
    );
  }
}

/// "Receiving": a file is arriving from a machine.
class _Receiving extends StatelessWidget {
  const _Receiving();

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    return Semantics(
      liveRegion: true,
      child: Row(
        mainAxisSize: MainAxisSize.min,
        children: [
          const SizedBox(
            width: 14,
            height: 14,
            child: CircularProgressIndicator(strokeWidth: 2),
          ),
          const SizedBox(width: Space.x2),
          Text(
            'Receiving',
            style: Theme.of(context).textTheme.bodySmall
                ?.copyWith(color: cs.onSurfaceVariant),
          ),
        ],
      ),
    );
  }
}

/// The way in: Send files, or, when no machine can take them, why and what to do about each.
class _SendCard extends StatelessWidget {
  const _SendCard({required this.onSend});

  final VoidCallback onSend;

  @override
  Widget build(BuildContext context) {
    final machines = AppScope.of(context).machines;
    final loaded = machines.state == LoadState.ready;
    final list = machines.machines;
    final anyReady = list.any((m) => m.filesReady);
    final blocked = loaded && !anyReady;
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    return Padding(
      padding: const EdgeInsets.all(Space.x4),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          SizedBox(
            width: double.infinity,
            child: FilledButton.icon(
              onPressed: blocked ? null : onSend,
              icon: const Icon(Icons.send, size: 20),
              label: const Text('Send files'),
            ),
          ),
          if (blocked) ...[
            const SizedBox(height: Space.x3),
            ReasonCard(
              icon: Icons.error_outline,
              title: list.isEmpty
                  ? 'No machines yet'
                  : 'No machine can receive files',
              fix: list.isEmpty ? 'Add a machine first.' : null,
              action: list.isEmpty
                  ? null
                  : Column(
                      crossAxisAlignment: CrossAxisAlignment.start,
                      children: [
                        for (final m in list)
                          Padding(
                            padding: const EdgeInsets.only(bottom: Space.x3),
                            child: MergeSemantics(
                              child: Column(
                                crossAxisAlignment: CrossAxisAlignment.start,
                                children: [
                                  Text(m.alias, style: text.titleSmall),
                                  Text(
                                    filesReason(m),
                                    style: text.bodyMedium?.copyWith(
                                      color: cs.onSurfaceVariant,
                                    ),
                                  ),
                                ],
                              ),
                            ),
                          ),
                      ],
                    ),
            ),
          ],
        ],
      ),
    );
  }
}

enum _InboxAction { open, share, delete }

class _InboxRow extends StatelessWidget {
  const _InboxRow({required this.file});

  final InboxFile file;

  Future<void> _call(BuildContext context, Future<void> Function() call) async {
    try {
      await call();
    } catch (e) {
      if (context.mounted) showMessage(context, errorText(e));
    }
  }

  /// Hides the file now and deletes it for good when the Undo message goes away.
  void _delete(BuildContext context) {
    final files = AppScope.of(context).files;
    final messenger = ScaffoldMessenger.of(context)..removeCurrentSnackBar();
    files.hide(file.id);
    messenger
        .showSnackBar(
          SnackBar(
            content: Text('Deleted ${file.name}'),
            persist: false,
            action: SnackBarAction(
              label: 'Undo',
              onPressed: () => files.unhide(file.id),
            ),
          ),
        )
        .closed
        .then((reason) async {
          if (reason == SnackBarClosedReason.action) return;
          try {
            await files.commitDelete(file.id);
          } catch (e) {
            messenger.showSnackBar(SnackBar(content: Text(errorText(e))));
          }
        });
  }

  @override
  Widget build(BuildContext context) {
    final models = AppScope.of(context);
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    final received = file.receivedAt;
    final details = [
      if (formatBytes(file.size).isNotEmpty) formatBytes(file.size),
      if (received != null) relativeTime(received, DateTime.now()),
      if (file.fromMachine != null) 'from ${file.fromMachine}',
    ].join(' · ');
    return Dismissible(
      key: ValueKey(file.id),
      direction: DismissDirection.endToStart,
      onDismissed: (_) => _delete(context),
      background: Container(
        color: cs.error,
        alignment: Alignment.centerRight,
        padding: const EdgeInsets.only(right: Space.x4),
        child: Icon(Icons.delete_outline, color: cs.onError),
      ),
      child: TapRow(
        onTap: () => _call(context, () => models.files.open(file.id)),
        child: Row(
          children: [
            FileTile(name: file.name),
            const SizedBox(width: Space.x3),
            Expanded(
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Text(
                    file.name,
                    maxLines: 1,
                    overflow: TextOverflow.ellipsis,
                    style: text.titleMedium,
                  ),
                  if (details.isNotEmpty)
                    Text(
                      details,
                      style: text.bodySmall?.copyWith(
                        color: cs.onSurfaceVariant,
                      ),
                    ),
                ],
              ),
            ),
            PopupMenuButton<_InboxAction>(
              tooltip: 'Actions for ${file.name}',
              icon: const Icon(Icons.more_vert),
              onSelected: (a) {
                switch (a) {
                  case _InboxAction.open:
                    _call(context, () => models.files.open(file.id));
                  case _InboxAction.share:
                    _call(context, () => models.files.share(file.id));
                  case _InboxAction.delete:
                    _delete(context);
                }
              },
              itemBuilder: (context) => const [
                PopupMenuItem(value: _InboxAction.open, child: Text('Open')),
                PopupMenuItem(value: _InboxAction.share, child: Text('Share')),
                PopupMenuItem(
                  value: _InboxAction.delete,
                  child: Text('Delete'),
                ),
              ],
            ),
          ],
        ),
      ),
    );
  }
}
