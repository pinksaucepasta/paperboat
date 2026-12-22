import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../state/errors.dart';
import '../theme/space.dart';
import '../widgets/copy.dart';
import '../widgets/sheets.dart';
import '../widgets/states.dart';
import '../widgets/status_dot.dart';

/// Under the VPN switch: which machine every app's traffic leaves through, or none. A tap chooses.
class ExitNodeRow extends StatelessWidget {
  const ExitNodeRow({super.key});

  @override
  Widget build(BuildContext context) {
    final vpn = AppScope.of(context).vpn;
    return ListenableBuilder(
      listenable: vpn,
      builder: (context, _) {
        final exit = vpn.state.exit;
        final cs = Theme.of(context).colorScheme;
        final blocked =
            exit != null && !exit.active && vpn.state.phase == VpnPhase.on;
        return ListTile(
          leading: Icon(
            Icons.alt_route,
            color: blocked ? cs.error : cs.onSurfaceVariant,
          ),
          title: const Text('Exit node'),
          subtitle: Text(
            exit == null ? 'None' : exitWord(exit),
            style: blocked ? TextStyle(color: cs.error) : null,
          ),
          trailing: const Icon(Icons.chevron_right),
          onTap: () => _choose(context),
        );
      },
    );
  }
}

String exitWord(ExitNode exit) => switch (exit.state) {
  'active' => 'Through ${exit.alias}',
  'offline' => '${exit.alias} is offline. Internet traffic is blocked.',
  _ =>
    'You can’t use ${exit.alias} any more. Internet traffic is blocked.',
};

Future<void> _choose(BuildContext context) => showListSheet<void>(
  context,
  title: 'Exit node',
  builder: (context, controller) => _Choices(controller: controller),
);

class _Choices extends StatefulWidget {
  const _Choices({required this.controller});

  final ScrollController controller;

  @override
  State<_Choices> createState() => _ChoicesState();
}

class _ChoicesState extends State<_Choices> {
  late Future<ExitNodes> _nodes = AppScope.read(context).core.exitNodes();

  Future<void> _set(String machineId) async {
    final models = AppScope.read(context);
    final messenger = ScaffoldMessenger.of(context);
    models.haptics.selection();
    Navigator.of(context).pop();
    try {
      models.vpn.set(await models.core.setExitNode(machineId));
    } catch (e) {
      showMessageOn(messenger, errorText(e));
    }
  }

  @override
  Widget build(BuildContext context) => FutureBuilder<ExitNodes>(
    future: _nodes,
    builder: (context, snapshot) {
      if (snapshot.hasError) {
        return LoadError(
          what: 'exit nodes',
          message: errorText(snapshot.error!),
          onRetry: () => setState(
            () => _nodes = AppScope.read(context).core.exitNodes(),
          ),
        );
      }
      final nodes = snapshot.data;
      if (nodes == null) {
        return const Center(child: CircularProgressIndicator());
      }
      return ListView(
        controller: widget.controller,
        children: [
          Padding(
            padding: const EdgeInsets.fromLTRB(
              Space.x4,
              0,
              Space.x4,
              Space.x2,
            ),
            child: Text(
              nodes.machines.isEmpty
                  ? 'No machine is offered to you as an exit node. Its manager can offer it in the console or with pb exit offer.'
                  : 'While the VPN is on, every app reaches the internet through the machine you choose. '
                        'Some calls and games need UDP, which it does not carry.',
            ),
          ),
          ListTile(
            title: const Text('None'),
            subtitle: const Text('Use this phone’s own network'),
            trailing: nodes.selected == null ? const Icon(Icons.check) : null,
            onTap: () => _set(''),
          ),
          for (final m in nodes.machines)
            ListTile(
              title: Text(m.alias),
              subtitle: Row(
                children: [
                  StatusDot(on: m.online),
                  const SizedBox(width: Space.x2),
                  Text(m.online ? 'Online' : 'Offline'),
                ],
              ),
              trailing: nodes.selected?.id == m.id
                  ? const Icon(Icons.check)
                  : null,
              onTap: () => _set(m.id),
            ),
        ],
      );
    },
  );
}
