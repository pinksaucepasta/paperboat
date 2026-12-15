import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../theme/space.dart';
import '../widgets/copy.dart';
import '../widgets/reason_card.dart';
import '../widgets/status_dot.dart';
import 'browser_sheet.dart';
import 'files/transfer_row.dart';
import 'format.dart';
import 'lists.dart';
import 'machine_actions.dart';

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

  // The tab counts, from the server's totals (the console reads them with limit=1); null until known.
  int? _terminals, _previews, _tunnels;
  var _terminalsRev = 0;

  Machine get _m => widget.machine;

  bool get _canTerminal => _m.online && _m.terminalWhy == Blocked.none;

  @override
  void initState() {
    super.initState();
    final core = AppScope.read(context).core;
    if (_canTerminal) {
      _count(
        core.terminalsList(machineId: _m.id, limit: 1),
        (n) => _terminals = n,
      );
    } else {
      _terminals = 0;
    }
    _count(core.previewsList(machineId: _m.id, limit: 1), (n) => _previews = n);
    _count(core.tunnelsList(machineId: _m.id, limit: 1), (n) => _tunnels = n);
  }

  void _count(Future<Paged<Object?>> page, void Function(int) set) =>
      page.then((p) {
        if (mounted) setState(() => set(p.total));
      }, onError: (Object _) {});

  @override
  void dispose() {
    _tabs.dispose();
    super.dispose();
  }

  Future<void> _newTerminal() async {
    await openTerminal(context, _m, newSession: true);
    if (mounted) setState(() => _terminalsRev++);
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

  String _n(int? n) => n == null ? '' : ' · $n';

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
    final canTerminal = _canTerminal;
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
            Tab(text: 'Terminals${_n(_terminals)}'),
            Tab(text: 'Previews${_n(_previews)}'),
            Tab(text: 'Tunnels${_n(_tunnels)}'),
          ],
        ),
      ),
      floatingActionButton: canTerminal && _tabs.index == 0
          ? FloatingActionButton.extended(
              onPressed: _newTerminal,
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
                  if (canTerminal)
                    TerminalsList(
                      key: ValueKey(_terminalsRev),
                      machine: m,
                      onTotal: (n) => setState(() => _terminals = n),
                      onOpened: () => setState(() => _terminalsRev++),
                    )
                  else
                    _Unavailable(
                      m.online
                          ? 'Terminals are not available on this machine.'
                          : 'Unavailable while offline.',
                    ),
                  PreviewsList(
                    machine: m,
                    onTotal: (n) => setState(() => _previews = n),
                  ),
                  TunnelsList(
                    machine: m,
                    onTotal: (n) => setState(() => _tunnels = n),
                  ),
                ],
              ),
            ),
          ],
        ),
      ),
    );
  }
}

class _Unavailable extends StatelessWidget {
  const _Unavailable(this.text);

  final String text;

  @override
  Widget build(BuildContext context) => Padding(
    padding: const EdgeInsets.all(Space.x4),
    child: Text(
      text,
      style: Theme.of(context).textTheme.bodyMedium
          ?.copyWith(color: Theme.of(context).colorScheme.onSurfaceVariant),
    ),
  );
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
