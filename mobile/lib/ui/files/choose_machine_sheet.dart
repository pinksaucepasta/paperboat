import 'dart:async';

import 'package:material_ui/material_ui.dart';

import '../../core/models.dart';
import '../../state/app_models.dart';
import '../../state/errors.dart';
import '../../widgets/copy.dart';
import '../format.dart';
import '../machine_actions.dart';
import '../machine_picker.dart';
import 'pick_sheet.dart';
import 'remote_inbox.dart';

/// One line that says why [m] cannot take files and what to do about it.
String filesReason(Machine m, Workspace? workspace) {
  final text = blockedText(m, m.filesWhy, what: 'files', workspace: workspace);
  return m.filesWhy == Blocked.offline
      ? text.fix
      : '${text.title}. ${text.fix}';
}

/// Asks which machines and phones get [files], then starts the transfers.
Future<void> chooseMachineAndSend(
  BuildContext context,
  List<LocalFile> files, {
  String? chosen,
}) => showSendPicker(
  context,
  chosen: chosen,
  title: 'Send ${files.length == 1 ? files.first.name : countPicked(files)} to',
  // Phones belong to the account: a team workspace has none, as in the console.
  phones: AppScope.of(context).workspace.current?.kind != 'team',
  onSend: (machines, phones, _) =>
      startSendingToAll(context, machines, phones, files),
);

/// The console's Share files: [files], or what is picked now, go to a machine and one link leads to them.
/// [machine] is the page's own; without it the person chooses, unless only one can hold them.
Future<void> shareNew(
  BuildContext context, {
  Machine? machine,
  List<LocalFile>? files,
}) async {
  final hosts = [
    for (final m
        in machine == null ? AppScope.of(context).machines.machines : [machine])
      if (m.canShare) m,
  ];
  if (hosts.isEmpty) {
    return showMessage(
      context,
      machine == null
          ? 'No machine can host files right now. Bring a machine online to share.'
          : !machine.online
          ? '${machine.alias} cannot host files right now. Bring it online to share.'
          : machine.filesWhy == Blocked.none
          ? '${machine.alias} cannot host files right now.'
          : filesReason(machine, AppScope.of(context).workspace.current),
    );
  }
  final List<LocalFile> chosen;
  try {
    chosen = files ?? await pickFiles(context, action: 'Share');
  } catch (e) {
    if (context.mounted) showMessage(context, errorText(e));
    return;
  }
  if (chosen.isEmpty || !context.mounted) return;
  if (hosts.length == 1) {
    return showShareNewDialog(context, hosts.single, chosen);
  }
  await showMachinePicker(
    context,
    title:
        'Share ${chosen.length == 1 ? chosen.first.name : countPicked(chosen)} from',
    files: true,
    only: (m) => m.canShare,
    onChosen: (m) => unawaited(showShareNewDialog(context, m, chosen)),
  );
}

/// Whose Inbox the Files page shows: this device's or a machine's.
Future<void> chooseInbox(BuildContext context) {
  final files = AppScope.of(context).files;
  return showMachinePicker(
    context,
    title: 'Show the Inbox of',
    files: true,
    selected: files.scope ?? '',
    onThisDevice: () => files.chooseScope(null),
    onChosen: (machine) => files.chooseScope(machine.id),
  );
}
