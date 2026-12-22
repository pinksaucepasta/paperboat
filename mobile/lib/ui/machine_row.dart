import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../theme/app_theme.dart';
import '../theme/space.dart';
import '../widgets/device_icon.dart';
import '../widgets/status_dot.dart';
import '../widgets/tap_row.dart';
import 'format.dart';

/// What the ⋮ menu (and a long press) offers on a machine.
enum MachineAction {
  terminal,
  browser,
  files,
  details,
  rename,
  changeIcon,
  copyName,
}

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

/// A machine: a tap opens its page, the terminal button its terminal at once (Termius, ConnectBot), and the ⋮ menu or a
/// long press the rest (Tailscale). One line under the name says the one thing worth knowing: why it cannot be used, when
/// it was last seen, or its address.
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

  /// The line under the name and its colour; null for a plain address.
  (String, Color?)? _note(Machine m, ColorScheme cs) {
    if (!m.online || m.state == 'pending' || m.state == 'revoked') {
      return (machineStatus(m, DateTime.now()), null);
    }
    final why = blockedWord(m.terminalWhy);
    return why == null ? null : (why, cs.warning);
  }

  @override
  Widget build(BuildContext context) {
    final machine = widget.machine;
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    final muted = text.bodyMedium?.copyWith(color: cs.onSurfaceVariant);
    final name = machine.dnsName ?? machine.address;
    final note = _note(machine, cs);
    return TapRow(
      onTap: widget.onTap,
      onLongPress: () => _menu.currentState?.showButtonMenu(),
      minHeight: 64,
      trailing: Row(
        mainAxisSize: MainAxisSize.min,
        children: [
          if (machine.terminalReady)
            IconButton(
              tooltip: 'Open terminal on ${machine.alias}',
              onPressed: () => widget.onAction(MachineAction.terminal),
              icon: const Icon(Icons.terminal),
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
              if (machine.canManage) ...const [
                PopupMenuItem(
                  value: MachineAction.rename,
                  child: Text('Rename'),
                ),
                PopupMenuItem(
                  value: MachineAction.changeIcon,
                  child: Text('Change icon'),
                ),
              ],
              if (name != null)
                const PopupMenuItem(
                  value: MachineAction.copyName,
                  child: Text('Copy name'),
                ),
            ],
          ),
        ],
      ),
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
                if (note != null)
                  Text(note.$1, style: muted?.copyWith(color: note.$2))
                else if (name != null)
                  Text(
                    name,
                    maxLines: 1,
                    overflow: TextOverflow.ellipsis,
                    style: AppText.mono(size: 13)
                        .copyWith(color: cs.onSurfaceVariant),
                  ),
                if (widget.openTerminals > 0)
                  Text(
                    '${countOf(widget.openTerminals, 'terminals')} open',
                    style: text.bodyMedium?.copyWith(color: cs.primary),
                  ),
              ],
            ),
          ),
        ],
      ),
    );
  }
}
