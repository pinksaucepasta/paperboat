import 'dart:async';

import 'package:flutter/material.dart';
import 'package:phosphor_flutter/phosphor_flutter.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../state/machines_model.dart';
import '../theme/tokens.dart';
import '../widgets/animated_keyed_list.dart';
import '../widgets/states.dart';
import 'machine_detail_screen.dart';
import 'machine_row.dart';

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

  void _open(Machine machine) => Navigator.of(context).push(
    MaterialPageRoute<void>(
      builder: (_) => MachineDetailScreen(machineId: machine.id),
    ),
  );

  @override
  Widget build(BuildContext context) {
    final machines = AppScope.of(context).machines;
    return ListenableBuilder(
      listenable: machines,
      builder: (context, _) {
        final showSearch =
            machines.state == LoadState.ready && machines.machines.isNotEmpty;
        return Column(
          children: [
            if (showSearch) _SearchField(controller: _search),
            Expanded(
              child: RefreshIndicator(
                onRefresh: machines.load,
                child: CustomScrollView(
                  physics: const AlwaysScrollableScrollPhysics(),
                  slivers: _slivers(machines),
                ),
              ),
            ),
          ],
        );
      },
    );
  }

  List<Widget> _slivers(MachinesModel machines) {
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
                icon: PhosphorIconsRegular.desktop,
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
                  style: Theme.of(context).textTheme.bodyMedium
                      ?.copyWith(color: Tokens.of(context).mutedForeground),
                ),
              ),
            ),
          ];
        }
        return [
          AnimatedKeyedSliver<Machine>(
            items: shown,
            idOf: (m) => m.id,
            itemBuilder: (context, m) =>
                MachineRow(machine: m, onTap: () => _open(m)),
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
    final t = Tokens.of(context);
    return Padding(
      padding: const EdgeInsets.fromLTRB(
        Space.x4,
        Space.x2,
        Space.x4,
        Space.x2,
      ),
      child: TextField(
        controller: controller,
        textInputAction: TextInputAction.search,
        decoration: InputDecoration(
          hintText: 'Search machines',
          filled: true,
          fillColor: t.surface,
          prefixIcon: PhosphorIcon(
            PhosphorIconsRegular.magnifyingGlass,
            size: 20,
            color: t.mutedForeground,
          ),
          suffixIcon: controller.text.isEmpty
              ? null
              : IconButton(
                  tooltip: 'Clear search',
                  onPressed: controller.clear,
                  icon: const PhosphorIcon(PhosphorIconsRegular.x, size: 20),
                ),
          contentPadding: const EdgeInsets.symmetric(vertical: Space.x3),
          border: OutlineInputBorder(
            borderRadius: BorderRadius.circular(Radii.lg),
            borderSide: BorderSide.none,
          ),
          focusedBorder: OutlineInputBorder(
            borderRadius: BorderRadius.circular(Radii.lg),
            borderSide: BorderSide(color: t.brandInk, width: 2),
          ),
        ),
      ),
    );
  }
}
