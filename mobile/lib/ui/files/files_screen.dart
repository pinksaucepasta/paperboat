import 'dart:async';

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
import 'inbox_scope.dart';
import 'remote_inbox.dart';
import 'team_rows.dart';
import 'transfer_row.dart';

/// Picks files and asks which machine gets them: the Send files action in the app bar, where the console puts it.
Future<void> pickAndSend(BuildContext context) async {
  final models = AppScope.of(context);
  try {
    final files = await models.files.pick();
    if (files.isEmpty || !context.mounted) return;
    await chooseMachineAndSend(context, files);
  } catch (e) {
    if (context.mounted) showMessage(context, errorText(e));
  }
}

/// True once the machines are known and none can take files: Send files is off and the page says why.
bool noMachineTakesFiles(MachinesModel machines) =>
    machines.state == LoadState.ready &&
    !machines.machines.any((m) => m.filesReady);

/// The Files page, in the console's order: what waits for you, running transfers, then an Inbox
/// (this device's, or a machine's). Sending is the app bar's action.
class FilesScreen extends StatefulWidget {
  const FilesScreen({super.key});

  @override
  State<FilesScreen> createState() => _FilesScreenState();
}

class _FilesScreenState extends State<FilesScreen> {
  Timer? _poll;

  @override
  void initState() {
    super.initState();
    final files = AppScope.read(context).files;
    unawaited(files.loadShared());
    // The console reads requests and transfers every 30 s while the page is open.
    _poll = Timer.periodic(const Duration(seconds: 30), (_) {
      unawaited(files.loadShared());
      unawaited(files.refreshRemote());
    });
  }

  @override
  void dispose() {
    _poll?.cancel();
    super.dispose();
  }

  Future<void> _refresh(FilesModel files) => Future.wait([
    files.loadInbox(),
    files.loadShared(),
    files.refreshRemote(),
  ]);

  @override
  Widget build(BuildContext context) {
    final models = AppScope.of(context);
    return ListenableBuilder(
      listenable: Listenable.merge([models.files, models.machines]),
      builder: (context, _) {
        final files = models.files;
        String machineName(String id) =>
            models.machines.byId(id)?.alias ?? 'a machine';
        return RefreshIndicator(
          onRefresh: () => _refresh(files),
          child: ListView(
            physics: const AlwaysScrollableScrollPhysics(),
            children: [
              if (noMachineTakesFiles(models.machines))
                _NoMachineCard(machines: models.machines.machines),
              if (files.requests.isNotEmpty) ...[
                const SectionHeader('Waiting for you'),
                for (final r in files.requests)
                  RequestRow(key: ValueKey(r.id), request: r),
              ],
              if (files.transfers.isNotEmpty ||
                  files.serverTransfers.isNotEmpty) ...[
                const SectionHeader('Transfers'),
                for (final tr in files.transfers)
                  TransferRow(
                    transfer: tr,
                    machineName: machineName(tr.machineId),
                    download: files.isDownload(tr.id),
                  ),
                for (final t in files.serverTransfers)
                  ServerTransferRow(key: ValueKey(t.id), transfer: t),
              ],
              SectionHeader(
                'Inbox',
                trailing: files.receiving ? const _Receiving() : null,
              ),
              const ScopeButton(),
              if (files.scope == null) ...[
                if (files.receiveError != null)
                  _ReceiveError(message: files.receiveError!),
                ..._inbox(context, files),
              ] else
                RemoteInboxSection(
                  key: ValueKey(files.scope),
                  machineId: files.scope!,
                ),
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
        final shown = files.inboxMatches;
        return [
          // Search and the count appear once the list is long enough to need them (and stay while a search is typed).
          if (files.inbox.length > _searchAbove || files.inboxQuery.isNotEmpty)
            _InboxSearch(files: files, shown: shown.length),
          if (shown.isEmpty)
            const Padding(
              padding: EdgeInsets.all(Space.x6),
              child: Text(
                'No files match this search',
                textAlign: TextAlign.center,
              ),
            ),
          for (final f in shown) _InboxRow(key: ValueKey(f.id), file: f),
        ];
    }
  }
}

/// How many received files it takes before the Inbox shows its search box and count.
const _searchAbove = 8;

class _InboxSearch extends StatelessWidget {
  const _InboxSearch({required this.files, required this.shown});

  final FilesModel files;
  final int shown;

  @override
  Widget build(BuildContext context) {
    final total = files.inbox.length;
    return Padding(
      padding: const EdgeInsets.fromLTRB(
        Space.x4,
        Space.x2,
        Space.x4,
        Space.x1,
      ),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          SearchBar(
            hintText: 'Search received files',
            elevation: const WidgetStatePropertyAll(0),
            leading: const Icon(Icons.search),
            onChanged: files.searchInbox,
          ),
          Padding(
            padding: const EdgeInsets.only(top: Space.x1),
            child: Text(
              shown == total
                  ? '$total files'
                  : 'Showing $shown of $total files',
              style: Theme.of(context).textTheme.bodySmall?.copyWith(
                color: Theme.of(context).colorScheme.onSurfaceVariant,
              ),
            ),
          ),
        ],
      ),
    );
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

/// No machine can take files: why, per machine, and what to do about it.
class _NoMachineCard extends StatelessWidget {
  const _NoMachineCard({required this.machines});

  final List<Machine> machines;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    return Padding(
      padding: const EdgeInsets.all(Space.x4),
      child: ReasonCard(
        icon: Icons.error_outline,
        title: machines.isEmpty
            ? 'No machines yet'
            : 'No machine can receive files',
        fix: machines.isEmpty ? 'Add a machine first.' : null,
        action: machines.isEmpty
            ? null
            : Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  for (final m in machines)
                    Padding(
                      padding: const EdgeInsets.only(bottom: Space.x3),
                      child: MergeSemantics(
                        child: Column(
                          crossAxisAlignment: CrossAxisAlignment.start,
                          children: [
                            Text(m.alias, style: text.titleSmall),
                            Text(
                              filesReason(
                                m,
                                AppScope.of(context).workspace.current,
                              ),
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
    );
  }
}

enum _InboxAction { open, save, share, delete }

class _InboxRow extends StatelessWidget {
  const _InboxRow({super.key, required this.file});

  final InboxFile file;

  Future<void> _call(BuildContext context, Future<void> Function() call) async {
    try {
      await call();
    } catch (e) {
      if (context.mounted) showMessage(context, errorText(e));
    }
  }

  /// Copies the file to Downloads, where other apps and the Files app find it, and says what it was saved as.
  Future<void> _save(BuildContext context) async {
    final files = AppScope.of(context).files;
    try {
      final name = await files.saveToDevice(file.id);
      if (context.mounted) showMessage(context, 'Saved to Downloads as $name');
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
                  case _InboxAction.save:
                    _save(context);
                  case _InboxAction.share:
                    _call(context, () => models.files.share(file.id));
                  case _InboxAction.delete:
                    _delete(context);
                }
              },
              itemBuilder: (context) => const [
                PopupMenuItem(value: _InboxAction.open, child: Text('Open')),
                PopupMenuItem(
                  value: _InboxAction.save,
                  child: Text('Save to device'),
                ),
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
