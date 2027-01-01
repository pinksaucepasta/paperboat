import 'dart:async';

import 'package:material_ui/material_ui.dart';

import '../core/events.dart';
import '../core/models.dart';
import '../state/app_models.dart';
import '../state/errors.dart';
import '../theme/motion.dart';
import '../theme/space.dart';
import '../widgets/search_field.dart';
import '../widgets/copy.dart';
import '../widgets/drawer_swipe.dart';
import '../widgets/fade_on_change.dart';
import '../widgets/states.dart';
import 'app_drawer.dart';
import 'company_sign_in.dart';
import 'files/choose_machine_sheet.dart';
import 'files/files_screen.dart';
import 'lists.dart';
import 'machine_actions.dart';
import 'machines_screen.dart';
import 'open_url.dart';
import 'settings_screen.dart';
import 'update_banner.dart';
import 'usage_screen.dart';

/// The app's one scaffold: the console's sidebar as a drawer (beside the page on a tablet), and the chosen page under the
/// app bar. On Machines the app bar is the search field (☰ Search machines, avatar); the VPN switch heads the list.
/// Settings opens from the avatar; the console pages the app does not show open in the browser.
class HomeShell extends StatefulWidget {
  const HomeShell({super.key});

  @override
  State<HomeShell> createState() => _HomeShellState();
}

class _HomeShellState extends State<HomeShell> {
  bool _prompting = false;
  bool _switching = false;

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
    _models.filesWanted.addListener(_openFiles);
    _models.terminalWanted.addListener(_openWanted);
    _models.machines.addListener(_openWanted);
    _models.serverLink.addListener(_refuseServerLink);
    WidgetsBinding.instance.addPostFrameCallback((_) => _refuseServerLink());
    _generation = _models.workspace.generation;
    WidgetsBinding.instance.addPostFrameCallback((_) {
      // Said when the app started over in another account (after a sign-out the server did not hear of).
      final notice = _models.workspace.takeNotice();
      if (notice != null && mounted) showMessage(context, notice);
      _openFiles();
      _openWanted();
      unawaited(_files());
    });
  }

  @override
  void dispose() {
    _models.files.removeListener(_files);
    _models.workspace.removeListener(_workspace);
    _models.filesWanted.removeListener(_openFiles);
    _models.terminalWanted.removeListener(_openWanted);
    _models.machines.removeListener(_openWanted);
    _models.serverLink.removeListener(_refuseServerLink);
    _search.dispose();
    super.dispose();
  }

  /// Another workspace is in use: every screen that was open showed the old one, so go back to Machines (the
  /// drawer, the switcher and anything pushed above close) and say why when the core did.
  void _workspace() {
    final workspace = _models.workspace;
    if (!mounted) return;
    if (workspace.generation == _generation) {
      final notice = workspace.takeNotice();
      if (notice != null) showMessage(context, notice);
      return;
    }
    // Shared files whose machine list is open go back to waiting: the sheet closes below and asks again at Home.
    final asking = _asking;
    if (asking != null) _models.files.addIncoming(asking);
    _generation = workspace.generation;
    if (_models.terminalWanted.value?.workspace != workspace.current?.id) {
      _models.terminalWanted.value = null; // another workspace was chosen since
    }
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

  /// A file notification was tapped: Files, whatever was open.
  /// A server link while signed in: the account stays on its own server, so say what to do.
  void _refuseServerLink() {
    final address = _models.serverLink.value;
    if (address == null || !mounted) return;
    _models.serverLink.value = null;
    showMessage(context, 'Sign out before using $address.');
  }

  void _openFiles() {
    if (!mounted || !_models.filesWanted.value) return;
    _models.filesWanted.value = false;
    _models.routes.closeAboveFirst();
    _scaffold.currentState?.closeDrawer();
    _models.files.chooseScope(null);
    setState(() => _page = Destination.files);
  }

  /// "Claude needs you" was tapped: that terminal, whatever was open; once its machine is known, after a cold start.
  void _openWanted() {
    final wanted = _models.terminalWanted.value;
    if (!mounted || wanted == null || _switching) return;
    if (wanted.workspace != (_models.workspace.current?.id ?? 'personal')) {
      unawaited(_switchFor(wanted));
      return;
    }
    final machine = _models.machines.byId(wanted.machineId);
    if (machine == null) {
      if (!_models.machines.read) return;
      _models.terminalWanted.value = null;
      showMessage(context, 'That terminal is no longer available.');
      return;
    }
    _models.terminalWanted.value = null;
    _models.routes.closeAboveFirst();
    _scaffold.currentState?.closeDrawer();
    unawaited(
      openTerminal(
        context,
        machine,
        sessionId: wanted.sessionId,
        name: wanted.name,
      ),
    );
  }

  /// The terminal is in another workspace: the app goes there, and opens it once that one's machines are read.
  Future<void> _switchFor(OpenTerminalEvent wanted) async {
    _switching = true;
    try {
      await _models.workspace.switchTo(wanted.workspace);
    } catch (e) {
      _models.terminalWanted.value = null;
      if (mounted) showMessage(context, errorText(e));
    } finally {
      _switching = false;
    }
    _openWanted();
  }

  /// Files shared into the app: open Files and ask which device gets them.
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

  void _show(Destination d) {
    if (d == _page) return;
    final again = _visited.contains(d);
    setState(() => _page = d);
    if (d == Destination.machines) {
      unawaited(_models.machines.load(silent: true));
    } else if (again) {
      // Once it is the page on screen: only what shows reads, and a page opened for the first time does so anyway.
      WidgetsBinding.instance.addPostFrameCallback(
        (_) => _models.lists.refresh({d.name}),
      );
    }
  }

  void _select(Destination d) {
    _scaffold.currentState?.closeDrawer();
    _show(d);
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

  Widget _avatar() {
    final session = _models.session;
    return ListenableBuilder(
      listenable: Listenable.merge([session, _models.settings]),
      builder: (context, _) {
        final who = session.account?.displayName.isNotEmpty == true
            ? session.account!.displayName
            : _models.settings.shownEmail(
                session.account?.id ?? '',
                session.account?.email ?? '',
              );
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

  /// The drawer's button, with a dot while something in it waits; none when the drawer is always beside the page.
  Widget? _menu(bool pinned) => pinned
      ? null
      : ListenableBuilder(
          listenable: _models.files,
          // Its icon and the text after it sit where a search box's do.
          builder: (context, _) => Padding(
            padding: const EdgeInsets.only(left: Space.x1),
            child: IconButton(
              tooltip: MaterialLocalizations.of(context).openAppDrawerTooltip,
              onPressed: () => _scaffold.currentState?.openDrawer(),
              color: Theme.of(context).colorScheme.onSurfaceVariant,
              icon: Transform.translate(
                offset: const Offset(2, 0),
                child: Badge(
                  isLabelVisible: _models.files.waiting > 0,
                  smallSize: 8,
                  child: const Icon(Icons.menu, size: 20),
                ),
              ),
            ),
          ),
        );

  /// The Machines page's top: one M3 search bar holding the menu button, the hint and the avatar. In a
  /// team it says which, as the machines are the team's.
  Widget _searchBar(bool pinned) => SafeArea(
    bottom: false,
    child: Padding(
      padding: const EdgeInsets.symmetric(
        horizontal: Space.x4,
        vertical: Space.x2,
      ),
      child: Center(
        heightFactor: 1,
        child: ConstrainedBox(
          constraints: const BoxConstraints(maxWidth: Space.page),
          child: ListenableBuilder(
            listenable: Listenable.merge([_search, _models.workspace]),
            builder: (context, _) {
              final workspace = _models.workspace.current;
              return SearchBar(
                controller: _search,
                hintText: workspace?.kind == 'team'
                    ? 'Search machines in ${workspace!.name}'
                    : 'Search machines',
                textInputAction: TextInputAction.search,
                leading: _menu(pinned) ?? const SearchIcon(),
                trailing: [
                  if (_search.text.isNotEmpty)
                    IconButton(
                      tooltip: 'Clear search',
                      onPressed: _search.clear,
                      icon: const Icon(Icons.close, size: 20),
                    ),
                  // 20 from the edge, as the icon on the other side.
                  Padding(
                    padding: const EdgeInsets.only(right: 10),
                    child: _avatar(),
                  ),
                ],
              );
            },
          ),
        ),
      ),
    ),
  );

  /// What the page makes: a terminal, or a send. Nothing on the pages that only list.
  Widget? _fab() => switch (_page) {
    Destination.terminals => ListenableBuilder(
      listenable: _models.machines,
      builder: (context, _) => _models.machines.machines.isEmpty
          ? const SizedBox.shrink()
          : FloatingActionButton.extended(
              heroTag: 'new-terminal',
              onPressed: () => newTerminal(context),
              icon: const Icon(Icons.add),
              label: const Text('New terminal'),
            ),
    ),
    Destination.files => ListenableBuilder(
      listenable: _models.machines,
      builder: (context, _) => noMachineTakesFiles(_models.machines)
          ? const SizedBox.shrink()
          : FloatingActionButton.extended(
              heroTag: 'send-files',
              onPressed: () => sendFromFiles(context),
              icon: const Icon(Icons.send),
              label: const Text('Send files'),
            ),
    ),
    _ => null,
  };

  /// Back: closes the drawer, then ends a selection, then a search, then goes to Machines, and only then leaves.
  void _back() {
    final scaffold = _scaffold.currentState;
    if (scaffold?.isDrawerOpen ?? false) return scaffold!.closeDrawer();
    if (_page == Destination.files && _models.files.selecting) {
      return; // the Inbox ends its selection itself
    }
    if (_page != Destination.machines) {
      setState(() => _page = Destination.machines);
    } else {
      _search.clear();
      FocusManager.instance.primaryFocus?.unfocus();
    }
  }

  Widget _pageFor(Destination d) => switch (d) {
    Destination.machines => MachinesScreen(
      search: _search,
      onAllTerminals: () => _show(Destination.terminals),
    ),
    Destination.terminals => const TerminalsList(),
    Destination.tunnels => const TunnelsList(),
    Destination.files => const FilesScreen(),
    Destination.usage => const UsageScreen(),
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
    final size = MediaQuery.sizeOf(context);
    final pinned = size.shortestSide >= 600 && size.width >= 840;
    final drawer = AppDrawer(
      current: _page,
      pinned: pinned,
      onSelect: _select,
      onConsole: () {
        _scaffold.currentState?.closeDrawer();
        unawaited(openConsole(context));
      },
      onSettings: () {
        _scaffold.currentState?.closeDrawer();
        _openSettings();
      },
    );
    return ListenableBuilder(
      listenable: _search,
      builder: (context, child) => PopScope(
        canPop: _page == Destination.machines && _search.text.isEmpty,
        onPopInvokedWithResult: (didPop, _) {
          if (!didPop) _back();
        },
        child: child!,
      ),
      child: pinned
          ? Row(
              children: [
                drawer,
                Expanded(child: _scaffoldFor(pinned: true)),
              ],
            )
          : _scaffoldFor(pinned: false, drawer: drawer),
    );
  }

  Widget _scaffoldFor({required bool pinned, Widget? drawer}) => Scaffold(
    key: _scaffold,
    drawer: drawer,
    floatingActionButton: _fab(),
    appBar: _page == Destination.machines
        ? null
        : AppBar(
            automaticallyImplyLeading: false,
            leading: _menu(pinned),
            title: Text(_page.label),
            actions: [
              if (_page == Destination.files)
                IconButton(
                  tooltip: 'Share files',
                  onPressed: () => shareFromFiles(context),
                  icon: const Icon(Icons.add_link),
                ),
              _avatar(),
              const SizedBox(width: Space.x2),
            ],
          ),
    body: ListenableBuilder(
      listenable: _models.session,
      builder: (context, _) => Column(
        children: [
          if (_page == Destination.machines) _searchBar(pinned),
          MotionSize(
            child: _models.session.online
                ? const SizedBox(width: double.infinity)
                : const OfflineBanner(),
          ),
          if (_models.session.updateRequired) const UpdateBanner(),
          if (_models.session.maintenance case final m?)
            MaintenanceBanner(text: m.text, expectedEnd: m.expectedEnd),
          CompanySignInBanner(_models),
          Expanded(
            child: DrawerSwipe(
              child: Center(
                child: ConstrainedBox(
                  constraints: const BoxConstraints(maxWidth: Space.page),
                  // A new key per workspace: the lists fetch again instead of keeping the last one's rows.
                  child: KeyedSubtree(
                    key: ValueKey(_generation),
                    child: _body(),
                  ),
                ),
              ),
            ),
          ),
        ],
      ),
    ),
  );
}
