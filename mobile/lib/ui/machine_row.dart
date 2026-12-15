import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../theme/app_theme.dart';
import '../theme/space.dart';
import '../widgets/skeleton.dart';
import '../widgets/status_dot.dart';
import '../widgets/tap_row.dart';
import 'format.dart';

/// What the ⋮ menu (and a long press) offers on a machine.
enum MachineAction {
  terminal,
  quickTerminal,
  browser,
  files,
  details,
  copyName,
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
    final muted = text.bodySmall?.copyWith(color: cs.onSurfaceVariant);
    final ready = machine.terminalReady;
    final name = machine.dnsName ?? machine.address;
    final why = machine.online ? blockedWord(machine.terminalWhy) : null;
    return Semantics(
      hint: ready ? 'Opens terminal' : 'Opens details',
      child: TapRow(
        onTap: widget.onTap,
        onLongPress: () => _menu.currentState?.showButtonMenu(),
        minHeight: 72,
        child: Row(
          children: [
            CircleAvatar(
              backgroundColor: ready
                  ? cs.primaryContainer
                  : cs.surfaceContainerHighest,
              foregroundColor: ready
                  ? cs.onPrimaryContainer
                  : cs.onSurfaceVariant,
              child: const Icon(Icons.terminal),
            ),
            const SizedBox(width: Space.x3),
            Expanded(
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Text(
                    machine.alias,
                    maxLines: 1,
                    overflow: TextOverflow.ellipsis,
                    style: text.titleMedium,
                  ),
                  Wrap(
                    crossAxisAlignment: WrapCrossAlignment.center,
                    spacing: Space.x2,
                    children: [
                      Row(
                        mainAxisSize: MainAxisSize.min,
                        children: [
                          StatusDot(on: machine.online),
                          const SizedBox(width: 6),
                          Flexible(
                            child: Text(
                              machineStatus(machine, DateTime.now()),
                              style: muted,
                            ),
                          ),
                        ],
                      ),
                      if (machine.platform.isNotEmpty) ...[
                        Text('·', style: muted),
                        Text(platformName(machine.platform), style: muted),
                      ],
                    ],
                  ),
                  if (name != null)
                    Text(
                      name,
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: AppText.mono(size: 13)
                          .copyWith(color: cs.onSurfaceVariant),
                    ),
                  if (widget.openTerminals > 0)
                    Text(
                      widget.openTerminals == 1
                          ? '1 terminal open'
                          : '${widget.openTerminals} terminals open',
                      style: text.bodySmall?.copyWith(color: cs.primary),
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
                  value: MachineAction.quickTerminal,
                  child: Text('Quick terminal'),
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

/// A row-shaped placeholder while the list loads: same height, same lines.
class MachineRowSkeleton extends StatelessWidget {
  const MachineRowSkeleton({super.key, required this.widthFactor});

  final double widthFactor;

  @override
  Widget build(BuildContext context) {
    return TapRow(
      minHeight: 72,
      child: Row(
        children: [
          const Skeleton(width: 40, height: 40),
          const SizedBox(width: Space.x3),
          Expanded(
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                FractionallySizedBox(
                  widthFactor: 0.4 * widthFactor,
                  child: const Skeleton(height: 16),
                ),
                const SizedBox(height: Space.x2),
                FractionallySizedBox(
                  widthFactor: 0.6 * widthFactor,
                  child: const Skeleton(height: 14),
                ),
              ],
            ),
          ),
        ],
      ),
    );
  }
}
