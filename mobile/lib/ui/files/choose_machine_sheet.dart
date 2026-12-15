import 'package:material_ui/material_ui.dart';

import '../../core/models.dart';
import '../../state/app_models.dart';
import '../../state/errors.dart';
import '../../theme/tokens.dart';
import '../../widgets/copy.dart';
import '../../widgets/status_dot.dart';
import '../../widgets/tap_row.dart';

String _filesWord(List<LocalFile> files) =>
    files.length == 1 ? files.first.name : '${files.length} files';

/// Asks which machine gets [files], then starts the transfer. Only machines that can receive are listed.
Future<void> chooseMachineAndSend(BuildContext context, List<LocalFile> files) {
  final models = AppScope.of(context);
  return showModalBottomSheet<void>(
    context: context,
    isScrollControlled: true,
    useSafeArea: true,
    builder: (sheet) => _ChooseMachine(
      files: files,
      onChosen: (machine) async {
        Navigator.of(sheet).pop();
        try {
          await models.files.send(machine, files);
          if (context.mounted) {
            showMessage(context, 'Sending to ${machine.alias}');
          }
        } catch (e) {
          if (context.mounted) showMessage(context, errorText(e));
        }
      },
    ),
  );
}

class _ChooseMachine extends StatelessWidget {
  const _ChooseMachine({required this.files, required this.onChosen});

  final List<LocalFile> files;
  final void Function(Machine machine) onChosen;

  @override
  Widget build(BuildContext context) {
    final models = AppScope.of(context);
    final text = Theme.of(context).textTheme;
    final t = Tokens.of(context);
    final machines = [
      for (final m in models.machines.machines)
        if (m.canReceiveFiles) m,
    ];
    return Column(
      mainAxisSize: MainAxisSize.min,
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        Padding(
          padding: const EdgeInsets.fromLTRB(Space.x4, 0, Space.x4, Space.x3),
          child: Semantics(
            header: true,
            child: Text(
              'Send ${_filesWord(files)} to',
              style: text.titleMedium,
            ),
          ),
        ),
        if (machines.isEmpty)
          Padding(
            padding: const EdgeInsets.all(Space.x4),
            child: Text(
              'No machine can receive files yet.',
              style: text.bodyMedium?.copyWith(color: t.mutedForeground),
            ),
          )
        else
          Flexible(
            child: ListView(
              shrinkWrap: true,
              children: [
                for (final m in machines)
                  TapRow(
                    onTap: m.online ? () => onChosen(m) : null,
                    child: Row(
                      children: [
                        Expanded(
                          child: Text(
                            m.alias,
                            maxLines: 1,
                            overflow: TextOverflow.ellipsis,
                            style: text.titleMedium?.copyWith(
                              color: m.online ? null : t.mutedForeground,
                            ),
                          ),
                        ),
                        const SizedBox(width: Space.x2),
                        StatusDot(on: m.online),
                        const SizedBox(width: 6),
                        Text(
                          m.online ? 'Connected' : 'Offline',
                          style: text.bodySmall?.copyWith(
                            color: t.mutedForeground,
                          ),
                        ),
                      ],
                    ),
                  ),
              ],
            ),
          ),
        const SizedBox(height: Space.x4),
      ],
    );
  }
}
