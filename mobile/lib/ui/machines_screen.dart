import 'dart:async';

import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../state/machines_model.dart';
import '../theme/space.dart';
import '../widgets/animated_keyed_list.dart';
import '../widgets/states.dart';
import 'machine_actions.dart';
import 'machine_row.dart';
import 'vpn_card.dart';

/// The Machines tab: search, pull to refresh, the list, and its empty, loading and error states.
class MachinesScreen extends StatefulWidget {
  const MachinesScreen({super.key});

  @override
  State<MachinesScreen> createState() => _MachinesScreenState();
}

class _MachinesScreenState extends State<MachinesScreen> {
  final _search = TextEditingController();
  Timer? _refresh;

  @override
  void initState() {
    super.initState();
    _search.addListener(() => setState(() {}));
    _refresh = Timer.periodic(
      const Duration(seconds: 30),
      (_) => AppScope.of(context).machines.load(silent: true),
    );
  }

  @override
  void dispose() {
    _refresh?.cancel();
    _search.dispose();
    super.dispose();
  }

  List<Machine> _matches(List<Machine> all) {
    final q = _search.text.trim().toLowerCase();
    if (q.isEmpty) return all;
    return [
      for (final m in all)
        if ('${m.alias} ${m.dnsName ?? ''} ${m.address ?? ''}'
            .toLowerCase()
            .contains(q))
          m,
    ];
  }

  @override
  Widget build(BuildContext context) {
    final models = AppScope.of(context);
    final machines = models.machines;
    return ListenableBuilder(
      listenable: Listenable.merge([machines, models.terminals]),
      builder: (context, _) {
        final showSearch =
            machines.state == LoadState.ready && machines.machines.isNotEmpty;
        return RefreshIndicator(
          onRefresh: machines.load,
          child: CustomScrollView(
            physics: const AlwaysScrollableScrollPhysics(),
            slivers: [
              const SliverToBoxAdapter(child: VpnCard()),
              if (showSearch)
                SliverToBoxAdapter(child: _SearchField(controller: _search)),
              ..._slivers(models),
            ],
          ),
        );
      },
    );
  }

  List<Widget> _slivers(AppModels models) {
    final machines = models.machines;
    switch (machines.state) {
      case LoadState.loading:
        return [
          SliverList.builder(
            itemCount: 5,
            itemBuilder: (_, i) =>
                MachineRowSkeleton(widthFactor: i.isEven ? 1 : 0.8),
          ),
        ];
      case LoadState.failed:
        return [
          SliverFillRemaining(
            hasScrollBody: false,
            child: LoadError(
              what: 'machines',
              message: machines.error,
              onRetry: machines.load,
            ),
          ),
        ];
      case LoadState.ready:
        if (machines.machines.isEmpty) {
          return [
            SliverFillRemaining(
              hasScrollBody: false,
              child: EmptyState(
                icon: Icons.computer_outlined,
                title: 'Add your first machine',
                detail: 'Run one command on a computer to add it.',
                action: OutlinedButton(
                  onPressed: machines.load,
                  child: const Text('Refresh'),
                ),
              ),
            ),
          ];
        }
        final shown = _matches(machines.machines);
        if (shown.isEmpty) {
          return [
            SliverToBoxAdapter(
              child: Padding(
                padding: const EdgeInsets.all(Space.x6),
                child: Text(
                  'No machines match these filters',
                  textAlign: TextAlign.center,
                  style: Theme.of(context).textTheme.bodyMedium?.copyWith(
                    color: Theme.of(context).colorScheme.onSurfaceVariant,
                  ),
                ),
              ),
            ),
          ];
        }
        return [
          AnimatedKeyedSliver<Machine>(
            items: shown,
            idOf: (m) => m.id,
            itemBuilder: (context, m) => MachineRow(
              machine: m,
              openTerminals: models.terminals.tabsFor(m.id).length,
              onTap: () => openMachine(context, m),
              onAction: (a) => runMachineAction(context, m, a),
            ),
          ),
        ];
    }
  }
}

class _SearchField extends StatelessWidget {
  const _SearchField({required this.controller});

  final TextEditingController controller;

  @override
  Widget build(BuildContext context) {
    return Padding(
      padding: const EdgeInsets.fromLTRB(
        Space.x4,
        Space.x2,
        Space.x4,
        Space.x2,
      ),
      child: SearchBar(
        controller: controller,
        hintText: 'Search machines',
        elevation: const WidgetStatePropertyAll(0),
        textInputAction: TextInputAction.search,
        leading: const Icon(Icons.search),
        trailing: [
          if (controller.text.isNotEmpty)
            IconButton(
              tooltip: 'Clear search',
              onPressed: controller.clear,
              icon: const Icon(Icons.close),
            ),
        ],
      ),
    );
  }
}
