import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../theme/app_theme.dart';
import '../theme/space.dart';
import '../widgets/copy.dart';
import '../widgets/status_dot.dart';
import 'format.dart';

/// The top of a machine's page: its status in one line, and the console's Details when opened (address, IP, OS,
/// version, owner, workspace, added, last seen, ids). A field the core did not send is left out.
class MachineInfo extends StatelessWidget {
  const MachineInfo({super.key, required this.machine});

  final Machine machine;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    final m = machine;
    final now = DateTime.now();
    final os = [
      if (m.platform.isNotEmpty) platformName(m.platform),
      if (m.architecture != null) m.architecture!,
    ].join(' ');
    return ExpansionTile(
      shape: const Border(),
      collapsedShape: const Border(),
      tilePadding: const EdgeInsets.symmetric(horizontal: Space.x4),
      childrenPadding: const EdgeInsets.only(bottom: Space.x2),
      title: Row(
        children: [
          StatusDot(on: m.online),
          const SizedBox(width: Space.x2),
          Flexible(
            child: Text(
              machineStatus(m, now),
              style: text.bodyLarge,
              overflow: TextOverflow.ellipsis,
            ),
          ),
        ],
      ),
      subtitle: os.isEmpty
          ? null
          : Text(
              os,
              style: text.bodySmall?.copyWith(color: cs.onSurfaceVariant),
            ),
      children: [
        _Field('Owner', m.shared ? 'Shared with you' : 'You'),
        // Where each address opens: the name and the VPN address from this phone (VPN on), the local one only
        // on a computer with Paperboat (it is that computer's loopback).
        if (m.dnsName != null)
          _AddressRow('Address', m.dnsName!, onPhone: true),
        if (m.address != null) _AddressRow('IP', m.address!, onPhone: true),
        if (m.localAddress != null)
          _AddressRow('Local address', m.localAddress!, onPhone: false),
        if (os.isNotEmpty) _Field('OS', os),
        if (m.version != null) _Field('Version', m.version!, mono: true),
        if (m.workspaceRoot != null)
          _Field('Workspace', m.workspaceRoot!, mono: true),
        if (m.enrolledAt != null)
          _Field('Added', relativeTime(m.enrolledAt!, now)),
        if (m.lastSeenAt != null)
          _Field(
            'Last seen',
            m.online ? 'Connected' : relativeTime(m.lastSeenAt!, now),
          ),
        if (m.tags.isNotEmpty) _Field('Tags', m.tags.join(', ')),
        _Field('Machine ID', m.id, copy: true),
        if (m.publicIdentityKey != null)
          _Field('Identity key', m.publicIdentityKey!, copy: true),
      ],
    );
  }
}

class _Field extends StatelessWidget {
  const _Field(this.label, this.value, {this.copy = false, this.mono = false});

  final String label;
  final String value;
  final bool copy;
  final bool mono;

  @override
  Widget build(BuildContext context) {
    if (copy) return CopyRow(label: label, value: value);
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    return Padding(
      padding: const EdgeInsets.symmetric(
        horizontal: Space.x4,
        vertical: Space.x2,
      ),
      child: Align(
        alignment: Alignment.centerLeft,
        child: MergeSemantics(
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Text(
                label,
                style: text.bodySmall?.copyWith(color: cs.onSurfaceVariant),
              ),
              Text(
                value,
                style: mono
                    ? AppText.mono().copyWith(color: cs.onSurface)
                    : text.bodyMedium,
              ),
            ],
          ),
        ),
      ),
    );
  }
}

/// An address with where it opens: [onPhone] ones open from this phone while the VPN is on; the others only from a
/// computer running Paperboat. Tailscale's app sorts its addresses by kind; here the kind is where they work.
class _AddressRow extends StatelessWidget {
  const _AddressRow(this.label, this.value, {required this.onPhone});

  final String label;
  final String value;
  final bool onPhone;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    final models = AppScope.of(context);
    return ListenableBuilder(
      listenable: models.vpn,
      builder: (context, _) {
        final vpnOn = models.vpn.state.phase == VpnPhase.on;
        final works = onPhone && vpnOn;
        final (icon, tag, hint) = !onPhone
            ? (
                Icons.computer,
                'Computer',
                'Opens on a computer with Paperboat, not on this phone',
              )
            : vpnOn
            ? (Icons.smartphone, 'This phone', 'Opens from this phone')
            : (
                Icons.cable,
                'Needs VPN',
                'Opens from this phone once the VPN is on',
              );
        final muted = text.bodySmall?.copyWith(color: cs.onSurfaceVariant);
        return Container(
          constraints: const BoxConstraints(minHeight: 56),
          padding: const EdgeInsets.only(left: Space.x4),
          child: Row(
            children: [
              Expanded(
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    Row(
                      children: [
                        Text(label, style: muted),
                        const SizedBox(width: Space.x2),
                        Tooltip(
                          message: hint,
                          child: Semantics(
                            label: '$label: $hint',
                            excludeSemantics: true,
                            child: Row(
                              mainAxisSize: MainAxisSize.min,
                              children: [
                                Icon(
                                  icon,
                                  size: 14,
                                  color: works ? cs.primary : cs.outline,
                                ),
                                const SizedBox(width: 3),
                                Text(
                                  tag,
                                  style: text.labelSmall?.copyWith(
                                    color: works ? cs.primary : cs.outline,
                                  ),
                                ),
                              ],
                            ),
                          ),
                        ),
                      ],
                    ),
                    Text(
                      value,
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: AppText.mono().copyWith(
                        color: onPhone ? cs.onSurface : cs.onSurfaceVariant,
                      ),
                    ),
                  ],
                ),
              ),
              IconButton(
                tooltip: 'Copy $label',
                onPressed: () => copyText(context, value, label.toLowerCase()),
                icon: const Icon(Icons.content_copy, size: 20),
              ),
            ],
          ),
        );
      },
    );
  }
}
