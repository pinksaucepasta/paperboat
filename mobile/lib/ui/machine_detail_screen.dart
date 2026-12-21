import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../state/page_cache.dart';
import '../theme/space.dart';
import '../widgets/device_icon.dart';
import '../widgets/reason_card.dart';
import 'browser_sheet.dart';
import 'files/machine_files.dart';
import 'files/transfer_row.dart';
import 'format.dart';
import 'lists.dart';
import 'machine_actions.dart';
import 'machine_info.dart';

/// One machine's page, as the console's: its status and details on top, send file and browser as app-bar icons,
/// and its terminals, previews, tunnels and Files (the Inbox) as tabs, each a list that scales.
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

class _Detail extends StatefulWidget {
  const _Detail({required this.machine});

  final Machine machine;

  @override
  State<_Detail> createState() => _DetailState();
}

class _DetailState extends State<_Detail> with SingleTickerProviderStateMixin {
  late final TabController _tabs = TabController(length: 4, vsync: this)
    ..addListener(() => setState(() {}));

  // The tab counts, from the server's totals (the console reads them with limit=1); null until known.
  int? _terminals, _previews, _tunnels;
  var _terminalsRev = 0;

  Machine get _m => widget.machine;

  bool get _canTerminal => _m.online && _m.terminalWhy == Blocked.none;

  @override
  void initState() {
    super.initState();
    final models = AppScope.read(context);
    final core = models.core;
    _pages = models.pages;
    // The counts seen last show at once, and are read again behind them.
    _terminals = _canTerminal ? _seen('terminals') : 0;
    _previews = _seen('previews');
    _tunnels = _seen('tunnels');
    if (_canTerminal) {
      _count(
        'terminals',
        core.terminalsList(machineId: _m.id, limit: 1),
        (n) => _terminals = n,
      );
    }
    _count(
      'previews',
      core.previewsList(machineId: _m.id, limit: 1),
      (n) => _previews = n,
    );
    _count(
      'tunnels',
      core.tunnelsList(machineId: _m.id, limit: 1),
      (n) => _tunnels = n,
    );
  }

  late final PageCache _pages;

  int? _seen(String kind) =>
      _pages.read<Object?>('count:$kind:${_m.id}')?.total;

  void _count(
    String kind,
    Future<Paged<Object?>> page,
    void Function(int) set,
  ) {
    final scope = _pages.scope;
    page.then((p) {
      if (!mounted || scope != _pages.scope) return;
      _pages.write<Object?>('count:$kind:${_m.id}', p, scope: scope);
      setState(() => set(p.total));
    }, onError: (Object _) {});
  }

  @override
  void dispose() {
    _tabs.dispose();
    super.dispose();
  }

  Future<void> _newTerminal() async {
    await openTerminal(context, _m, newSession: true);
    if (mounted) setState(() => _terminalsRev++);
  }

  String _n(int? n) => n == null ? '' : ' · $n';

  @override
  Widget build(BuildContext context) {
    final models = AppScope.of(context);
    final m = _m;
    final transfers = [
      for (final tr in models.files.transfers)
        if (tr.machineId == m.id) tr,
    ];
    final canTerminal = _canTerminal;
    return Scaffold(
      appBar: AppBar(
        title: Row(
          children: [
            DeviceIcon(
              m.deviceType,
              color: Theme.of(context).colorScheme.onSurfaceVariant,
            ),
            const SizedBox(width: Space.x2),
            Flexible(
              child: Text(
                m.alias,
                maxLines: 1,
                overflow: TextOverflow.ellipsis,
              ),
            ),
          ],
        ),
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
        ],
        bottom: TabBar(
          controller: _tabs,
          // Four tabs with counts do not fit a phone at equal width: they scroll, as the console's tab strip does.
          isScrollable: true,
          tabAlignment: TabAlignment.start,
          tabs: [
            Tab(text: 'Terminals${_n(_terminals)}'),
            Tab(text: 'Previews${_n(_previews)}'),
            Tab(text: 'Tunnels${_n(_tunnels)}'),
            const Tab(text: 'Files'),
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
            // Opened, the details scroll inside this height, so the tabs below keep their room.
            ConstrainedBox(
              constraints: BoxConstraints(
                maxHeight: MediaQuery.sizeOf(context).height * 0.45,
              ),
              child: SingleChildScrollView(child: MachineInfo(machine: m)),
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
              TransferRow(
                transfer: tr,
                machineName: m.alias,
                download: models.files.isDownload(tr.id),
              ),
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
                  MachineFiles(machine: m),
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
    final text = blockedText(
      machine,
      why,
      what: files ? 'files' : 'terminal',
      workspace: AppScope.of(context).workspace.current,
    );
    return ReasonCard(
      icon: why == Blocked.offline ? Icons.cloud_off : Icons.lock_outline,
      title: text.title,
      fix: text.fix,
    );
  }
}
