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
import 'exit_node.dart';
import 'format.dart';
import 'machine_actions.dart';
import 'machine_info.dart';
import 'machine_row.dart';
import 'open_terminals.dart';
import 'open_url.dart';
import 'private_dns_notice.dart';
import 'rename_dialog.dart';
import 'vpn_card.dart';

/// Home: the VPN switch, the terminals that are running, then the machines: pull to refresh, and its empty, loading and
/// error states. The search text lives in the app bar ([search]), which is the search field. As Tailscale's (PeerHelper.kt nodeSort: by lower-case
/// name, grouped by owner) the list is by name, your machines first and machines shared with you under their own
/// heading; with more than [_filterAbove] machines a row of status filters and the count appear. The
/// phone in hand is listed by its name like the rest, with what makes sense on it: details and rename.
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
  /// team's machines or ones shared with you (cli/mobile/account_events.go), so only they are.
  bool _polls(AppModels models) =>
      models.workspace.current?.kind == 'team' ||
      models.machines.machines.any((m) => m.shared);

  static const _phoneId = 'this-phone';

  /// The phone in hand as a row. It is in no other list of machines, so nothing offers to connect or send to it. A
  /// team's list holds the team's machines only.
  Machine? _phone(AppModels models) {
    final session = models.session;
    if (session.deviceName.isEmpty ||
        models.workspace.current?.kind == 'team') {
      return null;
    }
    return Machine(
      id: _phoneId,
      alias: session.deviceName,
      online: session.online,
      platform: 'android',
      deviceType: 'phone',
      address: models.vpn.state.address,
    );
  }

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
      listenable: Listenable.merge([
        machines,
        models.terminals,
        models.session,
        models.vpn,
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
              unawaited(models.loadDeviceName());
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
                        const VpnCard(),
                        const ExitNodeRow(),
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
        final phone = _phone(models);
        final all = [...machines.machines, ?phone];
        final rows = _rows(all);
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
          Machine(id: _phoneId) => MachineRow(
            machine: row,
            actions: const [MachineAction.details, MachineAction.rename],
            onTap: () => showPhoneDetails(context),
            onAction: (a) => a == MachineAction.rename
                ? showRenameDevice(context)
                : showPhoneDetails(context),
          ),
          Machine() => MachineRow(
            machine: row,
            openTerminals: models.terminals.tabsFor(row.id).length,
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
