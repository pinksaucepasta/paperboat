import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../state/page_cache.dart';
import '../theme/space.dart';
import '../widgets/device_icon.dart';
import '../widgets/status_dot.dart';
import 'browser_sheet.dart';
import 'files/machine_files.dart';
import 'format.dart';
import 'lists.dart';
import 'machine_actions.dart';
import 'machine_info.dart';
import 'services_list.dart';

/// One machine's page, as the console's: its name and status on top; send files, browser and details as app-bar icons;
/// and its terminals, services, previews, tunnels and Files (transfers and the Inbox) as tabs, each a list that scales.
class MachineDetailScreen extends StatelessWidget {
  const MachineDetailScreen({super.key, required this.machineId});

  final String machineId;

  @override
  Widget build(BuildContext context) {
    final machines = AppScope.of(context).machines;
    return ListenableBuilder(
      listenable: machines,
      builder: (context, _) {
        final machine = machines.byId(machineId);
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

const _filesTab = 4;

class _DetailState extends State<_Detail> with SingleTickerProviderStateMixin {
  late final TabController _tabs = TabController(length: 5, vsync: this)
    ..addListener(() => setState(() {}));

  /// The tab counts, from the server's totals (the console reads them with limit=1); null until known. The terminals'
  /// comes with their list, which is the tab this page opens on.
  int? _terminals, _previews, _tunnels;
  late final PageCache _pages;

  Machine get _m => widget.machine;

  @override
  void initState() {
    super.initState();
    final models = AppScope.read(context);
    final core = models.core;
    _pages = models.pages;
    // The counts seen last show at once, and are read again behind them.
    _previews = _seen('previews');
    _tunnels = _seen('tunnels');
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

  Future<void> _send() async {
    // The transfer's progress is on the Files tab.
    if (await sendFilesTo(context, _m) && mounted) _tabs.animateTo(_filesTab);
  }

  String _n(int? n) => n == null ? '' : ' · $n';

  @override
  Widget build(BuildContext context) {
    final m = _m;
    final canTerminal = m.terminalReady;
    final serviceCount = m.lanServices.length + m.udpAddresses.length;
    return Scaffold(
      appBar: AppBar(
        toolbarHeight: 64,
        titleSpacing: 0,
        title: _Title(machine: m),
        actions: [
          IconButton(
            tooltip: 'Send files',
            onPressed: _send,
            icon: const Icon(Icons.send),
          ),
          IconButton(
            tooltip: 'Open in browser',
            onPressed: () => showBrowserSheet(context, m),
            icon: const Icon(Icons.public),
          ),
          IconButton(
            tooltip: 'Details',
            onPressed: () => showMachineDetails(context, m),
            icon: const Icon(Icons.info_outline),
          ),
        ],
        bottom: TabBar(
          controller: _tabs,
          // Five tabs with counts do not fit a phone at equal width: they scroll, as the console's tab strip does.
          isScrollable: true,
          tabAlignment: TabAlignment.start,
          tabs: [
            Tab(text: 'Terminals${_n(canTerminal ? _terminals : null)}'),
            Tab(text: 'Services${_n(serviceCount == 0 ? null : serviceCount)}'),
            Tab(text: 'Previews${_n(_previews)}'),
            Tab(text: 'Tunnels${_n(_tunnels)}'),
            const Tab(text: 'Files'),
          ],
        ),
      ),
      floatingActionButton: canTerminal && _tabs.index == 0
          ? FloatingActionButton.extended(
              onPressed: () => openTerminal(context, m, newSession: true),
              icon: const Icon(Icons.add),
              label: const Text('New terminal'),
            )
          : null,
      body: Center(
        child: ConstrainedBox(
          constraints: const BoxConstraints(maxWidth: Space.page),
          child: TabBarView(
            controller: _tabs,
            children: [
              if (canTerminal)
                TerminalsList(
                  machine: m,
                  onTotal: (n) => setState(() => _terminals = n),
                )
              else
                ListView(
                  padding: const EdgeInsets.all(Space.x4),
                  children: [WhyBlocked(machine: m, files: false)],
                ),
              ServicesList(machine: m),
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
      ),
    );
  }
}

/// The machine's icon and name, and under it whether it is connected and what it runs.
class _Title extends StatelessWidget {
  const _Title({required this.machine});

  final Machine machine;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    final m = machine;
    return Row(
      children: [
        DeviceIcon(m.deviceType, color: cs.onSurfaceVariant),
        const SizedBox(width: Space.x3),
        Expanded(
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Text(
                m.alias,
                maxLines: 1,
                overflow: TextOverflow.ellipsis,
                style: text.titleMedium,
              ),
              Row(
                children: [
                  StatusDot(on: m.online),
                  const SizedBox(width: Space.x2),
                  Expanded(
                    child: Text(
                      [
                        machineStatus(m, DateTime.now()),
                        if (m.platform.isNotEmpty) platformName(m.platform),
                      ].join(' · '),
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: text.bodySmall?.copyWith(
                        color: cs.onSurfaceVariant,
                      ),
                    ),
                  ),
                ],
              ),
            ],
          ),
        ),
      ],
    );
  }
}
