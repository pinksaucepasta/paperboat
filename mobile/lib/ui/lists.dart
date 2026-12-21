import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../state/errors.dart';
import '../widgets/copy.dart';
import 'format.dart';
import 'machine_actions.dart';
import 'paged_list.dart';

/// The console's Terminals, Previews and Tunnels lists. With a [machine] they are that machine's tabs; without, the
/// whole account's pages. Each is a [PagedList]: the server searches and pages them.

Future<void> _openUrl(BuildContext context, String url) async {
  try {
    await AppScope.of(context).core.openBrowser(url);
  } catch (e) {
    if (context.mounted) showMessage(context, errorText(e));
  }
}

String _machineName(BuildContext context, String id) =>
    AppScope.of(context).machines.byId(id)?.alias ?? '';

class TerminalsList extends StatelessWidget {
  const TerminalsList({super.key, this.machine, this.onTotal, this.onOpened});

  final Machine? machine;
  final void Function(int total)? onTotal;

  /// After a terminal opened from the list was left.
  final VoidCallback? onOpened;

  Future<void> _open(BuildContext context, TerminalRow t) async {
    final m = AppScope.read(context).machines.byId(t.machineId);
    if (m == null) return;
    if (!m.terminalReady) {
      await showWhyBlocked(context, m, files: false);
      return;
    }
    await openTerminal(context, m, sessionId: t.id);
    onOpened?.call();
  }

  @override
  Widget build(BuildContext context) {
    final core = AppScope.read(context).core;
    final now = DateTime.now();
    return PagedList<TerminalRow>(
      cacheKey: 'terminals:${machine?.id ?? ''}',
      noun: 'terminals',
      alwaysSearch: machine == null,
      failedTitle: 'Couldn’t load terminals',
      onTotal: onTotal,
      filters: const [
        (value: 'open', label: 'Open'),
        (value: 'closed', label: 'Closed'),
      ],
      empty: (filter) => filter == 'closed'
          ? 'No closed terminals'
          : machine == null
          ? 'No terminals yet. Open one from a machine.'
          : 'No terminals running. Start one with New terminal.',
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
      toItem: (t) {
        final closed = t.state == 'closed';
        final seen = t.lastActiveAt;
        return ListItem(
          title: t.name,
          subtitle: [
            if (machine == null) t.machine,
            if (t.folder.isNotEmpty) t.folder,
          ].join(' · '),
          state: t.state,
          note: [
            if (t.running != null) t.running!,
            if (t.shared) 'Shared with you',
            if (seen != null) 'Used ${relativeTime(seen, now)}',
          ].join(' · '),
          semantics: closed ? '' : 'Attach to ${t.name}',
          onTap: closed || t.shared ? null : () => _open(context, t),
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
      openIcon: Icons.open_in_new,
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
        final open = isLive(p.state) && p.url.isNotEmpty;
        final title = p.url.isEmpty ? p.target : bareUrl(p.url);
        return ListItem(
          title: title,
          subtitle: [
            if (p.url.isNotEmpty) p.target,
            if (machine == null) _machineName(context, p.machineId),
          ].where((s) => s.isNotEmpty).join(' · '),
          state: p.state,
          semantics: open ? 'Open preview $title' : '',
          onTap: open ? () => _openUrl(context, p.url) : null,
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
      openIcon: Icons.open_in_new,
      onTotal: onTotal,
      empty: (_) => machine == null
          ? 'No tunnels yet. Create one from a computer or the console.'
          : 'This machine has no tunnels.',
      kept: (_) => core.keptTunnels(machineId: machine?.id),
      fetch: (q, filter, next) =>
          core.tunnelsList(machineId: machine?.id, q: q, cursor: next),
      toItem: (t) {
        // A paused or deleted tunnel has nothing to open.
        final open = t.state == 'active' && t.url.isNotEmpty;
        final title = t.name.isEmpty ? bareUrl(t.url) : t.name;
        return ListItem(
          title: title,
          subtitle: t.name.isEmpty ? '' : bareUrl(t.url),
          state: t.state,
          note: t.status.isEmpty ? '' : stateWord(t.status),
          semantics: open ? 'Open tunnel $title' : '',
          onTap: open ? () => _openUrl(context, t.url) : null,
        );
      },
    );
  }
}
