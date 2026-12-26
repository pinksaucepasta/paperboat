import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../state/page_cache.dart';
import '../theme/space.dart';
import '../widgets/device_icon.dart';
import '../widgets/status_dot.dart';
import 'browser_sheet.dart';
import 'files/choose_machine_sheet.dart';
import 'files/machine_files.dart';
import 'format.dart';
import 'lists.dart';
import 'machine_actions.dart';
import 'machine_info.dart';
import 'service_sheet.dart';
import 'services_list.dart';

/// One machine's page, as the console's: its name and status on top; send files, browser and details as app-bar icons;
/// and its terminals, services, tunnels and Files (transfers and the Inbox) as tabs, each a list that scales.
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
  late final TabController _tabs = TabController(length: 4, vsync: this)
    ..addListener(() => setState(() {}));

  /// The tab counts, from the server's totals (the console reads them with limit=1); null until known. The terminals'
  /// comes with their list, which is the tab this page opens on.
  int? _terminals, _tunnels;
  late final PageCache _pages;
  late final ServicesModel _services;

  Machine get _m => widget.machine;

  @override
  void initState() {
    super.initState();
    final models = AppScope.read(context);
    final core = models.core;
    _pages = models.pages;
    _services = ServicesModel(core, _pages, _m)
      ..addListener(() => setState(() {}))
      ..read();
    // The counts seen last show at once, and are read again behind them.
    _tunnels = _seen('tunnels');
    _count(
      'tunnels',
      core.tunnelsList(machineId: _m.id, limit: 1),
      (n) => _tunnels = n,
    );
  }

  @override
  void didUpdateWidget(_Detail old) {
    super.didUpdateWidget(old);
    // The account changed: a machine came or went, or a service was published.
    if (!identical(old.machine, _m)) _services.update(_m);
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
    _services.dispose();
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
    final serviceCount = _services.services?.length;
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
            tooltip: 'Share a file or folder',
            onPressed: () => shareNew(context, machine: m),
            icon: const Icon(Icons.add_link),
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
          // Four tabs with counts do not fit a phone at equal width: they scroll, as the console's tab strip does.
          isScrollable: true,
          tabAlignment: TabAlignment.start,
          tabs: [
            Tab(text: 'Terminals${_n(canTerminal ? _terminals : null)}'),
            Tab(text: 'Services${_n(serviceCount == 0 ? null : serviceCount)}'),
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
              ServicesList(model: _services),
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
    final status = machineStatus(m, DateTime.now());
    // The dot says a bare Connected or Offline; the word is in Details.
    final line = [
      if (status != 'Connected' && status != 'Offline') status,
      if (m.platform.isNotEmpty) platformName(m.platform),
    ].join(' · ');
    return Row(
      children: [
        DeviceIcon(m.deviceType, color: cs.onSurfaceVariant),
        const SizedBox(width: Space.x3),
        Expanded(
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              DotName(
                m.alias,
                state: status,
                on: m.online,
                letters: DotLetters.small,
              ),
              if (line.isNotEmpty)
                Text(
                  line,
                  maxLines: 1,
                  overflow: TextOverflow.ellipsis,
                  style: text.bodySmall?.copyWith(color: cs.onSurfaceVariant),
                ),
            ],
          ),
        ),
      ],
    );
  }
}
