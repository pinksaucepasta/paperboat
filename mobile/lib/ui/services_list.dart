import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../state/errors.dart';
import '../theme/space.dart';
import '../widgets/address_marks.dart';
import '../widgets/copy.dart';
import '../widgets/section_header.dart';
import '../widgets/states.dart';
import '../widgets/tap_row.dart';
import 'open_url.dart';

/// What [machine] publishes from its network (hosts, and the hosts of published subnets) and its own UDP ports, which no
/// browser opens, each with its name and both IPs. A tap copies one.
class ServicesList extends StatelessWidget {
  const ServicesList({super.key, required this.machine});

  final Machine machine;

  @override
  Widget build(BuildContext context) {
    final services = machine.lanServices;
    if (services.isEmpty && machine.udpAddresses.isEmpty) {
      return const EmptyState(
        icon: Icons.lan_outlined,
        title: 'Nothing published',
        detail: 'Publish a host or subnet on this machine’s network from the console or pb.',
      );
    }
    return ListView(
      padding: const EdgeInsets.symmetric(vertical: Space.x2),
      children: [
        if (machine.udpAddresses.isNotEmpty) const SectionHeader('UDP ports'),
        ..._addresses(
          context,
          computer: machine.udpLocalAddresses,
          phone: machine.udpAddresses,
        ),
        if (machine.udpAddresses.isNotEmpty && services.isNotEmpty)
          const SectionHeader('On its network'),
        for (final s in services)
          if (s.subnet) ...[
            SectionHeader('${s.name} · ${s.target}'),
            if (s.hosts.isEmpty)
              const Padding(
                padding: EdgeInsets.symmetric(horizontal: Space.x4),
                child: Text('No hosts found yet.'),
              ),
            for (final h in s.hosts) _HostRow(service: h),
          ] else
            _HostRow(
              service: s,
              onWake: machine.canManage ? () => _wake(context, s) : null,
            ),
      ],
    );
  }

  Future<void> _wake(BuildContext context, LanService s) async {
    final core = AppScope.of(context).core;
    final messenger = ScaffoldMessenger.of(context);
    try {
      await core.wakeService(s.id);
      showMessageOn(messenger, 'Asked ${machine.alias} to wake ${s.name}');
    } catch (e) {
      showMessageOn(messenger, errorText(e));
    }
  }
}

/// The IP rows of a published thing, the computer's first.
List<Widget> _addresses(
  BuildContext context, {
  String? name,
  required List<String> computer,
  required List<String> phone,
}) {
  final vpnOn = AppScope.of(context).vpn.state.phase == VpnPhase.on;
  final phones = phoneMark(vpnOn: vpnOn);
  return [
    if (name != null)
      CopyRow(label: 'Address', value: name, marks: [phones, computerMark]),
    for (final value in computer)
      CopyRow(label: 'Computer IP', value: value, marks: const [computerMark]),
    for (final value in phone)
      CopyRow(label: 'Phone IP', value: value, marks: [phones]),
  ];
}

class _HostRow extends StatelessWidget {
  const _HostRow({required this.service, this.onWake});

  final LanService service;
  final VoidCallback? onWake;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    final host = service.host;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        TapRow(
          trailing: Row(
            mainAxisSize: MainAxisSize.min,
            children: [
              if (service.opensInBrowser && host != null)
                IconButton(
                  tooltip: 'Open ${service.label} in browser',
                  onPressed: () => openUrl(context, 'https://$host'),
                  icon: const Icon(Icons.public, size: 20),
                ),
              if (onWake != null)
                IconButton(
                  tooltip: 'Wake ${service.label}',
                  onPressed: onWake,
                  icon: const Icon(Icons.power_settings_new, size: 20),
                ),
            ],
          ),
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Text(service.label, maxLines: 1, overflow: TextOverflow.ellipsis),
              Text(
                [
                  service.target,
                  if (service.ports.isNotEmpty) 'ports ${service.ports}',
                ].join(' · '),
                maxLines: 1,
                overflow: TextOverflow.ellipsis,
                style: text.bodySmall?.copyWith(color: cs.onSurfaceVariant),
              ),
            ],
          ),
        ),
        ..._addresses(
          context,
          name: host,
          computer: [?service.localAddress],
          phone: [?service.address],
        ),
      ],
    );
  }
}
