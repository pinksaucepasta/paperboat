import 'package:material_ui/material_ui.dart';

import '../../core/models.dart';
import '../../state/app_models.dart';
import '../format.dart';
import '../machine_actions.dart';
import '../machine_picker.dart';

/// One line that says why [m] cannot take files and what to do about it.
String filesReason(Machine m, Workspace? workspace) {
  final text = blockedText(m, m.filesWhy, what: 'files', workspace: workspace);
  return m.filesWhy == Blocked.offline
      ? text.fix
      : '${text.title}. ${text.fix}';
}

/// Asks which machine or phone gets [files], then starts the transfer.
Future<void> chooseMachineAndSend(
  BuildContext context,
  List<LocalFile> files,
) => showMachinePicker(
  context,
  title:
      'Send ${files.length == 1 ? files.first.name : countOf(files.length, 'files')} to',
  files: true,
  onChosen: (machine) => startSending(context, machine, files),
  // Phones belong to the account: a team workspace has none, as in the console.
  onPhone: AppScope.of(context).workspace.current?.kind == 'team'
      ? null
      : (phone) => startSendingToPhone(context, phone, files),
);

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
