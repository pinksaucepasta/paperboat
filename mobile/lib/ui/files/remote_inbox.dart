import 'dart:async';

import 'package:material_ui/material_ui.dart';

import '../../core/files_models.dart';
import '../../core/models.dart';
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
import '../format.dart';
import '../machine_picker.dart';
import '../open_url.dart';
import '../paged_list.dart' show searchFrom;
import 'inbox_rows.dart';

/// A machine's Inbox, one [folder] in it, or a folder received on this phone ([machineId] null): ticks, the bar, and
/// per row what the source offers (console's Files page for a machine; Open and Android's share sheet here). Search is
/// the machine's Inbox only. Keyed by the machine, so search and selection start over with it. A sliver: only the rows
/// on screen are built.
class ListingSection extends StatefulWidget {
  const ListingSection({
    super.key,
    required this.machineId,
    this.folder,
    this.listing,
  });

  final String? machineId;

  /// The folder and its [listing] come together.
  final RemoteFile? folder;
  final ListingModel? listing;

  @override
  State<ListingSection> createState() => _ListingSectionState();
}

class _ListingSectionState extends State<ListingSection> {
  Timer? _debounce;

  late final _model =
      widget.listing ??
      AppScope.read(context).files.remoteFor(widget.machineId!);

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

  /// Back from a folder, what it holds may have changed (a delete there), so this listing is read again.
  Future<void> _openFolder(RemoteFile folder) async {
    await openFolder(context, widget.machineId, folder);
    if (mounted) await _model.load(query: _model.query);
  }

  Future<void> _delete(
    BuildContext context,
    String alias,
    List<RemoteFile> files,
  ) async {
    final from = widget.machineId == null ? 'this phone' : '$alias’s Inbox';
    final ok = await confirm(
      context,
      title: 'Delete ${namesOf(files)}?',
      body:
          '${files.length == 1 ? 'It’s' : 'They’re'} removed from $from. This can’t be undone.',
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

  Widget _row(BuildContext context, String alias, RemoteFile f) {
    final machine = widget.machineId;
    void open() {
      if (f.folder) {
        unawaited(_openFolder(f));
      } else if (machine == null) {
        unawaited(
          runReceived(context, () => AppScope.read(context).files.open(f.id)),
        );
      } else {
        unawaited(_download(context, machine, f, open: true));
      }
    }

    void delete() => unawaited(_delete(context, alias, [f]));
    return FileRow(
      key: ValueKey(f.id),
      file: f,
      details: rowDetails(f),
      selecting: _model.selected.isNotEmpty,
      selected: _model.selected.contains(f.id),
      onToggle: () => _model.toggle(f.id),
      onOpen: open,
      actions: machine == null
          ? [
              ('Open', open),
              ('Share', () => shareReceived(context, [f])),
              ('Share link…', () => shareReceivedLink(context, [f])),
              ('Send to…', () => sendReceived(context, [f])),
              ('Delete', delete),
            ]
          : [
              ('Download', () => _download(context, machine, f)),
              ('Share link…', () => showShareDialog(context, machine, [f])),
              ('Send to…', () => _sendOn(context, machine, alias, [f])),
              ('Delete', delete),
            ],
    );
  }

  Widget _bar(BuildContext context, String alias, List<RemoteFile> files) {
    final machine = widget.machineId;
    return SelectionBar(
      count: files.length,
      onClear: _model.clearSelection,
      shareIcon: machine == null ? Icons.share_outlined : Icons.link,
      tooMany: machine == null
          ? 'At most $maxTogether are shared at once'
          : 'One link holds at most $maxTogether',
      onShare: () => machine == null
          ? shareReceived(context, files)
          : showShareDialog(context, machine, files),
      onShareLink: machine == null
          ? () => shareReceivedLink(context, files)
          : null,
      onSend: () => machine == null
          ? sendReceived(context, files)
          : _sendOn(context, machine, alias, files),
      onDelete: () => _delete(context, alias, files),
    );
  }

  @override
  Widget build(BuildContext context) {
    final models = AppScope.of(context);
    return ListenableBuilder(
      listenable: _model,
      builder: (context, _) {
        final alias =
            models.machines.byId(widget.machineId ?? '')?.alias ??
            'this machine';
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
                    _bar(context, alias, selected)
                  // Search shows once the list is long enough to need it (and stays while one is typed).
                  else if (widget.folder == null &&
                      (_model.query.isNotEmpty ||
                          _model.inbox.items.length > searchFrom))
                    SearchField(
                      hint: 'Search files',
                      initial: _model.query,
                      onChanged: _search,
                    ),
                  ..._head(context, _model, alias),
                ],
              ),
              if (_model.state == LoadState.ready)
                SliverList.builder(
                  itemCount: _model.inbox.items.length,
                  itemBuilder: (context, i) =>
                      _row(context, alias, _model.inbox.items[i]),
                ),
              if (_model.state == LoadState.ready && _model.inbox.leftOut)
                const SliverToBoxAdapter(child: _Note('Links aren’t listed.')),
            ],
          ),
        );
      },
    );
  }

  /// What stands above the rows, or instead of them.
  List<Widget> _head(BuildContext context, ListingModel model, String alias) {
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    switch (model.state) {
      case LoadState.loading:
        return const [DelayedSkeleton(child: TwoLineListSkeleton(rows: 3))];
      case LoadState.failed:
        return [
          _RemoteFailure(
            alias: alias,
            what: widget.folder?.name ?? '$alias’s Inbox',
            model: model,
          ),
        ];
      case LoadState.ready:
        final items = model.inbox.items;
        if (items.isEmpty) {
          return [
            Padding(
              padding: const EdgeInsets.all(Space.x6),
              child: Text(
                widget.folder != null
                    ? 'This folder is empty'
                    : model.query.isEmpty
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
            _Note(
              widget.folder == null
                  ? 'Showing the newest 200 files and folders of $alias’s Inbox.'
                  : 'Showing the first ${items.length} of ${model.inbox.total}.',
            ),
        ];
    }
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

/// Asks which machines and phones get [files]; the one that has them sends them there itself, and one that fails stops
/// no other.
Future<void> _sendOn(
  BuildContext context,
  String machineId,
  String alias,
  List<RemoteFile> files,
) => showSendPicker(
  context,
  title: 'Send ${namesOf(files)} to',
  // Phones belong to the account: a team workspace has none, as in the console.
  phones: AppScope.read(context).workspace.current?.kind != 'team',
  from: machineId,
  onSend: (machines, phones, keepers) async {
    final messenger = ScaffoldMessenger.of(context);
    final model = AppScope.read(context).files;
    String placeOf(List<String> names) =>
        names.length == 1 ? names.single : countOf(names.length, 'machines');
    final place = placeOf([
      for (final m in machines) m.alias,
      for (final p in phones) p.name,
    ]);
    showMessageOn(messenger, '$alias is sending ${namesOf(files)} to $place');
    final sent = <String>[];
    final kept = <String>[];
    final refused = <String>[];
    // [waits] says where the files are when [name] does not have them yet.
    Future<void> send(
      String id,
      String name, {
      String? waits,
      String holderId = '',
      bool phone = false,
    }) async {
      try {
        final failed = await model.sendOn(
          machineId,
          files,
          id,
          holderId: holderId,
          phone: phone,
        );
        if (failed.isEmpty) {
          waits == null ? sent.add(name) : kept.add(waits);
          return;
        }
        final some = files.length == 1
            ? ''
            : '${failed.length} of ${files.length} not sent. ';
        refused.add('$some${_sendFailure(failed.values.first, alias, name)}');
      } catch (e) {
        refused.add('Not sent to $name: ${errorText(e)}');
      }
    }

    Future<void> toMachine(Machine m) {
      final keeper = keepers.where((k) => k.id == m.id).firstOrNull;
      if (keeper == null) return send(m.id, m.alias);
      return send(
        m.id,
        m.alias,
        waits: keptNote(namesOf(files), files.length, m, keeper),
        holderId: keeper.stored ? '' : keeper.holderId,
      );
    }

    await Future.wait([
      for (final m in machines) toMachine(m),
      for (final p in phones)
        send(
          p.id,
          p.name,
          waits: p.online
              ? null
              : 'Waiting on $alias. Open Paperboat on ${p.name} to receive; $alias must be online then.',
          phone: true,
        ),
    ]);
    showMessageOn(
      messenger,
      [
        ...refused.toSet(),
        ...kept,
        if (refused.isEmpty && sent.isNotEmpty)
          'Sent ${namesOf(files)} to ${placeOf(sent)}',
      ].join(' '),
    );
  },
);

/// Why a machine's own send did not arrive, in the console's words (console/lib/files.ts inboxSendFailure).
String _sendFailure(String code, String from, String to) => switch (code) {
  'not_signed_in' =>
    '$from isn’t signed in to pb as you. Run pb login there, then send again.',
  'holder_unavailable' =>
    'The machine chosen to keep the files can’t any more. Send again.',
  'receiver_key_missing' =>
    '$to has not registered the key that waiting files are encrypted for. It does that when Paperboat starts there. Send again then.',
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

/// Why the machine's Inbox could not be read, in the console's words, and what to do.
class _RemoteFailure extends StatelessWidget {
  const _RemoteFailure({
    required this.alias,
    required this.what,
    required this.model,
  });

  final String alias;
  final String what;
  final ListingModel model;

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
            what: what,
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
    ListingModel model,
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

/// A line of small print above or under the rows.
class _Note extends StatelessWidget {
  const _Note(this.text);

  final String text;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    return Padding(
      padding: const EdgeInsets.symmetric(
        horizontal: Space.x4,
        vertical: Space.x1,
      ),
      child: Text(
        text,
        style: theme.textTheme.bodySmall?.copyWith(
          color: theme.colorScheme.onSurfaceVariant,
        ),
      ),
    );
  }
}

/// A folder of an Inbox on a screen of its own, over a machine's ([machineId]) or this phone's (null).
Future<void> openFolder(
  BuildContext context,
  String? machineId,
  RemoteFile folder,
) {
  final listing = AppScope.read(context).files.folderOf(machineId, folder.id);
  return Navigator.of(context).push(
    MaterialPageRoute<void>(
      builder: (_) =>
          FolderScreen(machineId: machineId, folder: folder, listing: listing),
    ),
  );
}

/// One level of a folder, with everything the Inbox's own rows have.
class FolderScreen extends StatelessWidget {
  const FolderScreen({
    super.key,
    required this.machineId,
    required this.folder,
    required this.listing,
  });

  final String? machineId;
  final RemoteFile folder;
  final ListingModel listing;

  List<Widget> _actions(BuildContext context) {
    final machine = machineId;
    return [
      if (machine == null) ...[
        IconButton(
          tooltip: 'Share',
          icon: const Icon(Icons.share_outlined),
          onPressed: () => shareReceived(context, [folder]),
        ),
        IconButton(
          tooltip: 'Share link…',
          icon: const Icon(Icons.link),
          onPressed: () => shareReceivedLink(context, [folder]),
        ),
        IconButton(
          tooltip: 'Send to…',
          icon: const Icon(Icons.send_outlined),
          onPressed: () => sendReceived(context, [folder]),
        ),
      ] else ...[
        IconButton(
          tooltip: 'Download',
          icon: const Icon(Icons.download_outlined),
          onPressed: () => _download(context, machine, folder),
        ),
        IconButton(
          tooltip: 'Share link…',
          icon: const Icon(Icons.share_outlined),
          onPressed: () => showShareDialog(context, machine, [folder]),
        ),
      ],
    ];
  }

  @override
  Widget build(BuildContext context) => Scaffold(
    appBar: AppBar(
      title: Text(folder.name, maxLines: 1, overflow: TextOverflow.ellipsis),
      actions: [
        // While something is ticked, Share and Send are the selection's.
        ListenableBuilder(
          listenable: listing,
          builder: (context, _) => Row(
            children: listing.selected.isEmpty ? _actions(context) : const [],
          ),
        ),
      ],
    ),
    body: CustomScrollView(
      slivers: [
        ListingSection(
          machineId: machineId,
          folder: folder,
          listing: listing,
        ),
        SliverPadding(padding: Space.list(context)),
      ],
    ),
  );
}

/// The console's Share link dialog: who can open it and for how long, then the link to copy or open.
Future<void> showShareDialog(
  BuildContext context,
  String machineId,
  List<RemoteFile> files,
) => showAppDialog<void>(
  context,
  builder: (_) => _ShareDialog(
    machineId: machineId,
    name: namesOf(files),
    listed: files.length > 1 || files.first.folder,
    files: files,
  ),
);

/// [showShareDialog] for files and folders of this phone: they go to [machine]'s Inbox first.
Future<void> showShareNewDialog(
  BuildContext context,
  Machine machine,
  List<LocalFile> files,
) => showAppDialog<void>(
  context,
  builder: (_) => _ShareDialog(
    machineId: machine.id,
    name: files.length == 1 ? files.first.name : countPicked(files),
    listed: files.length > 1 || files.first.folder,
    local: files,
  ),
);

/// The words of who can open a link (free-browser-gate.tsx audiences), and the access mode each asks for.
const _audiences = {
  'me': ('Only me', 'private'),
  'people': ('People I choose', 'private'),
  'anyone': ('Anyone with the link', 'public'),
  'team': ('My team', 'team'),
};

class _ShareDialog extends StatefulWidget {
  const _ShareDialog({
    required this.machineId,
    required this.name,
    required this.listed,
    this.files,
    this.local = const [],
  });

  final String machineId;
  final String name;

  /// It opens as a page that lists them.
  final bool listed;

  /// Where they are in the machine's Inbox; null while they are [local].
  final List<RemoteFile>? files;
  final List<LocalFile> local;

  @override
  State<_ShareDialog> createState() => _ShareDialogState();
}

class _ShareDialogState extends State<_ShareDialog> {
  late final _model = AppScope.read(context).files;
  ShareRules _rules = const ShareRules();
  String? _chosen;
  final _emails = TextEditingController();
  int _hours = 24;
  bool _busy = false;
  String? _error;
  ShareLink? _link;

  String get _audience => _chosen ?? _rules.usual;

  /// The transfer of [_ShareDialog.local], which the core takes to its link with or without this dialog.
  String? _upload;

  /// The failed state it was tried again from, until the core reports the next one.
  Transfer? _tried;

  Transfer? get _sending =>
      _model.transfers.where((t) => t.id == _upload).firstOrNull;

  String get _alias =>
      AppScope.read(context).machines.byId(widget.machineId)?.alias ??
      'the machine';

  @override
  void initState() {
    super.initState();
    unawaited(_loadRules());
  }

  @override
  void dispose() {
    _emails.dispose();
    super.dispose();
  }

  /// Not known: the closed answer stays chosen.
  Future<void> _loadRules() async {
    try {
      final rules = await _model.shareRules();
      if (mounted) setState(() => _rules = rules);
    } catch (_) {}
  }

  Future<void> _create() async {
    setState(() {
      _busy = true;
      _error = null;
    });
    final accessMode = _audiences[_audience]!.$2;
    final people = _audience == 'people' ? _emails.text.trim() : null;
    try {
      final files = widget.files;
      if (files != null) {
        final link = await _model.shareLink(
          widget.machineId,
          files,
          accessMode: accessMode,
          people: people,
          lifetimeHours: _hours,
        );
        if (mounted) setState(() => _link = link);
        return;
      }
      final failed = _sending;
      if (failed?.phase == TransferPhase.failed) {
        await _model.retry(
          failed!.id,
          accessMode: accessMode,
          people: people,
          lifetimeHours: _hours,
        );
        _tried = failed;
      } else {
        _upload = await _model.sendToShare(
          widget.machineId,
          widget.local,
          accessMode: accessMode,
          people: people,
          lifetimeHours: _hours,
        );
      }
    } catch (e) {
      if (mounted) setState(() => _error = errorText(e));
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  void _cancel() {
    final id = _upload;
    if (id != null) {
      unawaited(_model.cancel(id).catchError((Object _) {}));
    }
    Navigator.of(context).pop();
  }

  Future<void> _share(String url) async {
    try {
      await AppScope.of(context).core.shareLink(url);
    } catch (e) {
      if (mounted) showMessage(context, errorText(e));
    }
  }

  @override
  Widget build(BuildContext context) => ListenableBuilder(
    listenable: _model,
    builder: (context, _) => _dialog(context, _sending),
  );

  Widget _dialog(BuildContext context, Transfer? sending) {
    final link = _link ?? sending?.link;
    final working =
        widget.files == null &&
        (_busy ||
            sending != null && (sending.active || identical(sending, _tried)));
    final error =
        _error ??
        (sending == null || sending.active || working
            ? null
            : sending.message ?? 'The files were not sent.');
    return AlertDialog(
      // Wider than the default so "Anyone with the link can open it · expires 1 Jan 2030" stays on one line.
      insetPadding: const EdgeInsets.symmetric(
        horizontal: Space.x4,
        vertical: Space.x6,
      ),
      title: Text('Share ${widget.name}'),
      content: SingleChildScrollView(
        child: link != null
            ? _done(context, link)
            : working
            ? _progress(context, sending)
            : _form(context, error, linkMade: sending?.linkMade ?? false),
      ),
      // Once the link exists the dialog has no Done: tapping outside or Back closes it.
      actions: link == null
          ? [
              TextButton(onPressed: _cancel, child: const Text('Cancel')),
              if (working)
                TextButton(
                  onPressed: () => Navigator.of(context).pop(),
                  child: const Text('Hide'),
                )
              else
                FilledButton(
                  onPressed: _busy ? null : _create,
                  child: Text(
                    _busy
                        ? 'Creating…'
                        : error != null
                        ? 'Try again'
                        : 'Create link',
                  ),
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

  /// The upload, then the wait for the link, in the console's words.
  Widget _progress(BuildContext context, Transfer? sending) {
    final text = Theme.of(context).textTheme;
    final progress = sending?.phase == TransferPhase.sending
        ? sending!.progress
        : null;
    final percent = progress == null ? '' : ' ${(progress * 100).round()}%';
    return Column(
      mainAxisSize: MainAxisSize.min,
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        LinearProgressIndicator(value: progress),
        const SizedBox(height: Space.x2),
        Text(
          sending?.phase == TransferPhase.waiting && sending?.message != null
              ? sending!.message!
              : 'Sending to $_alias…$percent',
        ),
        const SizedBox(height: Space.x2),
        Text(
          'It goes on when you leave the app. The link then waits under Files.',
          style: text.bodySmall?.copyWith(
            color: Theme.of(context).colorScheme.onSurfaceVariant,
          ),
        ),
      ],
    );
  }

  /// [linkMade]: who can open it and when it ends are settled, and only the wait for it is tried again.
  Widget _form(BuildContext context, String? error, {required bool linkMade}) {
    final text = Theme.of(context).textTheme;
    return Column(
      mainAxisSize: MainAxisSize.min,
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        if (!linkMade) ...[
          Text('Who can open it', style: text.titleSmall),
          const SizedBox(height: Space.x2),
          Wrap(
            spacing: Space.x2,
            children: [
              for (final value in _rules.offered)
                ChoiceChip(
                  label: Text(_audiences[value]!.$1),
                  selected: _audience == value,
                  onSelected: (_) => setState(() => _chosen = value),
                ),
            ],
          ),
          if (_audience == 'people') ...[
            const SizedBox(height: Space.x2),
            TextField(
              controller: _emails,
              keyboardType: TextInputType.emailAddress,
              autocorrect: false,
              minLines: 1,
              maxLines: 4,
              decoration: const InputDecoration(
                labelText: 'Emails',
                hintText: 'ana@company.com, *@company.com',
                helperText:
                    'They sign in with a verified email. With nobody listed, only you can open it.',
                helperMaxLines: 3,
              ),
            ),
            const SizedBox(height: Space.x2),
          ],
          if (_rules.signIn)
            Text(
              'Anyone with the link: in Pro, or on your own edge.',
              style: text.bodySmall?.copyWith(
                color: Theme.of(context).colorScheme.onSurfaceVariant,
              ),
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
          const SizedBox(height: Space.x3),
          Text(
            '${widget.listed ? 'It opens as a page that lists the files and downloads them all as a zip.' : 'Web pages, Markdown, PDFs and images open in the browser; other files download.'}'
            ' $_alias serves it while the link lasts.',
            style: text.bodySmall?.copyWith(
              color: Theme.of(context).colorScheme.onSurfaceVariant,
            ),
          ),
        ],
        if (error != null) ...[
          if (!linkMade) const SizedBox(height: Space.x3),
          Semantics(
            liveRegion: true,
            child: Text(
              error,
              style: text.bodyMedium?.copyWith(
                color: Theme.of(context).colorScheme.error,
              ),
            ),
          ),
        ],
      ],
    );
  }

  Widget _done(BuildContext context, ShareLink link) {
    final cs = Theme.of(context).colorScheme;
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
            switch (link.access) {
              'anyone' => 'Anyone with the link can open it',
              'people' => 'Only you and the people you added can open it',
              'team' => 'Team members you give access can open it',
              'rules' =>
                'Its owner can open it, and whoever an access rule allows',
              _ => 'Only you can open it',
            },
            if (expires != null) expiryText(expires, DateTime.now()),
          ].join(' · '),
          style: text.bodySmall?.copyWith(color: cs.onSurfaceVariant),
        ),
      ],
    );
  }
}
