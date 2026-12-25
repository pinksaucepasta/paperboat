import 'package:material_ui/material_ui.dart';

import '../../core/models.dart';
import '../../state/app_models.dart';
import '../../state/errors.dart';
import '../../state/files_model.dart';
import '../../theme/motion.dart';
import '../../theme/space.dart';
import '../../widgets/copy.dart';
import '../../widgets/section_header.dart';
import '../format.dart';
import 'file_icon.dart';

String transferWord(Transfer t, {bool download = false}) => switch (t.phase) {
  TransferPhase.preparing => 'Preparing',
  TransferPhase.sending => download ? 'Downloading' : 'Sending',
  TransferPhase.waiting => 'Waiting',
  TransferPhase.done when t.link != null => 'Link ready',
  TransferPhase.done => download ? 'Downloaded' : 'Sent',
  TransferPhase.failed => 'Failed',
  TransferPhase.cancelled => 'Canceled',
};

/// "Transfers", with a way to take the finished ones off the list.
class TransfersHeader extends StatelessWidget {
  const TransfersHeader({super.key, required this.files});

  final FilesModel files;

  @override
  Widget build(BuildContext context) => SectionHeader(
    'Transfers',
    trailing: files.hasEnded
        ? TextButton(
            onPressed: files.clearEnded,
            child: const Text('Clear finished'),
          )
        : null,
  );
}

/// One transfer: file name, where it goes, a progress bar while it runs, Cancel or Retry.
class TransferRow extends StatelessWidget {
  const TransferRow({
    super.key,
    required this.transfer,
    required this.deviceName,
    this.download = false,
  });

  final Transfer transfer;
  final String deviceName;

  /// A file copied from [deviceName]'s Inbox to this device, not a send to it.
  final bool download;

  Future<void> _run(BuildContext context, Future<void> Function() call) async {
    try {
      await call();
    } catch (e) {
      if (context.mounted) showMessage(context, errorText(e));
    }
  }

  @override
  Widget build(BuildContext context) {
    final models = AppScope.of(context);
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    final tr = transfer;
    final percent = tr.progress == null ? null : (tr.progress! * 100).round();
    final failed = tr.phase == TransferPhase.failed;
    // A cancelled transfer says why too ("Switched to Acme; start this transfer again there."), and a finished one where
    // a closed phone's files wait: not errors.
    final note = tr.message != null && !tr.active;
    return Container(
      constraints: const BoxConstraints(minHeight: 56),
      padding: const EdgeInsets.only(
        left: Space.x4,
        top: Space.x2,
        bottom: Space.x2,
      ),
      child: Row(
        children: [
          FileTile(name: tr.name),
          const SizedBox(width: Space.x3),
          Expanded(
            child: MergeSemantics(
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Text(
                    tr.name,
                    maxLines: 1,
                    overflow: TextOverflow.ellipsis,
                    style: text.titleMedium,
                  ),
                  Text(
                    '${download ? 'From' : 'To'} $deviceName · ${transferWord(tr, download: download)}'
                    '${percent == null || tr.phase != TransferPhase.sending ? '' : ' · $percent%'}',
                    style: text.bodySmall?.copyWith(color: cs.onSurfaceVariant),
                  ),
                  if (tr.path != null &&
                      (tr.phase == TransferPhase.sending ||
                          tr.phase == TransferPhase.done))
                    Text(
                      '${tr.path!.label} · end-to-end encrypted',
                      style: text.bodySmall?.copyWith(
                        color: cs.onSurfaceVariant,
                      ),
                    ),
                  if (note)
                    Text(
                      tr.message!,
                      style: text.bodySmall?.copyWith(
                        color: failed ? cs.error : cs.onSurfaceVariant,
                      ),
                    ),
                  if (tr.active) ...[
                    const SizedBox(height: Space.x2),
                    Semantics(
                      value: percent == null ? null : '$percent%',
                      child: AnimatedSwitcher(
                        duration: Motion.of(context, Motion.short3),
                        child: LinearProgressIndicator(
                          key: ValueKey(tr.progress == null),
                          value: tr.progress,
                        ),
                      ),
                    ),
                  ],
                  if (tr.size >= 0 && tr.phase == TransferPhase.done)
                    Text(
                      formatBytes(tr.size),
                      style: text.bodySmall?.copyWith(
                        color: cs.onSurfaceVariant,
                      ),
                    ),
                ],
              ),
            ),
          ),
          if (tr.active)
            IconButton(
              tooltip: 'Cancel transfer',
              onPressed: () => _run(context, () => models.files.cancel(tr.id)),
              icon: const Icon(Icons.close, size: 20),
            )
          else if (tr.canRetry)
            IconButton(
              tooltip: 'Retry transfer',
              onPressed: () => _run(context, () => models.files.retry(tr.id)),
              icon: const Icon(Icons.refresh, size: 20),
            )
          else if (tr.link case final link?)
            IconButton(
              tooltip: 'Copy link',
              onPressed: () => copyText(context, link.url, 'link'),
              icon: const Icon(Icons.content_copy, size: 20),
            )
          else
            const SizedBox(width: Space.x4),
        ],
      ),
    );
  }
}
