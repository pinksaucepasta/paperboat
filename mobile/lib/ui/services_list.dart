import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../theme/space.dart';
import '../widgets/section_header.dart';
import '../widgets/states.dart';
import 'open_url.dart';
import 'paged_list.dart';
import 'service_sheet.dart';

/// What [machine] publishes: apps, its own UDP ports, and the hosts and subnet hosts of its network. The rows of the
/// Terminals and Tunnels lists; a tap opens the details, where the addresses and the actions are.
class ServicesList extends StatefulWidget {
  const ServicesList({super.key, required this.machine});

  final Machine machine;

  @override
  State<ServicesList> createState() => _ServicesListState();
}

class _ServicesListState extends State<ServicesList> {
  late final ServicesModel _model;

  Machine get machine => widget.machine;

  @override
  void initState() {
    super.initState();
    _model = ServicesModel(AppScope.read(context).core, machine)..read();
  }

  @override
  void didUpdateWidget(ServicesList old) {
    super.didUpdateWidget(old);
    // The account changed: a machine came or went, or a network card was learned.
    if (!identical(old.machine, machine)) _model.update(machine);
  }

  @override
  void dispose() {
    _model.dispose();
    super.dispose();
  }

  Widget _row(Published p) {
    final (state, tone) = _model.state(p);
    return ListRow(
      item: ListItem(
        title: p.name,
        subtitle: p.summary,
        state: state,
        tone: tone,
        onTap: () => showServiceSheet(context, _model, p),
      ),
    );
  }

  @override
  Widget build(BuildContext context) {
    final services = machine.lanServices;
    if (services.isEmpty && machine.apps.isEmpty && machine.udpPorts.isEmpty) {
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
    return ListenableBuilder(
      listenable: _model,
      builder: (context, _) => ListView(
        padding: const EdgeInsets.symmetric(vertical: Space.x2),
        children: [
          if (machine.apps.isNotEmpty) const SectionHeader('Apps'),
          for (final app in machine.apps) _row(Published.app(app)),
          if (machine.udpPorts.isNotEmpty) const SectionHeader('UDP ports'),
          for (final port in machine.udpPorts)
            _row(Published.udp(machine, port)),
          if (services.isNotEmpty &&
              (machine.udpPorts.isNotEmpty || machine.apps.isNotEmpty))
            const SectionHeader('On its network'),
          for (final s in services)
            if (s.subnet) ...[
              SectionHeader('${s.name} · ${s.target}'),
              if (s.hosts.isEmpty)
                const Padding(
                  padding: EdgeInsets.symmetric(horizontal: Space.x4),
                  child: Text('No devices found yet.'),
                ),
              for (final h in s.hosts) _row(Published.host(h)),
            ] else
              _row(Published.host(s, wakes: true)),
        ],
      ),
    );
  }
}
