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
      title: files.length == 1
          ? 'Delete ${files.first.name}?'
          : 'Delete ${files.length} files?',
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

  /// [open]: a tap on the row. The file is copied to this device and opened once it is saved, as a file manager does;
  /// the menu's Download only copies it.
  Future<void> _download(
    BuildContext context,
    String machineId,
    RemoteFile file, {
    bool open = false,
  }) async {
    final files = AppScope.of(context).files;
    try {
      await files.download(
        machineId,
        file,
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
                      onOpen: () => _download(context, id, f, open: true),
                      onDownload: () => _download(context, id, f),
                      onShare: () => showShareDialog(context, id, f),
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
                'Showing the newest 200 files of $alias’s Inbox.',
                style: text.bodySmall?.copyWith(color: cs.onSurfaceVariant),
              ),
            ),
        ];
    }
  }
}

class _SelectionBar extends StatelessWidget {
  const _SelectionBar({
    required this.count,
    required this.onClear,
    required this.onDelete,
  });

  final int count;
  final VoidCallback onClear;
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

enum _Action { download, share, delete }

class _RemoteRow extends StatelessWidget {
  const _RemoteRow({
    super.key,
    required this.file,
    required this.selecting,
    required this.selected,
    required this.onToggle,
    required this.onOpen,
    required this.onDownload,
    required this.onShare,
    required this.onDelete,
  });

  final RemoteFile file;
  final bool selecting;
  final bool selected;
  final VoidCallback onToggle;
  final VoidCallback onOpen;
  final VoidCallback onDownload;
  final VoidCallback onShare;
  final VoidCallback onDelete;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    final received = file.receivedAt;
    final details = [
      if (formatBytes(file.size).isNotEmpty) formatBytes(file.size),
      if (received != null) relativeTime(received, DateTime.now()),
    ].join(' · ');
    return TapRow(
      onTap: selecting ? onToggle : onOpen,
      onLongPress: onToggle,
      trailing: selecting
          ? null
          : PopupMenuButton<_Action>(
              tooltip: 'Actions for ${file.name}',
              icon: const Icon(Icons.more_vert),
              onSelected: (a) => switch (a) {
                _Action.download => onDownload(),
                _Action.share => onShare(),
                _Action.delete => onDelete(),
              },
              itemBuilder: (context) => const [
                PopupMenuItem(value: _Action.download, child: Text('Download')),
                PopupMenuItem(value: _Action.share, child: Text('Share link…')),
                PopupMenuItem(value: _Action.delete, child: Text('Delete')),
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
            FileTile(name: file.name),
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

/// The console's Share link dialog: who can open it and for how long, then the link to copy or open.
Future<void> showShareDialog(
  BuildContext context,
  String machineId,
  RemoteFile file,
) => showAppDialog<void>(
  context,
  builder: (_) => _ShareDialog(machineId: machineId, file: file),
);

class _ShareDialog extends StatefulWidget {
  const _ShareDialog({required this.machineId, required this.file});

  final String machineId;
  final RemoteFile file;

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
        widget.file,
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
      title: Text('Share ${widget.file.name}'),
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
              ('private', 'Only you'),
            ])
              ChoiceChip(
                label: Text(label),
                selected: _access == value,
                onSelected: (_) => setState(() => _access = value),
              ),
          ],
        ),
        const SizedBox(height: Space.x4),
        Text('Link works for', style: text.titleSmall),
        const SizedBox(height: Space.x2),
        Wrap(
          spacing: Space.x2,
          children: [
            for (final h in shareLifetimeHours)
              ChoiceChip(
                label: Text(h == 1 ? '1 hour' : '$h hours'),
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
