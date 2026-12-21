import 'package:material_ui/material_ui.dart';

import '../../core/models.dart';
import '../../state/app_models.dart';
import '../../state/errors.dart';
import '../../state/machines_model.dart';
import '../../theme/space.dart';
import '../../widgets/copy.dart';
import '../../widgets/sheets.dart';
import '../../widgets/status_dot.dart';
import '../../widgets/tap_row.dart';
import '../format.dart';
import 'machine_order.dart';

String _filesWord(List<LocalFile> files) =>
    files.length == 1 ? files.first.name : '${files.length} files';

/// One line that says why [m] cannot take files and what to do about it.
String filesReason(Machine m, Workspace? workspace) {
  final text = blockedText(m, m.filesWhy, what: 'files', workspace: workspace);
  return m.filesWhy == Blocked.offline
      ? text.fix
      : '${text.title}. ${text.fix}';
}

/// Asks which machine gets [files], then starts the transfer. Machines that cannot take files are listed too,
/// greyed, each with why and what to do.
Future<void> chooseMachineAndSend(BuildContext context, List<LocalFile> files) {
  final models = AppScope.of(context);
  return showListSheet<void>(
    context,
    title: 'Send ${_filesWord(files)} to',
    builder: (sheet, controller) => _ChooseMachine(
      files: files,
      controller: controller,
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

class _ChooseMachine extends StatefulWidget {
  const _ChooseMachine({
    required this.files,
    required this.controller,
    required this.onChosen,
  });

  final List<LocalFile> files;
  final ScrollController controller;
  final void Function(Machine machine) onChosen;

  @override
  State<_ChooseMachine> createState() => _ChooseMachineState();
}

class _ChooseMachineState extends State<_ChooseMachine> {
  final _order = MachineOrder();

  @override
  Widget build(BuildContext context) {
    // The list follows the machines: it is asked again right after a switch of workspace, while they load.
    return ListenableBuilder(
      listenable: AppScope.of(context).machines,
      builder: _build,
    );
  }

  Widget _build(BuildContext context, Widget? _) {
    final models = AppScope.of(context);
    final text = Theme.of(context).textTheme;
    final cs = Theme.of(context).colorScheme;
    final all = models.machines.machines;
    final loading = models.machines.state == LoadState.loading;
    final machines = _order.of(all);
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        if (machines.isEmpty)
          Padding(
            padding: const EdgeInsets.all(Space.x4),
            child: Text(
              loading ? 'Loading machines…' : 'No machines yet. Add one first.',
              style: text.bodyMedium?.copyWith(color: cs.onSurfaceVariant),
            ),
          )
        else
          Expanded(
            child: ListView(
              controller: widget.controller,
              children: [
                for (final m in machines)
                  TapRow(
                    minHeight: 64,
                    onTap: m.filesReady ? () => widget.onChosen(m) : null,
                    child: Row(
                      children: [
                        Expanded(
                          child: Column(
                            crossAxisAlignment: CrossAxisAlignment.start,
                            children: [
                              Text(
                                m.alias,
                                maxLines: 1,
                                overflow: TextOverflow.ellipsis,
                                style: text.titleMedium,
                              ),
                              if (!m.filesReady)
                                Text(
                                  filesReason(
                                    m,
                                    AppScope.of(context).workspace.current,
                                  ),
                                  // The problem, in full strength: it is the one thing to read on a row you cannot pick.
                                  style: text.bodySmall?.copyWith(
                                    color: cs.onSurface,
                                  ),
                                ),
                            ],
                          ),
                        ),
                        if (m.filesReady) ...[
                          const SizedBox(width: Space.x2),
                          const StatusDot(on: true),
                          const SizedBox(width: 6),
                          Text(
                            'Connected',
                            style: text.bodySmall?.copyWith(
                              color: cs.onSurfaceVariant,
                            ),
                          ),
                        ],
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
