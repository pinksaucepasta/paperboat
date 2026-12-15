import 'package:material_ui/material_ui.dart';

import '../../theme/icons.dart';

import '../../core/models.dart';
import '../../state/app_models.dart';
import '../../state/errors.dart';
import '../../theme/motion.dart';
import '../../theme/tokens.dart';
import '../../widgets/copy.dart';
import '../format.dart';
import 'file_icon.dart';

String transferWord(Transfer t) => switch (t.phase) {
  TransferPhase.preparing => 'Preparing',
  TransferPhase.sending => 'Sending',
  TransferPhase.waiting => 'Waiting',
  TransferPhase.done => 'Sent',
  TransferPhase.failed => 'Failed',
  TransferPhase.cancelled => 'Cancelled',
};

/// One transfer: file name, where it goes, a progress bar while it runs, Cancel or Retry.
class TransferRow extends StatelessWidget {
  const TransferRow({
    super.key,
    required this.transfer,
    required this.machineName,
  });

  final Transfer transfer;
  final String machineName;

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
    final t = Tokens.of(context);
    final text = Theme.of(context).textTheme;
    final tr = transfer;
    final percent = tr.progress == null ? null : (tr.progress! * 100).round();
    final failedText = tr.phase == TransferPhase.failed && tr.message != null;
    return Container(
      constraints: const BoxConstraints(minHeight: 56),
      padding: const EdgeInsets.only(
        left: Space.x4,
        top: Space.x2,
        bottom: Space.x2,
      ),
      decoration: BoxDecoration(
        border: Border(bottom: BorderSide(color: t.divider)),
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
                    'To $machineName · ${transferWord(tr)}'
                    '${percent == null || tr.phase != TransferPhase.sending ? '' : ' · $percent%'}',
                    style: text.bodySmall?.copyWith(color: t.mutedForeground),
                  ),
                  if (failedText)
                    Text(
                      tr.message!,
                      style: text.bodySmall?.copyWith(color: t.destructive),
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
                          minHeight: 6,
                          borderRadius: BorderRadius.circular(3),
                        ),
                      ),
                    ),
                  ],
                  if (tr.size >= 0 && tr.phase == TransferPhase.done)
                    Text(
                      formatBytes(tr.size),
                      style: text.bodySmall?.copyWith(color: t.mutedForeground),
                    ),
                ],
              ),
            ),
          ),
          if (tr.active)
            IconButton(
              tooltip: 'Cancel transfer',
              onPressed: () => _run(context, () => models.files.cancel(tr.id)),
              icon: const Icon(PhIcons.x, size: 20),
            )
          else if (tr.canRetry)
            IconButton(
              tooltip: 'Retry transfer',
              onPressed: () => _run(context, () => models.files.retry(tr.id)),
              icon: const Icon(PhIcons.arrowClockwise, size: 20),
            )
          else
            const SizedBox(width: Space.x4),
        ],
      ),
    );
  }
}
