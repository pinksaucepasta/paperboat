import 'dart:async';

import 'package:material_ui/material_ui.dart';

import '../../core/files_models.dart';
import '../../core/models.dart';
import '../../state/app_models.dart';
import '../../state/errors.dart';
import '../../state/files_model.dart';
import '../../state/machines_model.dart';
import '../../theme/space.dart';
import '../../widgets/async_content.dart';
import '../../widgets/copy.dart';
import '../../widgets/drawer_swipe.dart';
import '../../widgets/reason_card.dart';
import '../../widgets/row_skeletons.dart';
import '../../widgets/search_field.dart';
import '../../widgets/section_header.dart';
import '../../widgets/shown.dart';
import '../../widgets/states.dart';
import '../format.dart';
import '../machine_actions.dart';
import 'choose_machine_sheet.dart';
import 'inbox_rows.dart';
import 'pick_sheet.dart';
import 'remote_inbox.dart';
import 'team_rows.dart';
import 'transfer_row.dart';

/// The Send files button: to the machine whose Inbox shows, else picks files and asks which device gets them.
Future<void> sendFromFiles(BuildContext context) async {
  final models = AppScope.of(context);
  final shown = models.machines.byId(models.files.scope ?? '');
  if (shown != null && shown.filesReady) {
    await sendFilesTo(context, shown);
    return;
  }
  try {
    final files = await pickFiles(context);
    if (files.isEmpty || !context.mounted) return;
    await chooseMachineAndSend(context, files);
  } catch (e) {
    if (context.mounted) showMessage(context, errorText(e));
  }
}

/// Share files: held by the machine whose Inbox shows, else by the one the person chooses.
Future<void> shareFromFiles(BuildContext context) {
  final models = AppScope.of(context);
  final shown = models.machines.byId(models.files.scope ?? '');
  return shareNew(context, machine: shown?.canShare == true ? shown : null);
}

/// True once the machines are known and none can take files: Send files is off and the page says why.
bool noMachineTakesFiles(MachinesModel machines) =>
    machines.state == LoadState.ready &&
    !machines.machines.any((m) => m.filesReady);

/// The Files page, in the console's order: what waits for you, running transfers, then an Inbox
/// (this device's, or a machine's). Sending is the page's floating button.
class FilesScreen extends StatefulWidget {
  const FilesScreen({super.key});

  @override
  State<FilesScreen> createState() => _FilesScreenState();
}

class _FilesScreenState extends State<FilesScreen> with Shown {
  late final FilesModel _files = AppScope.read(context).files;

  @override
  void initState() {
    super.initState();
    _files.addListener(_seen);
  }

  @override
  void dispose() {
    _files.removeListener(_seen);
    super.dispose();
  }

  /// What is on this page while the person looks at it is not new any more.
  void _seen() {
    if (shown) _files.markSeen();
  }

  @override
  void onShown() {
    unawaited(_files.loadShared());
    // Not while the tree is being built: the drawer's count listens.
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (mounted) _seen();
    });
  }

  Future<void> _refresh(FilesModel files) => Future.wait([
    files.loadInbox(),
    files.loadShared(),
    files.refreshRemote(),
  ]);

  @override
  Widget build(BuildContext context) {
    final models = AppScope.of(context);
    // Events are not enough for an open page: none says how far a transfer between two machines is or what lands in a
    // machine's Inbox, and a teammate's request wakes none.
    return PollWhileShown(
      onTick: () => unawaited(_refresh(_files)),
      child: ListenableBuilder(
        listenable: Listenable.merge([models.files, models.machines]),
        builder: (context, _) {
          final files = models.files;
          String machineName(String id) =>
              models.machines.byId(id)?.alias ?? 'a machine';
          // Back ends a selection before it leaves the page.
          return PopScope(
            canPop:
                files.scope != null ||
                files.picked.isEmpty ||
                !Visibility.of(context),
            onPopInvokedWithResult: (didPop, _) {
              if (!didPop) files.clearPicked();
            },
            child: RefreshIndicator(
              onRefresh: () => _refresh(files),
              child: CustomScrollView(
                physics: const AlwaysScrollableScrollPhysics(),
                slivers: [
                  SliverList.list(
                    children: [
                      if (noMachineTakesFiles(models.machines))
                        _NoMachineCard(machines: models.machines.machines),
                      if (files.requests.isNotEmpty ||
                          files.configRequests.isNotEmpty) ...[
                        const SectionHeader('Waiting for you'),
                        for (final r in files.requests)
                          RequestRow(key: ValueKey(r.id), request: r),
                        for (final r in files.configRequests)
                          ConfigRequestRow(
                            key: ValueKey(
                              'config:${r.machineId}:${r.repositoryId}',
                            ),
                            request: r,
                          ),
                      ],
                      if (files.transfers.isNotEmpty ||
                          files.serverTransfers.isNotEmpty) ...[
                        TransfersHeader(files: files),
                        for (final tr in files.transfers)
                          TransferRow(
                            transfer: tr,
                            deviceName: tr.phoneId == null
                                ? machineName(tr.machineId)
                                : files.phoneName(tr.phoneId!),
                            download: files.isDownload(tr.id),
                          ),
                        for (final t in files.serverTransfers)
                          ServerTransferRow(key: ValueKey(t.id), transfer: t),
                      ],
                      SectionHeader(
                        'Inbox',
                        trailing: _Scope(
                          name: files.scope == null
                              ? 'This phone'
                              : machineName(files.scope!),
                        ),
                      ),
                      if (files.receiving && files.scope == null)
                        const _Receiving(),
                      if (files.scope == null) ...[
                        if (files.receiveError != null)
                          _ReceiveError(message: files.receiveError!),
                        if (files.unsaved case final unsaved?)
                          _Unsaved(files: files, unsaved: unsaved),
                        ..._inbox(context, files),
                      ],
                    ],
                  ),
                  if (files.scope != null)
                    ListingSection(
                      key: ValueKey(files.scope),
                      machineId: files.scope!,
                    ),
                  SliverPadding(
                    padding: Space.list(context, bottom: Space.fab),
                  ),
                ],
              ),
            ),
          );
        },
      ),
    );
  }

  List<Widget> _inbox(BuildContext context, FilesModel files) {
    switch (files.inboxState) {
      case LoadState.loading:
        return const [DelayedSkeleton(child: TwoLineListSkeleton(rows: 3))];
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
        final picked = [
          for (final f in files.inbox)
            if (files.picked.contains(f.id)) f,
        ];
        return [
          if (picked.isNotEmpty)
            _pickedBar(context, files, picked)
          // Search and the count appear once the list is long enough to need them (and stay while a search is typed).
          else if (files.inbox.length > _searchAbove ||
              files.inboxQuery.isNotEmpty)
            _InboxSearch(files: files, shown: shown.length),
          if (shown.isEmpty)
            Padding(
              padding: const EdgeInsets.all(Space.x6),
              child: Text(
                'No files match “${files.inboxQuery}”',
                textAlign: TextAlign.center,
              ),
            ),
          for (final f in shown)
            _InboxRow(
              key: ValueKey(f.id),
              file: f,
              selecting: picked.isNotEmpty,
              selected: files.picked.contains(f.id),
            ),
        ];
    }
  }

  Widget _pickedBar(
    BuildContext context,
    FilesModel files,
    List<InboxFile> picked,
  ) {
    final listed = [for (final f in picked) RemoteFile.received(f)];
    return SelectionBar(
      count: picked.length,
      onClear: files.clearPicked,
      shareIcon: Icons.share_outlined,
      tooMany: 'At most $maxTogether are shared at once',
      onShare: () => shareReceived(context, listed),
      onShareLink: () => shareReceivedLink(context, listed),
      onSend: () => sendReceived(context, listed),
      onDelete: () => _deleteReceived(context, picked),
    );
  }
}

/// How many received files it takes before the Inbox shows its search box and count.
const _searchAbove = 8;

class _InboxSearch extends StatelessWidget {
  const _InboxSearch({required this.files, required this.shown});

  final FilesModel files;
  final int shown;

  @override
  Widget build(BuildContext context) => Column(
    crossAxisAlignment: CrossAxisAlignment.start,
    children: [
      SearchField(
        hint: 'Search files',
        initial: files.inboxQuery,
        onChanged: files.searchInbox,
      ),
      Padding(
        padding: const EdgeInsets.symmetric(horizontal: Space.x4),
        child: Text(
          shownOf(shown, files.inbox.length, 'files'),
          style: Theme.of(context).textTheme.bodySmall
              ?.copyWith(color: Theme.of(context).colorScheme.onSurfaceVariant),
        ),
      ),
    ],
  );
}

/// Whose Inbox shows, and the way to another one.
class _Scope extends StatelessWidget {
  const _Scope({required this.name});

  final String name;

  @override
  Widget build(BuildContext context) => ConstrainedBox(
    constraints: BoxConstraints(
      maxWidth: MediaQuery.sizeOf(context).width * 0.6,
    ),
    child: Tooltip(
      message: 'Show another Inbox',
      child: TextButton.icon(
        onPressed: () => chooseInbox(context),
        iconAlignment: IconAlignment.end,
        icon: const Icon(Icons.arrow_drop_down),
        label: Text(name, maxLines: 1, overflow: TextOverflow.ellipsis),
      ),
    ),
  );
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

/// Received files that could not be saved to the phone's folder: they are kept in the app, and one tap fixes it.
class _Unsaved extends StatelessWidget {
  const _Unsaved({required this.files, required this.unsaved});

  final FilesModel files;
  final Unsaved unsaved;

  Future<void> _fix(BuildContext context) async {
    try {
      await files.saveWaiting(unsaved);
    } catch (e) {
      if (context.mounted) showMessage(context, errorText(e));
    }
  }

  @override
  Widget build(BuildContext context) {
    return Padding(
      padding: const EdgeInsets.symmetric(
        horizontal: Space.x4,
        vertical: Space.x2,
      ),
      child: Semantics(
        liveRegion: true,
        child: ReasonCard(
          icon: Icons.folder_off_outlined,
          title: unsaved.count == 1
              ? '1 file is only in Paperboat'
              : '${unsaved.count} files are only in Paperboat',
          fix: unsaved.message,
          tone: ReasonTone.error,
          action: TextButton(
            onPressed: () => _fix(context),
            child: Text(switch (unsaved.fix) {
              'folder' => 'Choose folder',
              'storage' => 'Allow',
              _ => 'Try again',
            }),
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
            'This phone’s Inbox is empty',
            style: text.titleMedium,
            textAlign: TextAlign.center,
          ),
          const SizedBox(height: Space.x1),
          Text(
            'Files sent to this phone from your other machines arrive here.',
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
      child: Padding(
        padding: const EdgeInsets.symmetric(
          horizontal: Space.x4,
          vertical: Space.x2,
        ),
        child: Row(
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
      ),
    );
  }
}

/// How many machines the card names; the picker has them all.
const _namedAtMost = 3;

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
                  for (final m in machines.take(_namedAtMost))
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
                  if (machines.length > _namedAtMost)
                    Text(
                      'and ${countOf(machines.length - _namedAtMost, 'more machines')}',
                      style: text.bodyMedium?.copyWith(
                        color: cs.onSurfaceVariant,
                      ),
                    ),
                ],
              ),
      ),
    );
  }
}

/// Hides the files now and deletes them for good when the Undo message goes away.
void _deleteReceived(BuildContext context, List<InboxFile> gone) {
  final files = AppScope.read(context).files;
  final messenger = ScaffoldMessenger.of(context)..removeCurrentSnackBar();
  for (final f in gone) {
    files.hide(f.id);
  }
  final first = gone.first;
  final what = gone.length > 1
      ? namesOf([for (final f in gone) RemoteFile.received(f)])
      : first.folder == null
      ? first.name
      : '${first.name} from ${first.folder}';
  messenger
      .showSnackBar(
        SnackBar(
          content: Text('Deleted $what'),
          persist: false,
          action: SnackBarAction(
            label: 'Undo',
            onPressed: () {
              for (final f in gone) {
                files.unhide(f.id);
              }
            },
          ),
        ),
      )
      .closed
      .then((reason) async {
        if (reason == SnackBarClosedReason.action) return;
        for (final f in gone) {
          try {
            await files.commitDelete(f.id);
          } catch (e) {
            messenger.showSnackBar(SnackBar(content: Text(errorText(e))));
          }
        }
      });
}

class _InboxRow extends StatelessWidget {
  const _InboxRow({
    super.key,
    required this.file,
    required this.selecting,
    required this.selected,
  });

  final InboxFile file;
  final bool selecting;
  final bool selected;

  @override
  Widget build(BuildContext context) {
    final files = AppScope.of(context).files;
    final cs = Theme.of(context).colorScheme;
    final listed = RemoteFile.received(file);
    Future<void> open() async {
      if (!file.isFolder) {
        return runReceived(context, () => files.open(file.id));
      }
      await openFolder(context, null, listed);
      await files.loadInbox();
    }

    return Dismissible(
      key: ValueKey(file.id),
      direction: selecting
          ? DismissDirection.none
          : DismissDirection.endToStart,
      onDismissed: (_) => _deleteReceived(context, [file]),
      background: Container(
        color: cs.error,
        alignment: Alignment.centerRight,
        padding: const EdgeInsets.only(right: Space.x4),
        child: Icon(Icons.delete_outline, color: cs.onError),
      ),
      // Dismissible takes every sideways swipe on the row; a swipe to the right is still the drawer's.
      child: DrawerSwipe(
        child: FileRow(
          file: listed,
          details: rowDetails(listed, [
            if (file.fromMachine != null) 'from ${file.fromMachine}',
            file.folder ?? 'only in Paperboat',
          ]),
          selecting: selecting,
          selected: selected,
          onToggle: () => files.togglePicked(file.id),
          onOpen: open,
          actions: [
            ('Open', open),
            ('Share', () => shareReceived(context, [listed])),
            ('Share link', () => shareReceivedLink(context, [listed])),
            ('Send to', () => sendReceived(context, [listed])),
            ('Delete', () => _deleteReceived(context, [file])),
          ],
        ),
      ),
    );
  }
}
