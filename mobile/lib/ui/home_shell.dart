import 'package:material_ui/material_ui.dart';

import '../state/app_models.dart';
import '../state/errors.dart';
import '../theme/motion.dart';
import '../theme/space.dart';
import '../widgets/copy.dart';
import '../widgets/states.dart';
import 'app_drawer.dart';
import 'files/choose_machine_sheet.dart';
import 'files/files_screen.dart';
import 'lists.dart';
import 'machines_screen.dart';
import 'settings_screen.dart';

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
  late final AppModels _models;
  final _search = TextEditingController();
  var _page = Destination.machines;

  @override
  void initState() {
    super.initState();
    _models = AppScope.read(context);
    _models.files.addListener(_files);
    WidgetsBinding.instance.addPostFrameCallback((_) => _files());
  }

  @override
  void dispose() {
    _models.files.removeListener(_files);
    _search.dispose();
    super.dispose();
  }

  /// Files shared into the app: open Files and ask which machine gets them.
  Future<void> _files() async {
    final files = _models.files;
    if (!mounted || _prompting || files.incoming.isEmpty) return;
    _prompting = true;
    final incoming = files.takeIncoming();
    setState(() => _page = Destination.files);
    await chooseMachineAndSend(context, incoming);
    _prompting = false;
  }

  void _select(Destination d) {
    Navigator.of(context).pop(); // the drawer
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

  Widget _title() {
    if (_page != Destination.machines) return Text(_page.label);
    return TextField(
      controller: _search,
      textInputAction: TextInputAction.search,
      decoration: InputDecoration(
        hintText: 'Search machines',
        filled: false,
        border: InputBorder.none,
        enabledBorder: InputBorder.none,
        focusedBorder: InputBorder.none,
        suffixIcon: ListenableBuilder(
          listenable: _search,
          builder: (context, _) => _search.text.isEmpty
              ? const SizedBox.shrink()
              : IconButton(
                  tooltip: 'Clear search',
                  onPressed: _search.clear,
                  icon: const Icon(Icons.close),
                ),
        ),
      ),
    );
  }

  Widget _body() => switch (_page) {
    Destination.machines => MachinesScreen(search: _search),
    Destination.terminals => const TerminalsList(),
    Destination.previews => const PreviewsList(),
    Destination.tunnels => const TunnelsList(),
    Destination.files => const FilesScreen(),
  };

  @override
  Widget build(BuildContext context) {
    final models = AppScope.of(context);
    return PopScope(
      // Back from another page goes to Machines before it leaves the app.
      canPop: _page == Destination.machines,
      onPopInvokedWithResult: (didPop, _) {
        if (!didPop) setState(() => _page = Destination.machines);
      },
      child: Scaffold(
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
        appBar: AppBar(
          title: _title(),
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
            ListenableBuilder(
              listenable: models.session,
              builder: (context, _) {
                final who =
                    models.session.account?.displayName.isNotEmpty == true
                    ? models.session.account!.displayName
                    : (models.session.account?.email ?? '');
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
            ),
            const SizedBox(width: Space.x2),
          ],
        ),
        body: ListenableBuilder(
          listenable: models.session,
          builder: (context, _) => Column(
            children: [
              AnimatedSize(
                duration: Motion.of(context, Motion.short4),
                child: models.session.online
                    ? const SizedBox(width: double.infinity)
                    : const OfflineBanner(),
              ),
              Expanded(
                child: Center(
                  child: ConstrainedBox(
                    constraints: const BoxConstraints(maxWidth: 720),
                    child: _body(),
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
