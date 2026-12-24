import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../state/errors.dart';
import '../theme/app_theme.dart';
import '../theme/space.dart';
import '../widgets/address_marks.dart';
import '../widgets/copy.dart';
import '../widgets/section_header.dart';
import '../widgets/states.dart';
import '../widgets/tap_row.dart';
import 'format.dart';
import 'open_url.dart';

/// What [machine] publishes from its network (hosts, and the hosts of published subnets) and its own UDP ports, which no
/// browser opens, each with its name and both IPs. A tap copies one.
class ServicesList extends StatelessWidget {
  const ServicesList({super.key, required this.machine});

  final Machine machine;

  @override
  Widget build(BuildContext context) {
    final services = machine.lanServices;
    if (services.isEmpty &&
        machine.apps.isEmpty &&
        machine.udpAddresses.isEmpty) {
      return EmptyState(
        icon: Icons.lan_outlined,
        title: 'No services yet',
        detail: 'Services are set up in the console.',
        action: OutlinedButton(
          onPressed: () => openConsoleServices(context, machine.id),
          child: const Text('Open console'),
        ),
      );
    }
    return ListView(
      padding: const EdgeInsets.symmetric(vertical: Space.x2),
      children: [
        if (machine.apps.isNotEmpty) const SectionHeader('Apps'),
        for (final app in machine.apps) _AppRow(app),
        if (machine.udpAddresses.isNotEmpty) const SectionHeader('UDP ports'),
        ..._addresses(
          context,
          computer: machine.udpLocalAddresses,
          phone: machine.udpAddresses,
        ),
        if (services.isNotEmpty &&
            (machine.udpAddresses.isNotEmpty || machine.apps.isNotEmpty))
          const SectionHeader('On its network'),
        for (final s in services)
          if (s.subnet) ...[
            SectionHeader('${s.name} · ${s.target}'),
            if (s.hosts.isEmpty)
              const Padding(
                padding: EdgeInsets.symmetric(horizontal: Space.x4),
                child: Text('No devices found yet.'),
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
      showMessageOn(messenger, '${machine.alias} is waking ${s.name}');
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

class _AppRow extends StatelessWidget {
  const _AppRow(this.app);

  final PublishedApp app;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    return TapRow(
      onTap: () => copyText(context, app.host, 'address of ${app.name}'),
      trailing: IconButton(
        tooltip: 'Open ${app.name} in browser',
        // As the browser sheet: https once this phone's certificate is installed.
        onPressed: () => openUrl(
          context,
          browserUrl(
            app.host,
            certInstalled: AppScope.of(context).cert.installed,
          ),
        ),
        icon: const Icon(Icons.public, size: 20),
      ),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Text(app.name, maxLines: 1, overflow: TextOverflow.ellipsis),
          Text(app.host, style: AppText.mono().copyWith(color: cs.onSurface)),
          Text(
            'port ${app.port}',
            style: Theme.of(context).textTheme.bodySmall
                ?.copyWith(color: cs.onSurfaceVariant),
          ),
        ],
      ),
    );
  }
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
                  if (service.ports.isNotEmpty) portsText(service.ports),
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
