import 'package:material_ui/material_ui.dart';

import '../../core/files_models.dart';
import '../../state/app_models.dart';
import '../../state/errors.dart';
import '../../theme/space.dart';
import '../../widgets/copy.dart';
import '../../widgets/tap_row.dart';
import '../format.dart';
import 'choose_machine_sheet.dart';
import 'file_icon.dart';

/// What a row says under a name: what a folder holds or a file's size, when it arrived, who sent it, then [more].
String rowDetails(RemoteFile file, [List<String> more = const []]) => [
  if (file.folder && file.items > 0)
    '${file.items}${file.items >= 1000 ? '+' : ''} ${file.items == 1 ? 'item' : 'items'}'
  else if (!file.folder && formatBytes(file.size).isNotEmpty)
    formatBytes(file.size),
  if (file.receivedAt case final at?) relativeTime(at, DateTime.now()),
  if (file.from.isNotEmpty) 'From ${file.from}',
  ...more,
].join(' · ');

/// One file or folder of an Inbox, this phone's or a machine's. A long press ticks it; while [selecting], so does a tap,
/// and the row has no menu of [actions].
class FileRow extends StatelessWidget {
  const FileRow({
    super.key,
    required this.file,
    required this.details,
    required this.selecting,
    required this.selected,
    required this.onToggle,
    required this.onOpen,
    required this.actions,
  });

  final RemoteFile file;
  final String details;
  final bool selecting;
  final bool selected;
  final VoidCallback onToggle;
  final VoidCallback onOpen;
  final List<(String, VoidCallback)> actions;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    return TapRow(
      onTap: selecting ? onToggle : onOpen,
      onLongPress: onToggle,
      trailing: selecting
          ? null
          : PopupMenuButton<VoidCallback>(
              tooltip: 'Actions for ${file.name}',
              icon: const Icon(Icons.more_vert),
              onSelected: (run) => run(),
              itemBuilder: (context) => [
                for (final (label, run) in actions)
                  PopupMenuItem(value: run, child: Text(label)),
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

/// What can be done with the ticked rows. [shareIcon] is a link for a machine's files, Android's share for this phone's.
class SelectionBar extends StatelessWidget {
  const SelectionBar({
    super.key,
    required this.count,
    required this.onClear,
    required this.shareIcon,
    required this.tooMany,
    required this.onShare,
    this.onShareLink,
    required this.onSend,
    required this.onDelete,
  });

  final int count;
  final VoidCallback onClear;
  final IconData shareIcon;

  /// Why more than [maxTogether] are not shared.
  final String tooMany;
  final VoidCallback onShare;

  /// A link to this phone's files, beside Android's share.
  final VoidCallback? onShareLink;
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
            tooltip: count > maxTogether ? tooMany : 'Share selected files',
            onPressed: count > maxTogether ? null : onShare,
            icon: Icon(shareIcon),
          ),
          if (onShareLink != null)
            IconButton(
              tooltip: count > maxTogether
                  ? 'One link holds at most $maxTogether'
                  : 'Share a link to selected files',
              onPressed: count > maxTogether ? null : onShareLink,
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

/// Says that [what], hidden already, is deleted, everywhere in Files: Undo shows it again, and it is deleted for good
/// when the message goes away or the app leaves the screen, which may be its end.
/// [commit] answers why something could not be deleted.
void deleteWithUndo(
  BuildContext context,
  String what, {
  required VoidCallback undo,
  required Future<String?> Function() commit,
}) {
  final messenger = ScaffoldMessenger.of(context)..removeCurrentSnackBar();
  final app = AppLifecycleListener(onHide: messenger.removeCurrentSnackBar);
  final done = messenger
      .showSnackBar(
        SnackBar(
          content: Text('Deleted $what'),
          persist: false,
          action: SnackBarAction(label: 'Undo', onPressed: undo),
        ),
      )
      .closed
      .then((reason) async {
        app.dispose();
        if (reason == SnackBarClosedReason.action) return;
        String? failed;
        try {
          failed = await commit();
        } catch (e) {
          failed = errorText(e);
        }
        if (failed != null) {
          messenger.showSnackBar(SnackBar(content: Text(failed)));
        }
      });
  AppScope.read(context).files.deleting(done, messenger.removeCurrentSnackBar);
}

/// Runs a call on files received on this phone and says why when it fails.
Future<void> runReceived(
  BuildContext context,
  Future<void> Function() call,
) async {
  try {
    await call();
  } catch (e) {
    if (context.mounted) showMessage(context, errorText(e));
  }
}

/// Offers received files and folders to another app, in Android's share sheet.
Future<void> shareReceived(BuildContext context, List<RemoteFile> files) =>
    runReceived(
      context,
      () => AppScope.read(context).files.share([for (final f in files) f.id]),
    );

/// One link to received files and folders, which a machine gets first, as with files picked on this phone.
Future<void> shareReceivedLink(BuildContext context, List<RemoteFile> files) =>
    runReceived(context, () async {
      final local = await AppScope.read(context).files
          .localFiles([for (final f in files) f.id]);
      if (local.isEmpty || !context.mounted) return;
      await shareNew(context, files: local);
    });

/// Sends received files and folders on, as files picked on this phone are sent.
Future<void> sendReceived(BuildContext context, List<RemoteFile> files) =>
    runReceived(context, () async {
      final local = await AppScope.read(context).files
          .localFiles([for (final f in files) f.id]);
      if (local.isEmpty || !context.mounted) return;
      await chooseMachineAndSend(context, local);
    });
