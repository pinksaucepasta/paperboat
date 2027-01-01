import 'package:material_ui/material_ui.dart';

import '../theme/space.dart';
import '../widgets/states.dart';
import 'open_url.dart';
import 'paged_list.dart';
import 'service_sheet.dart';

/// The machine's Services tab: what the console's lists for it, in the rows of the Terminals and Tunnels lists. A tap
/// opens the details, where the addresses and the actions are.
class ServicesList extends StatelessWidget {
  const ServicesList({super.key, required this.model});

  final ServicesModel model;

  @override
  Widget build(BuildContext context) => ListenableBuilder(
    listenable: model,
    builder: (context, _) {
      final services = model.services;
      if (services == null) {
        final failed = model.failed;
        return failed == null
            ? const Center(child: CircularProgressIndicator())
            : LoadError(what: 'services', message: failed, onRetry: model.read);
      }
      if (services.isEmpty) {
        return EmptyState(
          icon: Icons.lan_outlined,
          title: 'No services yet',
          detail: 'Services are set up in the console.',
          action: OutlinedButton(
            onPressed: () => openConsoleServices(context, model.machine.id),
            child: const Text('Open console'),
          ),
        );
      }
      return ListView(
        padding: const EdgeInsets.symmetric(vertical: Space.x2),
        children: [
          for (final s in services)
            ListRow(
              item: ListItem(
                title: s.label,
                icon: serviceTypeIcon(s.kind),
                iconLabel: s.type,
                subtitle: serviceSummary(s),
                subtitleLines: 3,
                state: model.state(s).$1,
                tone: model.state(s).$2,
                onTap: () => showServiceSheet(context, model, s),
              ),
            ),
        ],
      );
    },
  );
}

/// Matches the console's service type icons (console/components/services/service-types.tsx).
IconData serviceTypeIcon(String kind) => switch (kind) {
  'port' || 'host_port' => Icons.web_asset_outlined,
  'host' => Icons.desktop_windows_outlined,
  'subnet' => Icons.lan_outlined,
  _ => Icons.alt_route,
};
