import 'package:flutter/material.dart';
import 'package:phosphor_flutter/phosphor_flutter.dart';

import '../core/models.dart';
import '../theme/app_theme.dart';
import '../theme/tokens.dart';
import '../widgets/skeleton.dart';
import '../widgets/status_dot.dart';
import '../widgets/tap_row.dart';
import 'format.dart';

/// Alias, status dot and word, then the name and address in mono. No OS icons.
class MachineRow extends StatelessWidget {
  const MachineRow({super.key, required this.machine, required this.onTap});

  final Machine machine;
  final VoidCallback onTap;

  @override
  Widget build(BuildContext context) {
    final t = Tokens.of(context);
    final text = Theme.of(context).textTheme;
    final muted = text.bodySmall?.copyWith(color: t.mutedForeground);
    final name = machine.dnsName;
    final address = machine.address;
    return Semantics(
      hint: 'Opens machine',
      child: TapRow(
        onTap: onTap,
        child: Row(
          children: [
            Expanded(
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Wrap(
                    crossAxisAlignment: WrapCrossAlignment.center,
                    spacing: Space.x2,
                    children: [
                      Text(
                        machine.alias,
                        style: text.titleMedium,
                        maxLines: 1,
                        overflow: TextOverflow.ellipsis,
                      ),
                      Row(
                        mainAxisSize: MainAxisSize.min,
                        children: [
                          StatusDot(on: machine.online),
                          const SizedBox(width: 6),
                          Text(
                            machineStatus(machine, DateTime.now()),
                            style: muted,
                          ),
                        ],
                      ),
                    ],
                  ),
                  if (name != null)
                    Text(
                      name,
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: AppText.mono().copyWith(color: t.foreground),
                    ),
                  if (address != null)
                    Text(
                      address,
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: AppText.mono(size: 13).copyWith(
                        color: name == null ? t.foreground : t.mutedForeground,
                      ),
                    ),
                  if (machine.shared) Text('Shared with you', style: muted),
                ],
              ),
            ),
            const SizedBox(width: Space.x2),
            PhosphorIcon(
              PhosphorIconsRegular.caretRight,
              size: 18,
              color: t.mutedForeground,
            ),
          ],
        ),
      ),
    );
  }
}

/// A row-shaped placeholder while the list loads: same height, same two lines.
class MachineRowSkeleton extends StatelessWidget {
  const MachineRowSkeleton({super.key, required this.widthFactor});

  final double widthFactor;

  @override
  Widget build(BuildContext context) {
    return TapRow(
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
    );
  }
}
