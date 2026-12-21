import 'dart:async';

import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../state/errors.dart';
import '../theme/motion.dart';
import '../theme/space.dart';
import '../widgets/copy.dart';
import '../widgets/fade_on_change.dart';
import '../widgets/states.dart';
import 'app_drawer.dart';
import 'files/choose_machine_sheet.dart';
import 'files/files_screen.dart';
import 'lists.dart';
import 'machines_screen.dart';
import 'private_dns_notice.dart';
import 'settings_screen.dart';
import 'update_banner.dart';

/// The app's one scaffold: the console's sidebar as a drawer, and the chosen page under the app bar. On Machines the
/// app bar is the search field (☰ Search machines, avatar); the VPN switch heads the list. Settings opens from the
/// avatar; the console pages the app does not show open in the browser.
class HomeShell extends StatefulWidget {
  const HomeShell({super.key});

  @override
  State<HomeShell> createState() => _HomeShellState();
}

class _HomeShellState extends State<HomeShell> {
  bool _prompting = false;

  /// The shared files the open machine list is about; null when none is open.
  List<LocalFile>? _asking;
  late final AppModels _models;
  final _search = TextEditingController();
  var _page = Destination.machines;
  final _visited = {Destination.machines};
  late int _generation;
  final _scaffold = GlobalKey<ScaffoldState>();

  @override
  void initState() {
    super.initState();
    _models = AppScope.read(context);
    _models.files.addListener(_files);
    _models.workspace.addListener(_workspace);
    _generation = _models.workspace.generation;
    WidgetsBinding.instance.addPostFrameCallback((_) {
      // Said when the app started over in another account (after a sign-out the server did not hear of).
      final notice = _models.workspace.takeNotice();
      if (notice != null && mounted) showMessage(context, notice);
      unawaited(_files());
    });
  }

  @override
  void dispose() {
    _models.files.removeListener(_files);
    _models.workspace.removeListener(_workspace);
    _search.dispose();
    super.dispose();
  }

  /// Another workspace is in use: every screen that was open showed the old one, so go back to Machines (the
  /// drawer, the switcher and anything pushed above close) and say why when the core did.
  void _workspace() {
    final workspace = _models.workspace;
    if (!mounted || workspace.generation == _generation) return;
    // Shared files whose machine list is open go back to waiting: the sheet closes below and asks again at Home.
    final asking = _asking;
    if (asking != null) _models.files.addIncoming(asking);
    _generation = workspace.generation;
    _models.routes.closeAboveFirst();
    _scaffold.currentState?.closeDrawer(); // a drawer is no route of its own
    _search.clear();
    setState(() {
      _page = Destination.machines;
      _visited.removeWhere((d) => d != Destination.machines);
    });
    final notice = workspace.takeNotice();
    if (notice != null) showMessage(context, notice);
    unawaited(_files());
  }

  /// Files shared into the app: open Files and ask which machine gets them.
  Future<void> _files() async {
    final files = _models.files;
    if (!mounted || _prompting || files.incoming.isEmpty) return;
    // A switch of workspace is being applied: _workspace asks once the screens are back at Home.
    if (_models.workspace.generation != _generation) return;
    _prompting = true;
    final incoming = _asking = files.takeIncoming();
    setState(() => _page = Destination.files);
    await chooseMachineAndSend(context, incoming);
    _asking = null;
    _prompting = false;
    // Files that went back to waiting while the sheet was open (a switch closed it) are asked about now.
    unawaited(_files());
  }

  void _select(Destination d) {
    Navigator.of(context).pop(); // the drawer
    if (d != _page) {
      _models.lists.refresh({d.name});
      if (d == Destination.machines) {
        unawaited(_models.machines.load(silent: true));
      }
    }
    setState(() => _page = d);
  }

  void _openSettings() {
    Navigator.of(context).push(
      MaterialPageRoute<void>(
        builder: (_) => Scaffold(
          appBar: AppBar(title: const Text('Settings')),
          body: const SettingsScreen(),
        ),
      ),
    );
  }

  Future<void> _web(WebPage page) async {
    Navigator.of(context).pop();
    final core = _models.core;
    try {
      final base = Uri.parse(await core.consoleUrl());
      await core.openBrowser(base.resolve(page.path).toString());
    } catch (e) {
      if (mounted) showMessage(context, errorText(e));
    }
  }

  Widget _avatar() {
    final session = _models.session;
    return ListenableBuilder(
      listenable: session,
      builder: (context, _) {
        final who = session.account?.displayName.isNotEmpty == true
            ? session.account!.displayName
            : (session.account?.email ?? '');
        return IconButton(
          tooltip: 'Account and settings',
          onPressed: _openSettings,
          icon: CircleAvatar(
            radius: 14,
            child: Text(
              who.isEmpty
                  ? '?'
                  : String.fromCharCode(who.runes.first).toUpperCase(),
            ),
          ),
        );
      },
    );
  }

  /// The Machines page's top: one M3 search bar holding the menu button, the hint and the avatar (Gmail's pattern).
  Widget _searchBar() => SafeArea(
    bottom: false,
    child: Padding(
      padding: const EdgeInsets.fromLTRB(
        Space.x4,
        Space.x2,
        Space.x4,
        Space.x2,
      ),
      child: ListenableBuilder(
        listenable: _search,
        builder: (context, _) => SearchBar(
          controller: _search,
          hintText: 'Search machines',
          elevation: const WidgetStatePropertyAll(0),
          textInputAction: TextInputAction.search,
          leading: IconButton(
            tooltip: MaterialLocalizations.of(context).openAppDrawerTooltip,
            onPressed: () => Scaffold.of(context).openDrawer(),
            icon: const Icon(Icons.menu),
          ),
          trailing: [
            if (_search.text.isNotEmpty)
              IconButton(
                tooltip: 'Clear search',
                onPressed: _search.clear,
                icon: const Icon(Icons.close),
              ),
            _avatar(),
          ],
        ),
      ),
    ),
  );

  Widget _pageFor(Destination d) => switch (d) {
    Destination.machines => MachinesScreen(search: _search),
    Destination.terminals => const TerminalsList(),
    Destination.previews => const PreviewsList(),
    Destination.tunnels => const TunnelsList(),
    Destination.files => const FilesScreen(),
  };

  /// Every page opened so far stays built (its list, scroll and search are as it was left); the first visit builds
  /// it. A page chosen again reads quietly behind what it shows.
  Widget _body() {
    _visited.add(_page);
    return FadeOnChange(
      value: _page,
      child: IndexedStack(
        index: _page.index,
        children: [
          for (final d in Destination.values)
            _visited.contains(d) ? _pageFor(d) : const SizedBox.shrink(),
        ],
      ),
    );
  }

  @override
  Widget build(BuildContext context) {
    final models = AppScope.of(context);
    // Back from another page goes to Machines before it leaves the app; on Machines, back first closes the search.
    return ListenableBuilder(
      listenable: _search,
      builder: (context, child) => PopScope(
        canPop: _page == Destination.machines && _search.text.isEmpty,
        onPopInvokedWithResult: (didPop, _) {
          if (didPop) return;
          if (_page != Destination.machines) {
            setState(() => _page = Destination.machines);
          } else {
            _search.clear();
            FocusManager.instance.primaryFocus?.unfocus();
          }
        },
        child: child!,
      ),
      child: Scaffold(
        key: _scaffold,
        drawer: Builder(
          builder: (context) => AppDrawer(
            current: _page,
            onSelect: _select,
            onWeb: _web,
            onSettings: () {
              Navigator.of(context).pop();
              _openSettings();
            },
          ),
        ),
        appBar: _page == Destination.machines
            ? null
            : AppBar(
                title: Text(_page.label),
                actions: [
                  // The console's Send files, top right of its Files page.
                  if (_page == Destination.files)
                    ListenableBuilder(
                      listenable: models.machines,
                      builder: (context, _) => IconButton(
                        tooltip: 'Send files',
                        onPressed: noMachineTakesFiles(models.machines)
                            ? null
                            : () => pickAndSend(context),
                        icon: const Icon(Icons.send),
                      ),
                    ),
                  _avatar(),
                  const SizedBox(width: Space.x2),
                ],
              ),
        body: ListenableBuilder(
          listenable: models.session,
          builder: (context, _) => Column(
            children: [
              if (_page == Destination.machines) _searchBar(),
              AnimatedSize(
                duration: Motion.of(context, Motion.short4),
                child: models.session.online
                    ? const SizedBox(width: double.infinity)
                    : const OfflineBanner(),
              ),
              if (models.session.updateRequired) const UpdateBanner(),
              ListenableBuilder(
                listenable: models.vpn,
                builder: (context, _) => models.vpn.state.privateDns == null
                    ? const SizedBox(width: double.infinity)
                    : PrivateDnsNotice(host: models.vpn.state.privateDns!),
              ),
              Expanded(
                child: Center(
                  child: ConstrainedBox(
                    constraints: const BoxConstraints(maxWidth: 720),
                    // A new key per workspace: the lists fetch again instead of keeping the last one's rows.
                    child: KeyedSubtree(
                      key: ValueKey(_generation),
                      child: _body(),
                    ),
                  ),
                ),
              ),
            ],
          ),
        ),
      ),
    );
  }
}
