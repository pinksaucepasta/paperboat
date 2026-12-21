import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../theme/app_theme.dart';
import '../theme/space.dart';
import '../widgets/device_icon.dart';
import '../widgets/status_dot.dart';
import '../widgets/tap_row.dart';
import 'format.dart';

/// What the ⋮ menu (and a long press) offers on a machine.
enum MachineAction { terminal, browser, files, details, changeIcon, copyName }

/// A machine's name with its status dot after it (green connected, grey offline). The dot says Connected or Offline to
/// a screen reader, and when it was last seen on a long press. One look wherever machines are listed.
class MachineName extends StatelessWidget {
  const MachineName(this.machine, {super.key});

  final Machine machine;

  @override
  Widget build(BuildContext context) {
    return Row(
      children: [
        Flexible(
          child: Text(
            machine.alias,
            maxLines: 1,
            overflow: TextOverflow.ellipsis,
            style: Theme.of(context).textTheme.titleMedium,
          ),
        ),
        const SizedBox(width: Space.x2),
        Tooltip(
          message: machineStatus(machine, DateTime.now()),
          child: Semantics(
            label: machine.online ? 'Connected' : 'Offline',
            child: StatusDot(on: machine.online),
          ),
        ),
      ],
    );
  }
}

/// A machine: tap opens its terminal at once (ConnectBot, Termius); the ⋮ menu or a long press holds the rest
/// (Tailscale). The leading tile says a terminal is ready; a line under the name says why one is not.
class MachineRow extends StatefulWidget {
  const MachineRow({
    super.key,
    required this.machine,
    required this.onTap,
    required this.onAction,
    this.openTerminals = 0,
  });

  final Machine machine;
  final VoidCallback onTap;
  final void Function(MachineAction action) onAction;

  /// Terminals open on this device for the machine.
  final int openTerminals;

  @override
  State<MachineRow> createState() => _MachineRowState();
}

class _MachineRowState extends State<MachineRow> {
  final _menu = GlobalKey<PopupMenuButtonState<MachineAction>>();

  @override
  Widget build(BuildContext context) {
    final machine = widget.machine;
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    final muted = text.bodyMedium?.copyWith(color: cs.onSurfaceVariant);
    final ready = machine.terminalReady;
    final name = machine.dnsName ?? machine.address;
    final why = machine.online ? blockedWord(machine.terminalWhy) : null;
    final mono = AppText.mono(size: 13).copyWith(color: cs.onSurfaceVariant);
    return Semantics(
      hint: ready ? 'Opens terminal' : 'Opens details',
      child: TapRow(
        onTap: widget.onTap,
        onLongPress: () => _menu.currentState?.showButtonMenu(),
        minHeight: 72,
        child: Row(
          children: [
            // One look for every machine, whatever its state: the icon is its device type, and whether it is
            // online is the dot after its name.
            CircleAvatar(
              backgroundColor: cs.surfaceContainerHighest,
              foregroundColor: cs.onSurfaceVariant,
              child: DeviceIcon(machine.deviceType),
            ),
            const SizedBox(width: Space.x3),
            Expanded(
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  MachineName(machine),
                  if (machine.dnsName != null)
                    Text(
                      machine.dnsName!,
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: mono,
                    ),
                  if (machine.address != null)
                    Text(
                      machine.address!,
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: mono,
                    ),
                  // A machine waiting for approval or revoked is not "offline": the dot cannot say so.
                  if (machine.state == 'pending' || machine.state == 'revoked')
                    Text(machineStatus(machine, DateTime.now()), style: muted),
                  if (widget.openTerminals > 0)
                    Text(
                      widget.openTerminals == 1
                          ? '1 terminal open'
                          : '${widget.openTerminals} terminals open',
                      style: text.bodyMedium?.copyWith(color: cs.primary),
                    )
                  else if (why != null)
                    Text(why, style: muted?.copyWith(color: cs.warning))
                  else if (machine.shared)
                    Text('Shared with you', style: muted),
                ],
              ),
            ),
            PopupMenuButton<MachineAction>(
              key: _menu,
              tooltip: 'Actions for ${machine.alias}',
              icon: const Icon(Icons.more_vert),
              onSelected: widget.onAction,
              itemBuilder: (context) => [
                const PopupMenuItem(
                  value: MachineAction.terminal,
                  child: Text('Open terminal'),
                ),
                const PopupMenuItem(
                  value: MachineAction.browser,
                  child: Text('Open in browser'),
                ),
                const PopupMenuItem(
                  value: MachineAction.files,
                  child: Text('Send files'),
                ),
                const PopupMenuItem(
                  value: MachineAction.details,
                  child: Text('Details'),
                ),
                if (machine.canManage)
                  const PopupMenuItem(
                    value: MachineAction.changeIcon,
                    child: Text('Change icon'),
                  ),
                if (name != null)
                  const PopupMenuItem(
                    value: MachineAction.copyName,
                    child: Text('Copy name'),
                  ),
              ],
            ),
          ],
        ),
      ),
    );
  }
}
