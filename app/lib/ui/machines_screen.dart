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
import '../widgets/shown.dart';
import '../widgets/states.dart';
import 'format.dart';
import 'machine_actions.dart';
import 'machine_row.dart';
import 'open_terminals.dart';
import 'open_url.dart';
import 'private_dns_notice.dart';
import 'vpn_card.dart';

/// Home: the VPN switch, the terminals that are running, then the machines: pull to refresh, and its empty, loading and
/// error states. The search text lives in the app bar ([search]), which is the search field. The list is in the server's
/// order (online first, then by name), your machines first and machines shared with you under their own heading; with
/// more than [_filterAbove] machines a row of status filters and the count appear. Phones, the one in hand too, are
/// machines like the rest.
class MachinesScreen extends StatefulWidget {
  const MachinesScreen({
    super.key,
    required this.search,
    required this.onAllTerminals,
  });

  final TextEditingController search;

  /// Shows the Terminals page.
  final VoidCallback onAllTerminals;

  @override
  State<MachinesScreen> createState() => _MachinesScreenState();
}

enum _Status { all, online, offline }

/// How many machines it takes before the status filters and the count show.
const _filterAbove = 8;

class _MachinesScreenState extends State<MachinesScreen> {
  _Status _status = _Status.all;

  @override
  void initState() {
    super.initState();
    widget.search.addListener(_changed);
  }

  @override
  void dispose() {
    widget.search.removeListener(_changed);
    super.dispose();
  }

  void _changed() => setState(() {});

  /// The core says when one of the account's own machines moves, so those are not polled for. It cannot say it for a
  /// team's machines, ones shared with you (cli/appcore/account_events.go) or phones, so only they are.
  bool _polls(AppModels models) =>
      models.workspace.current?.kind == 'team' ||
      models.machines.machines.any(
        (m) => m.sharedWithYou(models.session.account?.id) || m.teamOwned,
      ) ||
      models.machines.all.any((m) => m.phone != null && !m.phone!.own);

  /// The machines to show, by status and search: in the server's order with the shared ones last, and a heading before
  /// each group when both groups have rows.
  List<Object> _rows(List<Machine> all, String? accountId) {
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
              m.localAddress,
              m.platform,
              ...m.tags,
            ].whereType<String>().join(' ').toLowerCase().contains(q));
    final mine = all
        .where((m) => matches(m) && !m.sharedWithYou(accountId))
        .toList();
    final shared = all
        .where((m) => matches(m) && m.sharedWithYou(accountId))
        .toList();
    final headed = mine.isNotEmpty && shared.isNotEmpty;
    return [
      if (headed) 'Your machines',
      ...mine,
      if (headed) 'Shared with you',
      ...shared,
    ];
  }

  @override
  Widget build(BuildContext context) {
    final models = AppScope.of(context);
    final machines = models.machines;
    return ListenableBuilder(
      listenable: Listenable.merge([
        machines,
        models.terminals,
        models.workspace,
      ]),
      builder: (context, _) {
        final searching = widget.search.text.trim().isNotEmpty;
        return PollWhileShown(
          onTick: () {
            if (_polls(models)) unawaited(machines.load(silent: true));
          },
          child: RefreshIndicator(
            onRefresh: () {
              models.lists.refresh({'terminals'});
              return machines.load();
            },
            child: CustomScrollView(
              physics: const AlwaysScrollableScrollPhysics(),
              slivers: [
                // While searching only the matches show; the rest is kept, not built again.
                SliverToBoxAdapter(
                  child: Offstage(
                    offstage: searching,
                    child: Column(
                      children: [
                        ListenableBuilder(
                          listenable: models.vpn,
                          builder: (context, _) =>
                              models.vpn.state.privateDns == null
                              ? const SizedBox(width: double.infinity)
                              : PrivateDnsNotice(
                                  host: models.vpn.state.privateDns!,
                                ),
                        ),
                        ListenableBuilder(
                          listenable: models.machines,
                          builder: (context, _) =>
                              models.machines.refusedDomain == null
                              ? const SizedBox(width: double.infinity)
                              : RefusedDomainNotice(
                                  domain: models.machines.refusedDomain!,
                                  main: models.machines.localDomain == null,
                                ),
                        ),
                        const VpnCard(),
                        OpenTerminals(onAll: widget.onAllTerminals),
                      ],
                    ),
                  ),
                ),
                ..._slivers(models),
                SliverToBoxAdapter(
                  child: SizedBox(height: Space.list(context).bottom),
                ),
              ],
            ),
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
        final all = machines.all;
        final rows = _rows(all, models.session.account?.id);
        if (machines.machines.isEmpty) {
          return [
            _list(models, rows),
            SliverFillRemaining(
              hasScrollBody: false,
              child: EmptyState(
                icon: Icons.computer_outlined,
                title: 'Add your first machine',
                detail:
                    'Open the console on the computer and choose Add machine. '
                    'It shows up here by itself.',
                action: Wrap(
                  spacing: Space.x2,
                  alignment: WrapAlignment.center,
                  children: [
                    FilledButton(
                      onPressed: () => openConsole(context),
                      child: const Text('Open console'),
                    ),
                    OutlinedButton(
                      onPressed: machines.load,
                      child: const Text('Refresh'),
                    ),
                  ],
                ),
              ),
            ),
          ];
        }
        final count = rows.whereType<Machine>().length;
        final filters = all.length > _filterAbove || _status != _Status.all;
        if (count == 0) {
          final q = widget.search.text.trim();
          return [
            if (filters) _filterBar(all.length, count),
            SliverToBoxAdapter(
              child: Padding(
                padding: const EdgeInsets.all(Space.x6),
                child: Text(
                  q.isNotEmpty
                      ? 'No machines match “$q”'
                      : _status == _Status.online
                      ? 'No machine is online'
                      : 'No machine is offline',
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
          if (filters) _filterBar(all.length, count),
          _list(models, rows),
        ];
    }
  }

  Widget _list(AppModels models, List<Object> rows) =>
      AnimatedKeyedSliver<Object>(
        items: rows,
        idOf: (row) => row is Machine ? row.id : 'heading:$row',
        itemBuilder: (context, row) => switch (row) {
          Machine() => MachineRow(
            machine: row,
            openTerminals: models.terminals.openOn(row.id),
            onTap: () => openMachine(context, row),
            onAction: (a) => runMachineAction(context, row, a),
          ),
          _ => SectionHeader(row as String),
        },
      );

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
                shownOf(shown, total, 'machines'),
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
