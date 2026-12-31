import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../state/list_refresh.dart';
import '../widgets/copy.dart';
import '../widgets/shown.dart';
import 'format.dart';
import 'machine_actions.dart';
import 'open_url.dart';
import 'paged_list.dart';

/// The console's Terminals and Tunnels lists. With a [machine] they are that machine's tabs; without, the
/// whole account's pages. Each is a [PagedList]: the server searches and pages them.

/// A state in the console's words, and how it is doing.
typedef StateText = (String, Tone);

/// components/terminal/terminal-list.tsx: a terminal is in use (someone is attached), idle, or its machine is away.
/// What its program says about its work comes before all that.
StateText terminalState(
  String state,
  Machine? machine, [
  ProgramStatus? status,
]) => switch (state) {
  'attached' || 'detached' || 'running' when status != null => (
    status.state.word,
    switch (status.state) {
      ProgramState.working => Tone.good,
      ProgramState.needsYou => Tone.asks,
      ProgramState.done => Tone.done,
      ProgramState.failed => Tone.failed,
    },
  ),
  'attached' => ('In use', Tone.good),
  'detached' => ('Idle', Tone.idle),
  // Until its machine says whether someone is in it.
  'running' => ('Running', Tone.idle),
  'unavailable' => (
    machine?.online == true ? 'Machine not answering' : 'Machine offline',
    Tone.warn,
  ),
  'closed' => ('Closed', Tone.idle),
  _ => ('', Tone.idle),
};

/// components/tunnels/tunnel-status.tsx: [state] is what was asked for (active, paused, ended, deleted), [status] how
/// it is going.
StateText tunnelState(String state, String status) => switch (state) {
  'paused' => ('Paused', Tone.idle),
  'ended' => ('Ended', Tone.idle),
  'deleted' => ('Deleted', Tone.idle),
  _ => switch (status) {
    'ready' || 'healthy' => ('Live', Tone.good),
    'pending' || 'connecting' => ('Connecting', Tone.idle),
    'route_unavailable' ||
    'origin_unreachable' => ('Can’t reach the service', Tone.warn),
    'service_unavailable' => (
      'Closed: no access to its app or device',
      Tone.warn,
    ),
    'address_pending' => ('Address not ready yet', Tone.warn),
    'region_down' => ('Region is down', Tone.warn),
    'owner_disconnected' => ('Machine disconnected', Tone.warn),
    // A temporary tunnel's own states.
    'starting' => ('Starting', Tone.idle),
    'origin_unavailable' => ('App not responding', Tone.warn),
    'custom_domain_required' => ('Needs a domain', Tone.warn),
    'paused' => ('Paused', Tone.idle),
    'stopped' ||
    'deleted' ||
    'expired' ||
    'tunnel_expired' => ('Ended', Tone.idle),
    _ => ('Not ready', Tone.warn),
  },
};

/// components/tunnels/free-browser-gate.tsx: who can open it.
String tunnelAccess(String access) => switch (access) {
  'me' => 'Only me',
  'owner' => 'Only its owner',
  'rules' => 'Its owner, and whoever an access rule allows',
  'people' => 'People I choose',
  'anyone' => 'Anyone with the link',
  'anyoneAddress' => 'Anyone with the address',
  'team' => 'My team',
  _ => '',
};

/// The server's events tell of the account's own machines only (cli/mobile/account_events.go): a list that may hold
/// another account's or a team's is also read again while it is on screen.
Widget _followed(
  ListRefresh lists,
  String kind,
  Machine? machine,
  String? accountId,
  Widget list,
) => machine == null || machine.sharedWithYou(accountId) || machine.teamOwned
    ? PollWhileShown(onTick: () => lists.refresh({kind}), child: list)
    : list;

String _bareUrl(String url) => url.replaceFirst(RegExp('^https?://'), '');

String _machineName(BuildContext context, String id) =>
    AppScope.read(context).machines.byId(id)?.alias ?? '';

/// The same for a file and a folder: the server knows neither names nor kinds of what a link shares.
String _sharedFrom(String machine) =>
    machine.isEmpty ? 'Files shared' : 'Files shared from $machine';

class TerminalsList extends StatelessWidget {
  const TerminalsList({super.key, this.machine, this.onTotal});

  final Machine? machine;
  final void Function(int total)? onTotal;

  Future<void> _open(BuildContext context, TerminalRow t) async {
    final m = AppScope.read(context).machines.byId(t.machineId);
    if (m == null) return;
    if (!m.terminalReady) {
      return showWhyBlocked(context, m, files: false);
    }
    await openTerminal(
      context,
      m,
      sessionId: t.id,
      name: t.name,
      named: t.named,
    );
  }

  @override
  Widget build(BuildContext context) {
    final models = AppScope.read(context);
    final core = models.core;
    return _followed(
      AppScope.read(context).lists,
      'terminals',
      machine,
      models.session.account?.id,
      PagedList<TerminalRow>(
        cacheKey: 'terminals:${machine?.id ?? ''}',
        noun: 'terminals',
        alwaysSearch: machine == null,
        fab: true,
        failedTitle: 'Couldn’t load terminals',
        onTotal: onTotal,
        filters: const [
          (value: 'open', label: 'Open'),
          (value: 'closed', label: 'Closed'),
        ],
        empty: (filter) =>
            filter == 'closed' ? 'No closed terminals' : 'No open terminals',
        kept: (filter) => core.keptTerminals(
          machineId: machine?.id,
          closed: filter == 'closed',
        ),
        fetch: (q, filter, next) => core.terminalsList(
          machineId: machine?.id,
          closed: filter == 'closed',
          q: q,
          offset: int.tryParse(next ?? '') ?? 0,
        ),
        fill: (rows) => core.describeTerminals(rows, machineId: machine?.id),
        toItem: (t) {
          final (state, tone) = terminalState(
            t.state,
            machine ?? models.machines.byId(t.machineId),
            t.status,
          );
          final label = t.label;
          final ownName = label != t.name ? t.name : null;
          final note = [
            if (t.status case final status? when status.message.isNotEmpty)
              status.message
            else
              ?t.activity,
            if (t.shared) 'Shared',
          ].join(' · ');
          return ListItem(
            title: label,
            subtitle: [
              ?ownName,
              if (machine == null) t.machine,
              if (t.folder.isNotEmpty)
                t.folder
              else if (ownName == null &&
                  machine != null &&
                  t.state != 'closed')
                ' ', // the line its machine is about to fill
            ].join(' · '),
            state: state,
            tone: tone,
            says: state == t.status?.state.word,
            // As the folder: a line its machine may be about to fill keeps the row's height.
            note: note.isEmpty && t.folder.isEmpty && t.state != 'closed'
                ? ' '
                : note,
            onTap: t.state == 'closed' || t.shared
                ? null
                : () => _open(context, t),
          );
        },
      ),
    );
  }
}

class TunnelsList extends StatelessWidget {
  const TunnelsList({super.key, this.machine, this.onTotal});

  final Machine? machine;
  final void Function(int total)? onTotal;

  @override
  Widget build(BuildContext context) {
    final core = AppScope.read(context).core;
    return _followed(
      AppScope.read(context).lists,
      'tunnels',
      machine,
      AppScope.read(context).session.account?.id,
      PagedList<TunnelLink>(
        cacheKey: 'tunnels:${machine?.id ?? ''}',
        noun: 'tunnels',
        alwaysSearch: machine == null,
        failedTitle: 'Couldn’t load tunnels',
        onTotal: onTotal,
        filters: const [
          (value: 'there', label: 'Open'),
          (value: 'ended', label: 'Ended'),
        ],
        empty: (filter) => filter == 'ended'
            ? 'No ended tunnels'
            : machine == null
            ? 'No tunnels yet. Create one from a computer or the console.'
            : 'No tunnels yet',
        kept: (filter) =>
            core.keptTunnels(machineId: machine?.id, ended: filter == 'ended'),
        fetch: (q, filter, next) => core.tunnelsList(
          machineId: machine?.id,
          ended: filter == 'ended',
          q: q,
          cursor: next,
        ),
        toItem: (t) {
          final (state, tone) = t.pausedByPlan && t.state != 'ended'
              ? ('Paused: over the Free plan’s limit', Tone.warn)
              : tunnelState(t.state, t.status);
          final over = t.state == 'ended' || state == 'Ended';
          // A paused, ended or deleted tunnel has nothing to open.
          final url = t.state == 'active' && !over ? t.url : '';
          // Else the host:port of a TCP or UDP tunnel.
          final opens = url.startsWith('https://');
          final ends = t.endsAt;
          final on = _machineName(context, t.machineId);
          final target = t.files ? _sharedFrom(on) : t.target;
          return ListItem(
            title: t.name.isNotEmpty
                ? t.name
                : t.url.isEmpty
                ? target
                : _bareUrl(t.url),
            subtitle: [
              if (t.name.isNotEmpty) _bareUrl(t.url),
              if (t.name.isNotEmpty || t.url.isNotEmpty) target,
              if (machine == null && !t.files) on,
            ].where((s) => s.isNotEmpty).join(' · '),
            // A TCP or UDP address ends in its port, and an IPv6 one is long.
            subtitleLines: t.url.isEmpty || t.url.startsWith('https://')
                ? 1
                : 2,
            state: state,
            tone: tone,
            note: [
              if (!over)
                t.pausedByPlan
                    ? 'Starts again when you upgrade'
                    : tunnelAccess(t.access),
              if (ends != null && !over)
                'Ends ${untilText(ends, DateTime.now())}',
            ].where((s) => s.isNotEmpty).join(' · '),
            url: url,
            onTap: url.isEmpty
                ? null
                : () => opens
                      ? openUrl(context, url)
                      : copyText(context, url, 'address'),
          );
        },
      ),
    );
  }
}
