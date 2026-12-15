import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../state/errors.dart';
import '../state/machines_model.dart';
import '../theme/space.dart';
import '../widgets/copy.dart';
import '../widgets/reason_card.dart';
import '../widgets/status_dot.dart';
import 'browser_sheet.dart';
import 'files/transfer_row.dart';
import 'format.dart';
import 'machine_actions.dart';
import 'machine_links.dart';

/// One machine, as Termius and Tailscale show a host: a compact header, send file and browser as app-bar icons,
/// and its terminals, previews and tunnels as tabs, each a list that scales. Names and addresses are in Machine info.
class MachineDetailScreen extends StatelessWidget {
  const MachineDetailScreen({super.key, required this.machineId});

  final String machineId;

  @override
  Widget build(BuildContext context) {
    final models = AppScope.of(context);
    return ListenableBuilder(
      listenable: Listenable.merge([models.machines, models.vpn, models.files]),
      builder: (context, _) {
        final machine = models.machines.byId(machineId);
        if (machine == null) {
          return Scaffold(
            appBar: AppBar(),
            body: const Center(
              child: Text('This machine is no longer listed.'),
            ),
          );
        }
        return _Detail(machine: machine);
      },
    );
  }
}

enum _Menu { info, copyName }

class _Detail extends StatefulWidget {
  const _Detail({required this.machine});

  final Machine machine;

  @override
  State<_Detail> createState() => _DetailState();
}

class _DetailState extends State<_Detail> with SingleTickerProviderStateMixin {
  late final TabController _tabs = TabController(length: 3, vsync: this)
    ..addListener(() => setState(() {}));

  LoadState _sessionsState = LoadState.loading;
  List<TerminalSession> _sessions = const [];
  String? _sessionsError;
  LoadState _linksState = LoadState.loading;
  MachineLinks _links = const MachineLinks();
  String? _linksError;

  Machine get _m => widget.machine;

  @override
  void initState() {
    super.initState();
    _fetchSessions();
    _fetchLinks();
  }

  @override
  void dispose() {
    _tabs.dispose();
    super.dispose();
  }

  Future<void> _fetchSessions() async {
    if (!_m.online || _m.terminalWhy != Blocked.none) {
      setState(() => _sessionsState = LoadState.ready);
      return;
    }
    setState(() => _sessionsState = LoadState.loading);
    try {
      final sessions = await AppScope.read(context).core
          .terminalSessions(_m.id);
      if (!mounted) return;
      setState(() {
        _sessions = sessions;
        _sessionsState = LoadState.ready;
      });
    } catch (e) {
      if (!mounted) return;
      setState(() {
        _sessionsError = errorText(e);
        _sessionsState = LoadState.failed;
      });
    }
  }

  Future<void> _fetchLinks() async {
    setState(() => _linksState = LoadState.loading);
    try {
      final links = await AppScope.read(context).core.machineLinks(_m.id);
      if (!mounted) return;
      setState(() {
        _links = links;
        _linksState = LoadState.ready;
      });
    } catch (e) {
      if (!mounted) return;
      setState(() {
        _linksError = errorText(e);
        _linksState = LoadState.failed;
      });
    }
  }

  Future<void> _open({String? sessionId, bool newSession = false}) async {
    await openTerminal(
      context,
      _m,
      sessionId: sessionId,
      newSession: newSession,
    );
    if (mounted) _fetchSessions();
  }

  Future<void> _openUrl(String url) async {
    try {
      await AppScope.of(context).core.openBrowser(url);
    } catch (e) {
      if (mounted) showMessage(context, errorText(e));
    }
  }

  void _info() => showModalBottomSheet<void>(
    context: context,
    builder: (_) => Padding(
      padding: const EdgeInsets.only(bottom: Space.x4),
      child: Column(
        mainAxisSize: MainAxisSize.min,
        children: [
          if (_m.dnsName != null) CopyRow(label: 'Name', value: _m.dnsName!),
          if (_m.address != null) CopyRow(label: 'Address', value: _m.address!),
          if (_m.localAddress != null)
            CopyRow(label: 'Local address', value: _m.localAddress!),
        ],
      ),
    ),
  );

  String _count(int n, bool loaded) => loaded ? ' · $n' : '';

  @override
  Widget build(BuildContext context) {
    final models = AppScope.of(context);
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    final m = _m;
    final transfers = [
      for (final tr in models.files.transfers)
        if (tr.machineId == m.id) tr,
    ];
    final sessionsLoaded = _sessionsState == LoadState.ready;
    final linksLoaded = _linksState == LoadState.ready;
    final canTerminal = m.online && m.terminalWhy == Blocked.none;
    return Scaffold(
      appBar: AppBar(
        title: Text(m.alias),
        actions: [
          IconButton(
            tooltip: 'Send files',
            onPressed: () => sendFilesTo(context, m),
            icon: const Icon(Icons.send),
          ),
          IconButton(
            tooltip: 'Open in browser',
            onPressed: () => showBrowserSheet(context, m),
            icon: const Icon(Icons.public),
          ),
          PopupMenuButton<_Menu>(
            tooltip: 'More',
            onSelected: (a) => switch (a) {
              _Menu.info => _info(),
              _Menu.copyName => copyText(context, m.dnsName ?? m.alias, 'name'),
            },
            itemBuilder: (_) => const [
              PopupMenuItem(value: _Menu.info, child: Text('Machine info')),
              PopupMenuItem(value: _Menu.copyName, child: Text('Copy name')),
            ],
          ),
        ],
        bottom: TabBar(
          controller: _tabs,
          tabs: [
            Tab(text: 'Terminals${_count(_sessions.length, sessionsLoaded)}'),
            Tab(text: 'Previews${_count(_links.previews.length, linksLoaded)}'),
            Tab(text: 'Tunnels${_count(_links.tunnels.length, linksLoaded)}'),
          ],
        ),
      ),
      floatingActionButton: canTerminal && _tabs.index == 0
          ? FloatingActionButton.extended(
              onPressed: () => _open(newSession: true),
              icon: const Icon(Icons.add),
              label: const Text('New terminal'),
            )
          : null,
      body: FocusTraversalGroup(
        child: Column(
          children: [
            Padding(
              padding: const EdgeInsets.fromLTRB(
                Space.x4,
                Space.x3,
                Space.x4,
                Space.x2,
              ),
              child: Align(
                alignment: Alignment.centerLeft,
                child: Wrap(
                  crossAxisAlignment: WrapCrossAlignment.center,
                  spacing: Space.x2,
                  children: [
                    StatusDot(on: m.online),
                    Text(
                      machineStatus(m, DateTime.now()),
                      style: text.bodyMedium?.copyWith(
                        color: cs.onSurfaceVariant,
                      ),
                    ),
                    if (m.platform.isNotEmpty)
                      Text(
                        platformName(m.platform),
                        style: text.bodyMedium?.copyWith(
                          color: cs.onSurfaceVariant,
                        ),
                      ),
                  ],
                ),
              ),
            ),
            if (!m.online)
              Padding(
                padding: const EdgeInsets.fromLTRB(
                  Space.x4,
                  0,
                  Space.x4,
                  Space.x2,
                ),
                child: _Why(machine: m, why: Blocked.offline, files: false),
              )
            else if (m.terminalWhy != Blocked.none)
              Padding(
                padding: const EdgeInsets.fromLTRB(
                  Space.x4,
                  0,
                  Space.x4,
                  Space.x2,
                ),
                child: _Why(machine: m, why: m.terminalWhy, files: false),
              ),
            for (final tr in transfers)
              TransferRow(transfer: tr, machineName: m.alias),
            Expanded(
              child: TabBarView(
                controller: _tabs,
                children: [
                  ItemList(
                    state: _sessionsState,
                    error: _sessionsError,
                    onRetry: _fetchSessions,
                    failedTitle: 'Couldn’t load terminals',
                    empty: m.online
                        ? (canTerminal
                              ? 'No terminals running. Start one with New terminal.'
                              : 'Terminals are not available on this machine.')
                        : 'Unavailable while offline.',
                    items: [
                      for (final s in _sessions)
                        ListItem(
                          title: s.name,
                          subtitle: s.title ?? '',
                          note: _note(models, s),
                          semantics: 'Attach to ${s.name}',
                          onTap: () => _open(sessionId: s.id),
                        ),
                    ],
                  ),
                  ItemList(
                    state: _linksState,
                    error: _linksError,
                    onRetry: _fetchLinks,
                    failedTitle: 'Couldn’t load previews',
                    openIcon: Icons.open_in_new,
                    empty: m.online
                        ? 'No previews are running on this machine.'
                        : 'Unavailable while offline.',
                    footer: _links.previews.isEmpty ? null : 'Start or stop previews from a computer or the console.',
                    items: [
                      for (final p in _links.previews)
                        ListItem(
                          title: bareUrl(p.url),
                          subtitle: p.target,
                          state: p.state,
                          semantics: 'Open preview ${bareUrl(p.url)}',
                          onTap: () => _openUrl(p.url),
                        ),
                    ],
                  ),
                  ItemList(
                    state: _linksState,
                    error: _linksError,
                    onRetry: _fetchLinks,
                    failedTitle: 'Couldn’t load tunnels',
                    openIcon: Icons.open_in_new,
                    empty: m.online
                        ? 'This machine has no tunnels.'
                        : 'Unavailable while offline.',
                    footer: _links.tunnels.isEmpty ? null : 'Start or stop tunnels from a computer or the console.',
                    items: [
                      for (final tn in _links.tunnels)
                        ListItem(
                          title: tn.name.isEmpty ? bareUrl(tn.url) : tn.name,
                          subtitle: tn.name.isEmpty ? '' : bareUrl(tn.url),
                          state: tn.state,
                          semantics:
                              'Open tunnel ${tn.name.isEmpty ? bareUrl(tn.url) : tn.name}',
                          // A stopped tunnel has nothing to open.
                          onTap: isLive(tn.state)
                              ? () => _openUrl(tn.url)
                              : null,
                        ),
                    ],
                  ),
                ],
              ),
            ),
          ],
        ),
      ),
    );
  }

  /// "Open on this device" and how many are attached; nothing for zero.
  String _note(AppModels models, TerminalSession s) => [
    if (models.terminals.isOpen(_m.id, s.id)) 'Open on this device',
    if (s.attached > 0) '${s.attached} attached',
  ].join(' · ');
}

/// A [ReasonCard] for a blocked feature, in the console's words.
class _Why extends StatelessWidget {
  const _Why({required this.machine, required this.why, required this.files});

  final Machine machine;
  final Blocked why;
  final bool files;

  @override
  Widget build(BuildContext context) {
    final text = blockedText(machine, why, what: files ? 'files' : 'terminal');
    return ReasonCard(
      icon: why == Blocked.offline ? Icons.cloud_off : Icons.lock_outline,
      title: text.title,
      fix: text.fix,
    );
  }
}
