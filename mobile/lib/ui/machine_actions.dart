import 'package:material_ui/material_ui.dart';

import '../core/files_models.dart';
import '../core/models.dart';
import '../state/app_models.dart';
import '../state/errors.dart';
import '../theme/space.dart';
import '../widgets/copy.dart';
import '../widgets/reason_card.dart';
import '../widgets/sheets.dart';
import 'files/choose_machine_sheet.dart';
import 'files/pick_sheet.dart';
import 'format.dart';
import 'machine_detail_screen.dart';
import 'machine_info.dart';
import 'machine_picker.dart';
import 'machine_row.dart';
import 'open_url.dart';
import 'terminal/terminal_screen.dart';

/// Opens [machine]'s terminals: [sessionId], or else a new one.
Future<void> openTerminal(
  BuildContext context,
  Machine machine, {
  String? sessionId,
  String name = '',
  bool named = false,
}) async {
  final lists = AppScope.of(context).lists;
  await Navigator.of(context).push(
    MaterialPageRoute<void>(
      builder: (_) => TerminalScreen(
        machineId: machine.id,
        sessionId: sessionId,
        name: name,
        named: named,
        newSession: sessionId == null,
      ),
    ),
  );
  // What was opened, renamed or closed there shows in the lists behind it.
  lists.refresh({'terminals'});
}

/// New terminal from a place that names no machine: asks which, unless only one can open one.
Future<void> newTerminal(BuildContext context) async {
  final ready = AppScope.of(context).machines.machines
      .where((m) => m.terminalReady)
      .toList();
  if (ready.length == 1) {
    return openTerminal(context, ready.single);
  }
  await showMachinePicker(
    context,
    title: 'New terminal on',
    files: false,
    onChosen: (m) => openTerminal(context, m),
  );
}

/// A tap on a machine: its page, as the console's machine page. A phone hosts nothing, so its details are all there is.
Future<void> openMachine(BuildContext context, Machine machine) =>
    machine.phone != null
    ? showMachineDetails(context, machine)
    : Navigator.of(context).push(
        MaterialPageRoute<void>(
          builder: (_) => MachineDetailScreen(machineId: machine.id),
        ),
      );

/// Sends [files] to [machine] and says so, with a way to the progress; true when the transfer started.
Future<bool> startSending(
  BuildContext context,
  Machine machine,
  List<LocalFile> files,
) async {
  final models = AppScope.of(context);
  final messenger = ScaffoldMessenger.of(context);
  try {
    await models.files.send(machine, files);
    showMessageOn(messenger, 'Sending to ${machine.alias}');
    return true;
  } catch (e) {
    showMessageOn(messenger, errorText(e));
    return false;
  }
}

/// [startSending] to another phone of the account.
Future<void> startSendingToPhone(
  BuildContext context,
  Phone phone,
  List<LocalFile> files,
) async {
  final models = AppScope.of(context);
  final messenger = ScaffoldMessenger.of(context);
  try {
    await models.files.sendToPhone(phone, files);
    showMessageOn(messenger, 'Sending to ${phone.name}');
  } catch (e) {
    showMessageOn(messenger, errorText(e));
  }
}

/// Sends [files] to every one of [machines] and [phones]: one that is refused does not stop the others.
Future<void> startSendingToAll(
  BuildContext context,
  List<Machine> machines,
  List<Phone> phones,
  List<LocalFile> files,
) async {
  final model = AppScope.of(context).files;
  final messenger = ScaffoldMessenger.of(context);
  final later = [
    for (final m in machines)
      if (!m.filesReady) m,
  ];
  final names = [
    for (final m in machines) m.alias,
    for (final p in phones) p.name,
  ];
  final sends = <(List<String>, Future<void> Function())>[
    for (final m in machines)
      if (m.filesReady) ([m.alias], () => model.send(m, files)),
    // Together: the files go to the machine that sends them on once.
    if (later.isNotEmpty)
      ([for (final m in later) m.alias], () => model.sendLater(later, files)),
    for (final p in phones) ([p.name], () => model.sendToPhone(p, files)),
  ];
  final refused = <String>[];
  Object? why;
  for (final (to, send) in sends) {
    try {
      await send();
    } catch (e) {
      refused.addAll(to);
      why ??= e;
    }
  }
  final started = names.length - refused.length;
  showMessageOn(
    messenger,
    [
      if (started > 0)
        'Sending to ${names.length == 1 ? names.single : countOf(started, 'machines')}',
      if (why != null)
        names.length == 1
            ? errorText(why)
            : 'Not sent to ${refused.join(', ')}: ${errorText(why)}',
    ].join('. '),
  );
}

/// Picks files and sends them to [machine]; says why instead when it cannot take them. True when a transfer started.
Future<bool> sendFilesTo(BuildContext context, Machine machine) async {
  final toPhone = machine.phone != null; // a closed phone gets them later
  final models = AppScope.of(context);
  final later = machine.canReceiveLater && models.machines.canHold;
  if (!toPhone && !machine.filesReady && !later) {
    await showWhyBlocked(context, machine, files: true);
    return false;
  }
  if (toPhone && !models.machines.canHold) {
    await showReason(context, noMachineToHold(machine.alias));
    return false;
  }
  try {
    final files = await pickFiles(context);
    if (files.isEmpty || !context.mounted) return false;
    if (!toPhone && !machine.filesReady) {
      // The sheet says what keeps them until the machine is back.
      await chooseMachineAndSend(context, files, chosen: machine.id);
      return false;
    }
    if (toPhone) {
      await startSendingToPhone(
        context,
        Phone(id: machine.id, name: machine.alias, online: machine.online),
        files,
      );
      return true;
    }
    return await startSending(context, machine, files);
  } catch (e) {
    if (context.mounted) showMessage(context, errorText(e));
    return false;
  }
}

/// What stops [machine] from opening a terminal or taking files, and what the person can do about it.
class WhyBlocked extends StatelessWidget {
  const WhyBlocked({super.key, required this.machine, required this.files});

  final Machine machine;
  final bool files;

  @override
  Widget build(BuildContext context) {
    final why = files ? machine.filesWhy : machine.terminalWhy;
    final workspace = AppScope.of(context).workspace.current;
    final text = blockedText(
      machine,
      why,
      what: files ? 'files' : 'terminal',
      workspace: workspace,
    );
    return ReasonCard(
      icon: switch (why) {
        Blocked.offline => Icons.cloud_off,
        Blocked.starting => Icons.hourglass_empty,
        _ => Icons.lock_outline,
      },
      title: text.title,
      fix: text.fix,
      action: why != Blocked.notAllowed
          ? null
          : OutlinedButton(
              onPressed: () => openConsole(
                context,
                workspace?.kind == 'team' ? '/team' : '/access',
              ),
              child: const Text('Open console'),
            ),
    );
  }
}

Future<void> showWhyBlocked(
  BuildContext context,
  Machine machine, {
  required bool files,
}) => showReason(context, WhyBlocked(machine: machine, files: files));

/// A sheet with [card], which says why something cannot be done.
Future<void> showReason(BuildContext context, Widget card) => showSheet<void>(
  context,
  builder: (sheet) => SafeArea(
    child: Padding(
      padding: const EdgeInsets.fromLTRB(Space.x4, 0, Space.x4, Space.x6),
      child: card,
    ),
  ),
);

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
    case MachineAction.browser:
      if (!machine.online) {
        await showWhyBlocked(context, machine, files: false);
      } else if (machine.dnsName != null &&
          AppScope.of(context).vpn.state.phase == VpnPhase.on) {
        await openMachinePage(context, machine);
      } else {
        // The details have the button, and turn the VPN on.
        await showMachineDetails(context, machine);
      }
    case MachineAction.files:
      await sendFilesTo(context, machine);
    case MachineAction.share:
      await shareNew(context, machine: machine);
    case MachineAction.details:
      await showMachineDetails(context, machine);
    case MachineAction.copyAddress:
      copyText(context, machine.dnsName!, 'address');
    case MachineAction.copyComputerIp:
      copyText(context, machine.localAddress!, 'computer IP');
    case MachineAction.copyPhoneIp:
      copyText(context, machine.address!, 'app IP');
  }
}
