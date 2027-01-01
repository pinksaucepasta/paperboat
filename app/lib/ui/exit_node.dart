import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../state/errors.dart';
import '../theme/space.dart';
import '../widgets/copy.dart';
import '../widgets/nav_row.dart';
import '../widgets/sheets.dart';
import '../widgets/states.dart';
import '../widgets/status_dot.dart';

/// Which machine every app's traffic leaves through, or none. A tap chooses, while the VPN is on; until then the
/// remembered choice shows greyed.
class ExitNodeRow extends StatelessWidget {
  const ExitNodeRow({super.key, this.half = false});

  /// Home: a card as half a row, beside the VPN switch (which says a blocked exit node's sentence below both).
  final bool half;

  @override
  Widget build(BuildContext context) {
    final vpn = AppScope.of(context).vpn;
    return ListenableBuilder(
      listenable: vpn,
      builder: (context, _) {
        final exit = vpn.state.exit;
        final cs = Theme.of(context).colorScheme;
        final on = vpn.state.phase == VpnPhase.on;
        final blocked = exit != null && !exit.active && on;
        final grey = on ? null : cs.onSurface.withValues(alpha: 0.38);
        if (half) return _half(context, exit, on: on, grey: grey);
        final row = NavRow(
          icon: Icons.alt_route,
          iconColor: blocked ? cs.error : grey,
          title: 'Exit node',
          titleColor: grey,
          subtitle: exit == null
              ? 'None'
              : on
              ? exitWord(exit)
              : exit.alias,
          subtitleColor: blocked ? cs.error : grey,
          onTap: on ? () => _choose(context) : null,
        );
        return on ? row : _saysUnavailable(on: false, child: row);
      },
    );
  }

  /// One item to a screen reader, which hears why it cannot be tapped.
  Widget _saysUnavailable({required bool on, required Widget child}) =>
      MergeSemantics(
        child: Semantics(
          button: true,
          enabled: on,
          hint: on ? null : 'Unavailable until the VPN is on',
          child: child,
        ),
      );

  /// No chevron, and the icon on the title's line: the value gets the card's whole width. It is the machine's name
  /// alone, which "Through " would cut at large text.
  Widget _half(
    BuildContext context,
    ExitNode? exit, {
    required bool on,
    required Color? grey,
  }) {
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    final blocked = exit != null && !exit.active && on;
    final quiet = blocked ? cs.error : grey ?? cs.onSurfaceVariant;
    return Card(
      color: cs.surfaceContainerHighest,
      elevation: 0,
      clipBehavior: Clip.antiAlias,
      semanticContainer: false,
      margin: EdgeInsets.zero,
      child: _saysUnavailable(
        on: on,
        child: InkWell(
          onTap: on ? () => _choose(context) : null,
          child: Padding(
            padding: const EdgeInsets.all(Space.x3),
            child: Column(
              mainAxisAlignment: MainAxisAlignment.center,
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Row(
                  children: [
                    Icon(Icons.alt_route, size: 20, color: quiet),
                    const SizedBox(width: Space.x2),
                    Flexible(
                      child: Text(
                        'Exit node',
                        maxLines: 1,
                        overflow: TextOverflow.ellipsis,
                        style: text.titleMedium?.copyWith(color: grey),
                      ),
                    ),
                  ],
                ),
                Text(
                  exit?.alias ?? 'None',
                  maxLines: 1,
                  overflow: TextOverflow.ellipsis,
                  style: text.bodyMedium?.copyWith(color: quiet),
                ),
              ],
            ),
          ),
        ),
      ),
    );
  }
}

String exitWord(ExitNode exit) => switch (exit.state) {
  'active' => 'Through ${exit.alias}',
  'offline' => '${exit.alias} is offline. Internet traffic is blocked.',
  _ => 'You can’t use ${exit.alias} any more. Internet traffic is blocked.',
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
  Widget build(BuildContext context) {
    final vpn = AppScope.of(context).vpn;
    return ListenableBuilder(
      listenable: vpn,
      builder: (context, _) => _list(on: vpn.state.phase == VpnPhase.on),
    );
  }

  Widget _list({required bool on}) => FutureBuilder<ExitNodes>(
    future: _nodes,
    builder: (context, snapshot) {
      if (snapshot.hasError) {
        return LoadError(
          what: 'exit nodes',
          message: errorText(snapshot.error!),
          onRetry: () =>
              setState(() => _nodes = AppScope.read(context).core.exitNodes()),
        );
      }
      final nodes = snapshot.data;
      if (nodes == null) {
        return Center(
          heightFactor: 1,
          child: Padding(
            padding: Space.list(context),
            child: const CircularProgressIndicator(),
          ),
        );
      }
      return ListView(
        controller: widget.controller,
        shrinkWrap: true,
        padding: Space.list(context),
        children: [
          Padding(
            padding: const EdgeInsets.fromLTRB(Space.x4, 0, Space.x4, Space.x2),
            child: Text(
              nodes.machines.isEmpty
                  ? 'No machine is offered to you as an exit node. Its manager can offer it in the console or with pb exit offer.'
                  : 'While the VPN is on, every app reaches the internet through the machine you choose. '
                        'Some calls and games need UDP, which it does not carry.',
            ),
          ),
          ListTile(
            enabled: on,
            title: const Text('None'),
            subtitle: const Text('Use this phone’s own network'),
            trailing: nodes.selected == null ? const Icon(Icons.check) : null,
            onTap: () => _set(''),
          ),
          for (final m in nodes.machines)
            ListTile(
              enabled: on,
              title: DotName(
                m.alias,
                state: m.online ? 'Online' : 'Offline',
                on: m.online,
                letters: DotLetters.small,
                style: Theme.of(context).textTheme.bodyLarge,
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
