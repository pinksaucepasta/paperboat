import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../widgets/copy.dart';
import 'format.dart';
import 'machine_actions.dart';
import 'open_url.dart';
import 'paged_list.dart';

/// The console's Terminals, Previews and Tunnels lists. With a [machine] they are that machine's tabs; without, the
/// whole account's pages. Each is a [PagedList]: the server searches and pages them.

/// A state in the console's words, and how it is doing.
typedef StateText = (String, Tone);

/// components/terminal/terminal-list.tsx: a terminal is in use (someone is attached), idle, or its machine is away.
StateText terminalState(String state, Machine? machine) => switch (state) {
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

StateText previewState(String state) => switch (state) {
  'ready' || 'active' => ('Live', Tone.good),
  'ended' => ('Ended', Tone.idle),
  'owner_disconnected' => ('Machine disconnected', Tone.warn),
  'origin_unavailable' => ('App not responding', Tone.warn),
  _ => ('Starting', Tone.idle),
};

/// [state] is what was asked for (active, paused, deleted), [status] how it is going.
StateText tunnelState(String state, String status) => switch (state) {
  'paused' => ('Paused', Tone.idle),
  'deleted' => ('Deleted', Tone.idle),
  _ => switch (status) {
    'ready' || 'healthy' => ('Healthy', Tone.good),
    'pending' || 'connecting' => ('Connecting', Tone.idle),
    'route_unavailable' ||
    'origin_unreachable' => ('Can’t reach the service', Tone.warn),
    'region_down' => ('Region is down', Tone.warn),
    'custom_domain_required' => ('Needs a domain', Tone.warn),
    'expired' || 'tunnel_expired' => ('Expired', Tone.warn),
    _ => ('Not ready', Tone.warn),
  },
};

String _bareUrl(String url) => url.replaceFirst(RegExp('^https?://'), '');

String _machineName(BuildContext context, String id) =>
    AppScope.read(context).machines.byId(id)?.alias ?? '';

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
    await openTerminal(context, m, sessionId: t.id, name: t.name);
  }

  @override
  Widget build(BuildContext context) {
    final models = AppScope.read(context);
    final core = models.core;
    return PagedList<TerminalRow>(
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
      empty: (filter) => filter == 'closed'
          ? 'No closed terminals'
          : 'No terminals are open. Start one with New terminal.',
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
        final seen = t.lastActiveAt;
        final (state, tone) = terminalState(
          t.state,
          machine ?? models.machines.byId(t.machineId),
        );
        return ListItem(
          title: t.name,
          subtitle: [
            if (machine == null) t.machine,
            if (t.folder.isNotEmpty)
              t.folder
            else if (machine != null && t.state != 'closed')
              ' ', // the line its machine is about to fill
          ].join(' · '),
          state: state,
          tone: tone,
          note: [
            ?t.running,
            if (t.shared) 'Shared with you',
            if (seen != null) 'Used ${relativeTime(seen, DateTime.now())}',
          ].join(' · '),
          onTap: t.state == 'closed' || t.shared
              ? null
              : () => _open(context, t),
        );
      },
    );
  }
}

class PreviewsList extends StatelessWidget {
  const PreviewsList({super.key, this.machine, this.onTotal});

  final Machine? machine;
  final void Function(int total)? onTotal;

  @override
  Widget build(BuildContext context) {
    final core = AppScope.read(context).core;
    return PagedList<PreviewLink>(
      cacheKey: 'previews:${machine?.id ?? ''}',
      noun: 'previews',
      alwaysSearch: machine == null,
      failedTitle: 'Couldn’t load previews',
      onTotal: onTotal,
      filters: const [
        (value: 'active', label: 'Live'),
        (value: 'ended', label: 'Ended'),
      ],
      empty: (filter) => filter == 'ended'
          ? 'No ended previews'
          : 'Nothing is live. Start a preview from a computer or the console.',
      kept: (filter) =>
          core.keptPreviews(machineId: machine?.id, state: filter),
      fetch: (q, filter, next) => core.previewsList(
        machineId: machine?.id,
        state: filter,
        q: q,
        cursor: next,
      ),
      toItem: (p) {
        final (state, tone) = previewState(p.state);
        final url = p.state == 'ended' ? '' : p.url;
        final ends = p.endsAt;
        return ListItem(
          title: p.url.isEmpty ? p.target : _bareUrl(p.url),
          subtitle: [
            if (p.url.isNotEmpty) p.target,
            if (machine == null) _machineName(context, p.machineId),
          ].where((s) => s.isNotEmpty).join(' · '),
          state: state,
          tone: tone,
          note: ends == null || p.state == 'ended'
              ? ''
              : 'Ends ${untilText(ends, DateTime.now())}',
          url: url,
          onTap: url.isEmpty ? null : () => openUrl(context, url),
        );
      },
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
    return PagedList<TunnelLink>(
      cacheKey: 'tunnels:${machine?.id ?? ''}',
      noun: 'tunnels',
      alwaysSearch: machine == null,
      failedTitle: 'Couldn’t load tunnels',
      onTotal: onTotal,
      empty: (_) => machine == null
          ? 'No tunnels yet. Create one from a computer or the console.'
          : 'This machine has no tunnels.',
      kept: (_) => core.keptTunnels(machineId: machine?.id),
      fetch: (q, filter, next) =>
          core.tunnelsList(machineId: machine?.id, q: q, cursor: next),
      toItem: (t) {
        final (state, tone) = tunnelState(t.state, t.status);
        // A paused or deleted tunnel has nothing to open.
        final url = t.state == 'active' ? t.url : '';
        final opens = url.startsWith(
          'https://',
        ); // else the host:port of a TCP or UDP tunnel
        return ListItem(
          title: t.name.isEmpty ? _bareUrl(t.url) : t.name,
          subtitle: t.name.isEmpty ? '' : _bareUrl(t.url),
          state: state,
          tone: tone,
          url: url,
          onTap: url.isEmpty
              ? null
              : () => opens
                    ? openUrl(context, url)
                    : copyText(context, url, 'address'),
        );
      },
    );
  }
}
