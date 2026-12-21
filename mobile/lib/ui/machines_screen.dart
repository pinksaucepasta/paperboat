import 'dart:async';

import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../state/machines_model.dart';
import '../theme/space.dart';
import '../widgets/animated_keyed_list.dart';
import '../widgets/async_content.dart';
import '../widgets/row_skeletons.dart';
import '../widgets/section_header.dart';
import '../widgets/states.dart';
import 'machine_actions.dart';
import 'machine_row.dart';
import 'vpn_card.dart';

/// The machine list under the VPN switch: pull to refresh, and its empty, loading and error states. The search text
/// lives in the app bar ([search]), which is the search field. As Tailscale's (PeerHelper.kt nodeSort: by lower-case
/// name, grouped by owner) the list is by name, your machines first and machines shared with you under their own
/// heading; with more than [_filterAbove] machines a row of status filters and the count appear. This device is not a
/// machine in the account's list, so there is no "this device" row to put first.
class MachinesScreen extends StatefulWidget {
  const MachinesScreen({super.key, required this.search});

  final TextEditingController search;

  @override
  State<MachinesScreen> createState() => _MachinesScreenState();
}

enum _Status { all, online, offline }

/// How many machines it takes before the status filters and the count show.
const _filterAbove = 8;

class _MachinesScreenState extends State<MachinesScreen> {
  Timer? _refresh;
  _Status _status = _Status.all;

  @override
  void initState() {
    super.initState();
    widget.search.addListener(_changed);
    _refresh = Timer.periodic(
      const Duration(seconds: 30),
      (_) => AppScope.of(context).machines.load(silent: true),
    );
  }

  @override
  void dispose() {
    _refresh?.cancel();
    widget.search.removeListener(_changed);
    super.dispose();
  }

  void _changed() => setState(() {});

  /// The machines to show: the status and search filters, then by name with the shared ones last, and a heading before
  /// each group when both groups have rows.
  List<Object> _rows(List<Machine> all) {
    final q = widget.search.text.trim().toLowerCase();
    bool matches(Machine m) =>
        switch (_status) {
          _Status.all => true,
          _Status.online => m.online,
          _Status.offline => !m.online,
        } &&
        (q.isEmpty ||
            [
              m.alias,
              m.dnsName,
              m.address,
              m.platform,
              ...m.tags,
            ].whereType<String>().join(' ').toLowerCase().contains(q));
    // Online machines first, always; then by name.
    int byName(Machine a, Machine b) {
      if (a.online != b.online) return a.online ? -1 : 1;
      final c = a.alias.toLowerCase().compareTo(b.alias.toLowerCase());
      return c != 0 ? c : a.id.compareTo(b.id);
    }

    final mine = all.where((m) => matches(m) && !m.shared).toList()
      ..sort(byName);
    final shared = all.where((m) => matches(m) && m.shared).toList()
      ..sort(byName);
    final headed = mine.isNotEmpty && shared.isNotEmpty;
    return [
      if (headed) 'Your machines',
      ...mine,
      if (headed) 'Shared machines',
      ...shared,
    ];
  }

  @override
  Widget build(BuildContext context) {
    final models = AppScope.of(context);
    final machines = models.machines;
    return ListenableBuilder(
      listenable: Listenable.merge([machines, models.terminals]),
      builder: (context, _) {
        return RefreshIndicator(
          onRefresh: machines.load,
          child: CustomScrollView(
            physics: const AlwaysScrollableScrollPhysics(),
            slivers: [
              const SliverToBoxAdapter(child: VpnCard()),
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
        return const [
          SliverToBoxAdapter(
            child: DelayedSkeleton(child: MachineListSkeleton()),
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
        final rows = _rows(machines.machines);
        final count = rows.whereType<Machine>().length;
        final filters =
            machines.machines.length > _filterAbove || _status != _Status.all;
        if (count == 0) {
          return [
            if (filters) _filterBar(machines.machines.length, count),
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
          if (filters) _filterBar(machines.machines.length, count),
          AnimatedKeyedSliver<Object>(
            items: rows,
            idOf: (row) => row is Machine ? row.id : 'heading:$row',
            itemBuilder: (context, row) => row is Machine
                ? MachineRow(
                    machine: row,
                    openTerminals: models.terminals.tabsFor(row.id).length,
                    onTap: () => openMachine(context, row),
                    onAction: (a) => runMachineAction(context, row, a),
                  )
                : SectionHeader(row as String),
          ),
        ];
    }
  }

  /// The status filters and how many of the machines show (the console's list says the same under its filters).
  Widget _filterBar(int total, int shown) {
    final cs = Theme.of(context).colorScheme;
    return SliverToBoxAdapter(
      child: Padding(
        padding: const EdgeInsets.fromLTRB(Space.x4, Space.x2, Space.x4, 0),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            Wrap(
              spacing: Space.x2,
              children: [
                for (final (status, label) in [
                  (_Status.all, 'All'),
                  (_Status.online, 'Online'),
                  (_Status.offline, 'Offline'),
                ])
                  ChoiceChip(
                    label: Text(label),
                    selected: _status == status,
                    onSelected: (_) => setState(() => _status = status),
                  ),
              ],
            ),
            Padding(
              padding: const EdgeInsets.symmetric(vertical: Space.x1),
              child: Text(
                shown == total
                    ? '$total machines'
                    : 'Showing $shown of $total machines',
                style: Theme.of(context).textTheme.bodySmall
                    ?.copyWith(color: cs.onSurfaceVariant),
              ),
            ),
          ],
        ),
      ),
    );
  }
}
