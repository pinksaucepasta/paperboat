import 'package:animations/animations.dart';
import 'package:flutter/material.dart';
import 'package:phosphor_flutter/phosphor_flutter.dart';

import '../state/app_models.dart';
import '../theme/motion.dart';
import '../widgets/states.dart';
import 'files/choose_machine_sheet.dart';
import 'files/files_screen.dart';
import 'machines_screen.dart';
import 'settings_screen.dart';
import 'vpn_screen.dart';

class _Tab {
  const _Tab(this.label, this.icon, this.selectedIcon, this.body);
  final String label;
  final IconData icon;
  final IconData selectedIcon;
  final Widget body;
}

const _tabs = [
  _Tab(
    'Machines',
    PhosphorIconsRegular.desktop,
    PhosphorIconsFill.desktop,
    MachinesScreen(),
  ),
  _Tab(
    'Files',
    PhosphorIconsRegular.folderSimple,
    PhosphorIconsFill.folderSimple,
    FilesScreen(),
  ),
  _Tab(
    'VPN',
    PhosphorIconsRegular.shieldCheck,
    PhosphorIconsFill.shieldCheck,
    VpnScreen(),
  ),
  _Tab(
    'Settings',
    PhosphorIconsRegular.gear,
    PhosphorIconsFill.gear,
    SettingsScreen(),
  ),
];

/// Bottom navigation on phones, a rail from 600dp (tablets, TV).
class HomeShell extends StatefulWidget {
  const HomeShell({super.key});

  @override
  State<HomeShell> createState() => _HomeShellState();
}

class _HomeShellState extends State<HomeShell> {
  int _index = 0;
  int _previous = 0;
  bool _prompting = false;
  late final AppModels _models;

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
    super.dispose();
  }

  /// Files shared into the app: show the Files tab and ask which machine gets them.
  Future<void> _files() async {
    final files = _models.files;
    if (!mounted || _prompting || files.incoming.isEmpty) return;
    _prompting = true;
    setState(() => _select(1));
    final incoming = files.takeIncoming();
    await chooseMachineAndSend(context, incoming);
    _prompting = false;
  }

  void _select(int i) {
    _previous = _index;
    _index = i;
  }

  @override
  Widget build(BuildContext context) {
    final models = AppScope.of(context);
    final wide = MediaQuery.sizeOf(context).width >= 600;
    final content = ListenableBuilder(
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
            child: PageTransitionSwitcher(
              reverse: _index < _previous,
              duration: Motion.of(context, Motion.medium2),
              transitionBuilder: (child, primary, secondary) =>
                  SharedAxisTransition(
                    animation: primary,
                    secondaryAnimation: secondary,
                    transitionType: SharedAxisTransitionType.horizontal,
                    fillColor: Colors.transparent,
                    child: child,
                  ),
              child: KeyedSubtree(
                key: ValueKey(_index),
                child: _tabs[_index].body,
              ),
            ),
          ),
        ],
      ),
    );
    return Scaffold(
      appBar: AppBar(title: Text(_tabs[_index].label)),
      body: wide
          ? Row(
              children: [
                FocusTraversalGroup(
                  child: NavigationRail(
                    selectedIndex: _index,
                    labelType: NavigationRailLabelType.all,
                    onDestinationSelected: (i) => setState(() => _select(i)),
                    destinations: [
                      for (final t in _tabs)
                        NavigationRailDestination(
                          icon: PhosphorIcon(t.icon),
                          selectedIcon: PhosphorIcon(t.selectedIcon),
                          label: Text(t.label),
                        ),
                    ],
                  ),
                ),
                const VerticalDivider(width: 1),
                Expanded(child: content),
              ],
            )
          : content,
      bottomNavigationBar: wide
          ? null
          : NavigationBar(
              selectedIndex: _index,
              onDestinationSelected: (i) => setState(() => _select(i)),
              destinations: [
                for (final t in _tabs)
                  NavigationDestination(
                    icon: PhosphorIcon(t.icon),
                    selectedIcon: PhosphorIcon(t.selectedIcon),
                    label: t.label,
                  ),
              ],
            ),
    );
  }
}
