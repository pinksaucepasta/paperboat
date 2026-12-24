import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../state/errors.dart';
import '../theme/app_theme.dart';
import '../theme/space.dart';
import '../widgets/copy.dart';
import '../widgets/section_header.dart';
import '../widgets/states.dart';
import '../widgets/tap_row.dart';
import 'format.dart';
import 'open_url.dart';

/// What [machine] publishes from its network (hosts, and the hosts of published subnets) and its own UDP ports, which no
/// browser opens, each with the address that works in every app while the VPN is on. A tap copies it.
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
        title: 'Nothing published',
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
        const Padding(
          padding: EdgeInsets.fromLTRB(Space.x4, Space.x2, Space.x4, Space.x2),
          child: Text('These addresses work in every app while the VPN is on.'),
        ),
        if (machine.apps.isNotEmpty) const SectionHeader('Apps'),
        for (final app in machine.apps) _AppRow(app),
        if (machine.udpAddresses.isNotEmpty) const SectionHeader('UDP ports'),
        for (final address in machine.udpAddresses)
          TapRow(
            onTap: () => copyText(context, address, 'address'),
            child: Text(address, style: AppText.mono()),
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
    final address = service.address;
    final host = service.host;
    return TapRow(
      onTap: address == null
          ? null
          : () => copyText(context, address, 'address of ${service.label}'),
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
            address ?? service.target,
            style: AppText.mono().copyWith(color: cs.onSurface),
          ),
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
    );
  }
}
