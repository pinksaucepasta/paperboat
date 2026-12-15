import 'package:flutter/material.dart';
import 'package:phosphor_flutter/phosphor_flutter.dart';

import '../../core/models.dart';
import '../../state/app_models.dart';
import '../../state/errors.dart';
import '../../state/files_model.dart';
import '../../state/machines_model.dart';
import '../../theme/tokens.dart';
import '../../widgets/copy.dart';
import '../../widgets/skeleton.dart';
import '../../widgets/states.dart';
import '../../widgets/tap_row.dart';
import '../format.dart';
import 'choose_machine_sheet.dart';
import 'transfer_row.dart';

/// The Files tab: send files, running transfers, and this phone's Inbox.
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
              Padding(
                padding: const EdgeInsets.all(Space.x4),
                child: Align(
                  alignment: Alignment.centerLeft,
                  child: FilledButton.icon(
                    onPressed: () => _send(context),
                    icon: const PhosphorIcon(
                      PhosphorIconsRegular.paperPlaneTilt,
                      size: 20,
                    ),
                    label: const Text('Send files'),
                  ),
                ),
              ),
              if (files.transfers.isNotEmpty) ...[
                const _Heading('Transfers'),
                for (final tr in files.transfers)
                  TransferRow(
                    transfer: tr,
                    machineName:
                        models.machines.byId(tr.machineId)?.alias ??
                        'a machine',
                  ),
              ],
              _Heading('Inbox', trailing: files.receiving ? 'Receiving' : null),
              ..._inbox(context, files),
            ],
          ),
        );
      },
    );
  }

  List<Widget> _inbox(BuildContext context, FilesModel files) {
    final t = Tokens.of(context);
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
          return [
            Padding(
              padding: const EdgeInsets.all(Space.x6),
              child: Text(
                'This phone’s Inbox is empty',
                textAlign: TextAlign.center,
                style: Theme.of(context).textTheme.bodyMedium
                    ?.copyWith(color: t.mutedForeground),
              ),
            ),
          ];
        }
        return [for (final f in files.inbox) _InboxRow(file: f)];
    }
  }
}

class _Heading extends StatelessWidget {
  const _Heading(this.title, {this.trailing});

  final String title;
  final String? trailing;

  @override
  Widget build(BuildContext context) {
    final t = Tokens.of(context);
    final text = Theme.of(context).textTheme;
    return Container(
      width: double.infinity,
      color: t.surface,
      padding: const EdgeInsets.symmetric(
        horizontal: Space.x4,
        vertical: Space.x3,
      ),
      child: Row(
        children: [
          Semantics(header: true, child: Text(title, style: text.titleMedium)),
          const Spacer(),
          if (trailing != null)
            Text(
              trailing!,
              style: text.bodySmall?.copyWith(color: t.mutedForeground),
            ),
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
    final t = Tokens.of(context);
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
        color: t.destructive,
        alignment: Alignment.centerRight,
        padding: const EdgeInsets.only(right: Space.x4),
        child: const PhosphorIcon(
          PhosphorIconsRegular.trash,
          color: Colors.white,
        ),
      ),
      child: TapRow(
        onTap: () => _call(context, () => models.files.open(file.id)),
        child: Row(
          children: [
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
                      style: text.bodySmall?.copyWith(color: t.mutedForeground),
                    ),
                ],
              ),
            ),
            PopupMenuButton<_InboxAction>(
              tooltip: 'Actions for ${file.name}',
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
