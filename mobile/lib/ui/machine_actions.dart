import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../state/errors.dart';
import '../theme/space.dart';
import '../widgets/copy.dart';
import '../widgets/reason_card.dart';
import 'browser_sheet.dart';
import 'format.dart';
import 'machine_detail_screen.dart';
import 'machine_row.dart';
import 'terminal/terminal_screen.dart';

/// A tap on a machine: its page, as the console's machine page. A terminal opens from that page's New terminal or Terminals tab.
void openMachine(BuildContext context, Machine machine) =>
    openDetails(context, machine);

Future<void> openTerminal(
  BuildContext context,
  Machine machine, {
  String? sessionId,
  bool newSession = false,
}) => Navigator.of(context).push(
  MaterialPageRoute<void>(
    builder: (_) => TerminalScreen(
      machineId: machine.id,
      sessionId: sessionId,
      newSession: newSession,
    ),
  ),
);

Future<void> openDetails(BuildContext context, Machine machine) =>
    Navigator.of(context).push(
      MaterialPageRoute<void>(
        builder: (_) => MachineDetailScreen(machineId: machine.id),
      ),
    );

/// Picks files and sends them to [machine]; says why instead when it cannot take them.
Future<void> sendFilesTo(BuildContext context, Machine machine) async {
  if (!machine.filesReady) return showWhyBlocked(context, machine, files: true);
  final models = AppScope.of(context);
  try {
    final files = await models.files.pick();
    if (files.isEmpty || !context.mounted) return;
    await models.files.send(machine, files);
    if (context.mounted) showMessage(context, 'Sending to ${machine.alias}');
  } catch (e) {
    if (context.mounted) showMessage(context, errorText(e));
  }
}

/// What stops [machine] from opening a terminal or taking files, and what the person can do about it.
Future<void> showWhyBlocked(
  BuildContext context,
  Machine machine, {
  required bool files,
}) {
  final why = files ? machine.filesWhy : machine.terminalWhy;
  final text = blockedText(
    machine,
    why,
    what: files ? 'files' : 'terminal',
    workspace: AppScope.of(context).workspace.current,
  );
  return showModalBottomSheet<void>(
    context: context,
    builder: (sheet) => Padding(
      padding: const EdgeInsets.fromLTRB(Space.x4, 0, Space.x4, Space.x6),
      child: ReasonCard(
        icon: why == Blocked.offline ? Icons.cloud_off : Icons.lock_outline,
        title: text.title,
        fix: text.fix,
        action: Align(
          alignment: Alignment.centerLeft,
          child: OutlinedButton(
            onPressed: () => Navigator.of(sheet).pop(),
            child: const Text('Close'),
          ),
        ),
      ),
    ),
  );
}

/// Runs a ⋮-menu action on [machine].
Future<void> runMachineAction(
  BuildContext context,
  Machine machine,
  MachineAction action,
) async {
  switch (action) {
    case MachineAction.terminal:
      if (machine.terminalReady) {
        await openTerminal(context, machine);
      } else {
        await showWhyBlocked(context, machine, files: false);
      }
    case MachineAction.newTerminal:
      // The console's New terminal: a new shell, a new tab in this machine's terminal tabs, never a session that was
      // already there.
      if (machine.terminalReady) {
        await openTerminal(context, machine, newSession: true);
      } else {
        await showWhyBlocked(context, machine, files: false);
      }
    case MachineAction.browser:
      await showBrowserSheet(context, machine);
    case MachineAction.files:
      await sendFilesTo(context, machine);
    case MachineAction.details:
      await openDetails(context, machine);
    case MachineAction.copyName:
      final name = machine.dnsName ?? machine.address;
      if (name != null) copyText(context, name, 'name');
  }
}
