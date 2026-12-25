import 'dart:async';

import 'package:material_ui/material_ui.dart';

import '../../core/files_models.dart';
import '../../state/app_models.dart';
import '../../state/errors.dart';
import '../../state/remote_inbox_model.dart';
import '../../state/machines_model.dart';
import '../../theme/app_theme.dart';
import '../../theme/space.dart';
import '../../widgets/async_content.dart';
import '../../widgets/copy.dart';
import '../../widgets/reason_card.dart';
import '../../widgets/row_skeletons.dart';
import '../../widgets/search_field.dart';
import '../../widgets/sheets.dart';
import '../../widgets/states.dart';
import '../../widgets/tap_row.dart';
import '../format.dart';
import '../machine_picker.dart';
import '../open_url.dart';
import '../paged_list.dart' show searchFrom;
import 'file_icon.dart';

/// A machine's Inbox: search, download, share link and delete, as the console's Files page has them.
/// Keyed by the machine, so search and selection start over with it. A sliver: only the rows on screen are built.
class RemoteInboxSection extends StatefulWidget {
  const RemoteInboxSection({super.key, required this.machineId});

  final String machineId;

  @override
  State<RemoteInboxSection> createState() => _RemoteInboxSectionState();
}

class _RemoteInboxSectionState extends State<RemoteInboxSection> {
  Timer? _debounce;

  late final _model = AppScope.read(context).files.remoteFor(widget.machineId);

  @override
  void initState() {
    super.initState();
    unawaited(_model.load(query: ''));
  }

  @override
  void dispose() {
    _debounce?.cancel();
    super.dispose();
  }

  void _search(String value) {
    _debounce?.cancel();
    _debounce = Timer(const Duration(milliseconds: 300), () {
      if (!mounted) return;
      unawaited(_model.load(query: value.trim()));
    });
  }

  Future<void> _delete(
    BuildContext context,
    String alias,
    List<RemoteFile> files,
  ) async {
    final ok = await confirm(
      context,
      title: 'Delete ${namesOf(files)}?',
      body:
          '${files.length == 1 ? 'It’s' : 'They’re'} removed from $alias’s Inbox. This can’t be undone.',
      action: 'Delete',
    );
    if (!ok || !context.mounted) return;
    try {
      final result = await _model.delete([for (final f in files) f.id]);
      if (result.failed.isNotEmpty && context.mounted) {
        showMessage(
          context,
          'Couldn’t delete ${result.failed.length} of ${files.length}: ${result.failed.first.message}',
        );
      }
    } catch (e) {
      if (context.mounted) showMessage(context, errorText(e));
    }
  }

  @override
  Widget build(BuildContext context) {
    final models = AppScope.of(context);
    return ListenableBuilder(
      listenable: _model,
      builder: (context, _) {
        final id = widget.machineId;
        final alias = models.machines.byId(id)?.alias ?? 'this machine';
        final selected = [
          for (final f in _model.inbox.items)
            if (_model.selected.contains(f.id)) f,
        ];
        // Back ends a selection before it leaves the page.
        return PopScope(
          canPop: selected.isEmpty || !Visibility.of(context),
          onPopInvokedWithResult: (didPop, _) {
            if (!didPop) _model.clearSelection();
          },
          child: SliverMainAxisGroup(
            slivers: [
              SliverList.list(
                children: [
                  if (selected.isNotEmpty)
                    _SelectionBar(
                      count: selected.length,
                      onClear: _model.clearSelection,
                      onShare: () => showShareDialog(context, id, selected),
                      onSend: () => _sendOn(context, id, alias, selected),
                      onDelete: () => _delete(context, alias, selected),
                    )
                  // Search shows once the list is long enough to need it (and stays while one is typed).
                  else if (_model.query.isNotEmpty ||
                      _model.inbox.items.length > searchFrom)
                    SearchField(hint: 'Search files', onChanged: _search),
                  ..._head(context, _model, alias),
                ],
              ),
              if (_model.state == LoadState.ready)
                SliverList.builder(
                  itemCount: _model.inbox.items.length,
                  itemBuilder: (context, i) {
                    final f = _model.inbox.items[i];
                    return _RemoteRow(
                      key: ValueKey(f.id),
                      file: f,
                      selecting: _model.selected.isNotEmpty,
                      selected: _model.selected.contains(f.id),
                      onToggle: () => _model.toggle(f.id),
                      onOpen: f.folder
                          ? () => Navigator.of(context).push(
                              MaterialPageRoute<void>(
                                builder: (_) => RemoteFolderScreen(
                                  machineId: id,
                                  folder: f,
                                ),
                              ),
                            )
                          : () => _download(context, id, f, open: true),
                      onDownload: () => _download(context, id, f),
                      onShare: () => showShareDialog(context, id, [f]),
                      onSend: () => _sendOn(context, id, alias, [f]),
                      onDelete: () => _delete(context, alias, [f]),
                    );
                  },
                ),
            ],
          ),
        );
      },
    );
  }

  /// What stands above the rows, or instead of them.
  List<Widget> _head(
    BuildContext context,
    RemoteInboxModel model,
    String alias,
  ) {
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    switch (model.state) {
      case LoadState.loading:
        return const [DelayedSkeleton(child: TwoLineListSkeleton(rows: 3))];
      case LoadState.failed:
        return [_RemoteFailure(alias: alias, model: model)];
      case LoadState.ready:
        final items = model.inbox.items;
        if (items.isEmpty) {
          return [
            Padding(
              padding: const EdgeInsets.all(Space.x6),
              child: Text(
                model.query.isEmpty
                    ? '$alias’s Inbox is empty'
                    : 'No files match “${model.query}”',
                style: text.bodyMedium?.copyWith(color: cs.onSurfaceVariant),
                textAlign: TextAlign.center,
              ),
            ),
          ];
        }
        return [
          if (model.inbox.truncated)
            Padding(
              padding: const EdgeInsets.symmetric(
                horizontal: Space.x4,
                vertical: Space.x1,
              ),
              child: Text(
                'Showing the newest 200 files and folders of $alias’s Inbox.',
                style: text.bodySmall?.copyWith(color: cs.onSurfaceVariant),
              ),
            ),
        ];
    }
  }
}

/// [open]: a tap on the row. The file is copied to this device and opened once it is saved, as a file manager does;
/// the menu's Download only copies it. [folderId] and [path]: a file inside a folder there.
Future<void> _download(
  BuildContext context,
  String machineId,
  RemoteFile file, {
  bool open = false,
  String? folderId,
  String path = '',
}) async {
  final files = AppScope.of(context).files;
  try {
    await files.download(
      machineId,
      file,
      folderId: folderId,
      path: path,
      whenSaved: !open
          ? null
          : (inboxId) async {
              try {
                await files.open(inboxId);
              } catch (e) {
                if (context.mounted) showMessage(context, errorText(e));
              }
            },
    );
    if (context.mounted) {
      showMessage(
        context,
        open
            ? 'Downloading ${file.name}. It opens when it is saved.'
            : 'Downloading ${file.name}',
      );
    }
  } catch (e) {
    if (context.mounted) showMessage(context, errorText(e));
  }
}

/// Asks which machines get [files]; the one that has them sends them there itself, and one that fails stops no other.
Future<void> _sendOn(
  BuildContext context,
  String machineId,
  String alias,
  List<RemoteFile> files,
) => showSendPicker(
  context,
  title: 'Send ${namesOf(files)} to',
  phones: false,
  onSend: (machines, _) async {
    final messenger = ScaffoldMessenger.of(context);
    final model = AppScope.read(context).files;
    final to = [
      for (final m in machines)
        if (m.id != machineId) m,
    ];
    if (to.isEmpty) {
      showMessageOn(messenger, 'Choose another machine than $alias');
      return;
    }
    final place = to.length == 1
        ? to.single.alias
        : countOf(to.length, 'machines');
    showMessageOn(messenger, '$alias is sending ${namesOf(files)} to $place');
    final refused = <String>[];
    await Future.wait([
      for (final m in to)
        () async {
          try {
            final failed = await model.sendOn(machineId, files, m.id);
            if (failed.isEmpty) return;
            final some = files.length == 1
                ? ''
                : '${failed.length} of ${files.length} not sent. ';
            refused.add(
              '$some${_sendFailure(failed.values.first, alias, m.alias)}',
            );
          } catch (e) {
            refused.add('Not sent to ${m.alias}: ${errorText(e)}');
          }
        }(),
    ]);
    showMessageOn(
      messenger,
      refused.isEmpty
          ? 'Sent ${namesOf(files)} to $place'
          : refused.toSet().join(' '),
    );
  },
);

/// Why a machine's own send did not arrive, in the console's words (console/lib/files.ts inboxSendFailure).
String _sendFailure(String code, String from, String to) => switch (code) {
  'not_signed_in' =>
    '$from isn’t signed in to pb as you. Run pb login there, then send again.',
  'lost' =>
    'The connection to $from was lost. It may still be sending; look in $to’s Inbox.',
  'machine_offline' => '$to is offline. Try again when it is back.',
  'destination_storage_full' ||
  'destination_cannot_store' => '$to has no room for it.',
  'destination_file_system_limit' ||
  'file_transfer_limit_exceeded' => 'It is too large to send to $to.',
  'destination_busy' =>
    '$to is receiving too many files. Try again in a moment.',
  'inbox_file_not_found' => 'It is no longer in $from’s Inbox.',
  _ => '$from couldn’t send it. Run pb send there to see why.',
};

class _SelectionBar extends StatelessWidget {
  const _SelectionBar({
    required this.count,
    required this.onClear,
    required this.onShare,
    required this.onSend,
    required this.onDelete,
  });

  final int count;
  final VoidCallback onClear;
  final VoidCallback onShare;
  final VoidCallback onSend;
  final VoidCallback onDelete;

  @override
  Widget build(BuildContext context) {
    return Padding(
      padding: const EdgeInsets.symmetric(horizontal: Space.x2),
      child: Row(
        children: [
          IconButton(
            tooltip: 'Clear selection',
            onPressed: onClear,
            icon: const Icon(Icons.close),
          ),
          Expanded(
            child: Text(
              '$count selected',
              style: Theme.of(context).textTheme.titleMedium,
            ),
          ),
          IconButton(
            tooltip: count > maxTogether
                ? 'One link holds at most $maxTogether'
                : 'Share selected files',
            onPressed: count > maxTogether ? null : onShare,
            icon: const Icon(Icons.link),
          ),
          IconButton(
            tooltip: count > maxTogether
                ? 'At most $maxTogether are sent at once'
                : 'Send selected files',
            onPressed: count > maxTogether ? null : onSend,
            icon: const Icon(Icons.send_outlined),
          ),
          IconButton(
            tooltip: 'Delete selected files',
            onPressed: onDelete,
            icon: const Icon(Icons.delete_outline),
          ),
        ],
      ),
    );
  }
}

/// Why the machine's Inbox could not be read, in the console's words, and what to do.
class _RemoteFailure extends StatelessWidget {
  const _RemoteFailure({required this.alias, required this.model});

  final String alias;
  final RemoteInboxModel model;

  @override
  Widget build(BuildContext context) {
    switch (model.errorCode) {
      case 'machine_offline':
        return _reason(
          context,
          '$alias is offline',
          'Turn it on and connect it to the internet, then try again.',
          model,
        );
      case 'machine_update_required':
        return _reason(
          context,
          'Update Paperboat on $alias',
          'Update Paperboat on $alias to browse its Inbox here.',
          model,
        );
      default:
        return SizedBox(
          height: 200,
          child: LoadError(
            what: '$alias’s Inbox',
            message: model.error,
            onRetry: model.load,
          ),
        );
    }
  }

  Widget _reason(
    BuildContext context,
    String title,
    String fix,
    RemoteInboxModel model,
  ) => Padding(
    padding: const EdgeInsets.all(Space.x4),
    child: ReasonCard(
      icon: Icons.cloud_off_outlined,
      title: title,
      fix: fix,
      action: TextButton(onPressed: model.load, child: const Text('Try again')),
    ),
  );
}

enum _Action { download, share, send, delete }

class _RemoteRow extends StatelessWidget {
  const _RemoteRow({
    super.key,
    required this.file,
    this.selecting = false,
    this.selected = false,
    this.onToggle,
    required this.onOpen,
    required this.onDownload,
    this.onShare,
    this.onSend,
    this.onDelete,
  });

  final RemoteFile file;
  final bool selecting;
  final bool selected;
  final VoidCallback? onToggle;
  final VoidCallback onOpen;
  final VoidCallback onDownload;

  /// Null inside a folder: only what the Inbox itself holds is shared, sent or deleted.
  final VoidCallback? onShare;
  final VoidCallback? onSend;
  final VoidCallback? onDelete;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    final received = file.receivedAt;
    final details = [
      if (file.folder && onShare != null)
        '${file.items}${file.items >= 1000 ? '+' : ''} ${file.items == 1 ? 'item' : 'items'}'
      else if (!file.folder && formatBytes(file.size).isNotEmpty)
        formatBytes(file.size),
      if (received != null) relativeTime(received, DateTime.now()),
    ].join(' · ');
    return TapRow(
      onTap: selecting ? onToggle : onOpen,
      onLongPress: onToggle,
      trailing: selecting || file.folder && onShare == null
          ? null
          : PopupMenuButton<_Action>(
              tooltip: 'Actions for ${file.name}',
              icon: const Icon(Icons.more_vert),
              onSelected: (a) => switch (a) {
                _Action.download => onDownload(),
                _Action.share => onShare?.call(),
                _Action.send => onSend?.call(),
                _Action.delete => onDelete?.call(),
              },
              itemBuilder: (context) => [
                if (!file.folder)
                  const PopupMenuItem(
                    value: _Action.download,
                    child: Text('Download'),
                  ),
                if (onShare != null)
                  const PopupMenuItem(
                    value: _Action.share,
                    child: Text('Share link…'),
                  ),
                if (onSend != null)
                  const PopupMenuItem(
                    value: _Action.send,
                    child: Text('Send to…'),
                  ),
                if (onDelete != null)
                  const PopupMenuItem(
                    value: _Action.delete,
                    child: Text('Delete'),
                  ),
              ],
            ),
      child: Row(
        children: [
          if (selecting)
            Padding(
              padding: const EdgeInsets.only(right: Space.x3),
              child: Icon(
                selected ? Icons.check_box : Icons.check_box_outline_blank,
                semanticLabel: selected ? 'Selected' : 'Not selected',
              ),
            )
          else ...[
            FileTile(name: file.name, folder: file.folder),
            const SizedBox(width: Space.x3),
          ],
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
                    style: text.bodySmall?.copyWith(color: cs.onSurfaceVariant),
                  ),
              ],
            ),
          ),
        ],
      ),
    );
  }
}

/// One level of a folder in a machine's Inbox: its folders open in turn, its files open as those of the Inbox do.
class RemoteFolderScreen extends StatefulWidget {
  const RemoteFolderScreen({
    super.key,
    required this.machineId,
    required this.folder,
    this.path = '',
  });

  final String machineId;

  /// The folder in the Inbox; [path] is where inside it this screen is, '' for itself.
  final RemoteFile folder;
  final String path;

  @override
  State<RemoteFolderScreen> createState() => _RemoteFolderScreenState();
}

class _RemoteFolderScreenState extends State<RemoteFolderScreen> {
  late Future<RemoteInbox> _listing = _load();

  Future<RemoteInbox> _load() =>
      AppScope.read(context).files
          .openFolder(widget.machineId, widget.folder.id, widget.path)
          .timeout(RemoteInboxModel.loadTimeout);

  void _open(RemoteFile file, {bool open = true}) {
    final path = widget.path.isEmpty
        ? file.name
        : '${widget.path}/${file.name}';
    if (file.folder) {
      unawaited(
        Navigator.of(context).push(
          MaterialPageRoute<void>(
            builder: (_) => RemoteFolderScreen(
              machineId: widget.machineId,
              folder: widget.folder,
              path: path,
            ),
          ),
        ),
      );
      return;
    }
    unawaited(
      _download(
        context,
        widget.machineId,
        file,
        open: open,
        folderId: widget.folder.id,
        path: path,
      ),
    );
  }

  @override
  Widget build(BuildContext context) {
    final name = widget.path.isEmpty
        ? widget.folder.name
        : widget.path.split('/').last;
    return Scaffold(
      appBar: AppBar(
        title: Text(name, maxLines: 1, overflow: TextOverflow.ellipsis),
        actions: [
          if (widget.path.isEmpty)
            IconButton(
              tooltip: 'Share link…',
              icon: const Icon(Icons.share_outlined),
              onPressed: () =>
                  showShareDialog(context, widget.machineId, [widget.folder]),
            ),
        ],
      ),
      body: FutureBuilder<RemoteInbox>(
        future: _listing,
        builder: (context, answer) {
          if (answer.connectionState != ConnectionState.done) {
            return const DelayedSkeleton(child: TwoLineListSkeleton(rows: 5));
          }
          final error = answer.error;
          if (error != null) {
            return LoadError(
              what: name,
              message: errorText(error),
              onRetry: () => setState(() => _listing = _load()),
            );
          }
          final listing = answer.requireData;
          if (listing.items.isEmpty) {
            return const Center(child: Text('This folder is empty'));
          }
          return ListView.builder(
            padding: Space.list(context),
            itemCount: listing.items.length + (listing.truncated ? 1 : 0),
            itemBuilder: (context, i) {
              if (i == listing.items.length) {
                return Padding(
                  padding: const EdgeInsets.all(Space.x4),
                  child: Text(
                    'Showing the first ${listing.items.length} of ${listing.total}.',
                  ),
                );
              }
              final file = listing.items[i];
              return _RemoteRow(
                key: ValueKey(file.name),
                file: file,
                onOpen: () => _open(file),
                onDownload: () => _open(file, open: false),
              );
            },
          );
        },
      ),
    );
  }
}

/// The console's Share link dialog: who can open it and for how long, then the link to copy or open.
Future<void> showShareDialog(
  BuildContext context,
  String machineId,
  List<RemoteFile> files,
) => showAppDialog<void>(
  context,
  builder: (_) => _ShareDialog(machineId: machineId, files: files),
);

class _ShareDialog extends StatefulWidget {
  const _ShareDialog({required this.machineId, required this.files});

  final String machineId;
  final List<RemoteFile> files;

  @override
  State<_ShareDialog> createState() => _ShareDialogState();
}

class _ShareDialogState extends State<_ShareDialog> {
  String _access = 'public';
  int _hours = 24;
  bool _busy = false;
  String? _error;
  ShareLink? _link;

  Future<void> _create() async {
    setState(() {
      _busy = true;
      _error = null;
    });
    try {
      final link = await AppScope.of(context).files.shareLink(
        widget.machineId,
        widget.files,
        accessMode: _access,
        lifetimeHours: _hours,
      );
      if (mounted) setState(() => _link = link);
    } catch (e) {
      if (mounted) setState(() => _error = errorText(e));
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  Future<void> _share(String url) async {
    try {
      await AppScope.of(context).core.shareLink(url);
    } catch (e) {
      if (mounted) showMessage(context, errorText(e));
    }
  }

  @override
  Widget build(BuildContext context) {
    final link = _link;
    final cs = Theme.of(context).colorScheme;
    return AlertDialog(
      // Wider than the default so "Anyone with the link can open it · expires 1 Jan 2030" stays on one line.
      insetPadding: const EdgeInsets.symmetric(
        horizontal: Space.x4,
        vertical: Space.x6,
      ),
      title: Text('Share ${namesOf(widget.files)}'),
      content: SingleChildScrollView(
        child: link == null ? _form(context) : _done(context, link, cs),
      ),
      // Once the link exists the dialog has no Done: tapping outside or Back closes it.
      actions: link == null
          ? [
              TextButton(
                onPressed: () => Navigator.of(context).pop(),
                child: const Text('Cancel'),
              ),
              FilledButton(
                onPressed: _busy ? null : _create,
                child: Text(_busy ? 'Creating…' : 'Create link'),
              ),
            ]
          : [
              TextButton(
                onPressed: () => openUrl(context, link.url),
                child: const Text('Open'),
              ),
              FilledButton(
                onPressed: () => _share(link.url),
                child: const Text('Share'),
              ),
            ],
    );
  }

  Widget _form(BuildContext context) {
    final text = Theme.of(context).textTheme;
    return Column(
      mainAxisSize: MainAxisSize.min,
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        Text('Who can open it', style: text.titleSmall),
        const SizedBox(height: Space.x2),
        Wrap(
          spacing: Space.x2,
          children: [
            for (final (value, label) in const [
              ('public', 'Anyone with the link'),
              ('private', 'Only me'),
            ])
              ChoiceChip(
                label: Text(label),
                selected: _access == value,
                onSelected: (_) => setState(() => _access = value),
              ),
          ],
        ),
        const SizedBox(height: Space.x4),
        Text('Ends', style: text.titleSmall),
        const SizedBox(height: Space.x2),
        Wrap(
          spacing: Space.x2,
          children: [
            for (final h in shareLifetimeHours)
              ChoiceChip(
                label: Text(h == 1 ? 'In 1 hour' : 'In $h hours'),
                selected: _hours == h,
                onSelected: (_) => setState(() => _hours = h),
              ),
          ],
        ),
        if (_error != null) ...[
          const SizedBox(height: Space.x3),
          Semantics(
            liveRegion: true,
            child: Text(
              _error!,
              style: text.bodyMedium?.copyWith(
                color: Theme.of(context).colorScheme.error,
              ),
            ),
          ),
        ],
      ],
    );
  }

  Widget _done(BuildContext context, ShareLink link, ColorScheme cs) {
    final text = Theme.of(context).textTheme;
    final expires = link.expiresAt;
    return Column(
      mainAxisSize: MainAxisSize.min,
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        TextFormField(
          initialValue: link.url,
          readOnly: true,
          maxLines: 1,
          style: AppText.mono().copyWith(color: cs.onSurface),
          decoration: InputDecoration(
            suffixIcon: IconButton(
              tooltip: 'Copy link',
              onPressed: () => copyText(context, link.url, 'link'),
              icon: const Icon(Icons.content_copy, size: 20),
            ),
          ),
        ),
        const SizedBox(height: Space.x2),
        Text(
          [
            link.accessMode == 'private'
                ? 'Only you can open it'
                : 'Anyone with the link can open it',
            if (expires != null) expiryText(expires, DateTime.now()),
          ].join(' · '),
          style: text.bodySmall?.copyWith(color: cs.onSurfaceVariant),
        ),
      ],
    );
  }
}
