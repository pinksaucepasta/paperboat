import 'package:material_ui/material_ui.dart';

import '../state/app_models.dart';
import '../theme/space.dart';
import '../widgets/brand_mark.dart';
import '../widgets/section_header.dart';
import 'workspace_switcher.dart';

/// The screens the app shows itself, in the console sidebar's order.
enum Destination {
  machines('Machines', Icons.laptop_mac_outlined, Icons.laptop_mac),
  terminals('Terminals', Icons.terminal_outlined, Icons.terminal),
  tunnels('Tunnels', Icons.cable_outlined, Icons.cable),
  files('Files', Icons.folder_outlined, Icons.folder),
  usage('Usage', Icons.bar_chart, Icons.bar_chart);

  const Destination(this.label, this.icon, this.selectedIcon);

  final String label;
  final IconData icon;
  final IconData selectedIcon;
}

/// The app's navigation drawer as Material 3's own navigation drawer: it keeps the status-bar inset, clips the scrolled
/// list and paints the selected pill itself. Everything that is not one of the app's own pages goes in as a child.
class AppDrawer extends StatelessWidget {
  const AppDrawer({
    super.key,
    required this.current,
    required this.onSelect,
    required this.onConsole,
    required this.onSettings,
    this.pinned = false,
  });

  /// Always beside the page (a tablet), not over it: no shadow, no rounded end.
  final bool pinned;
  final Destination current;
  final void Function(Destination) onSelect;
  final VoidCallback onConsole;
  final VoidCallback onSettings;

  /// A child that is not a destination gets the side margin the destinations get from the drawer.
  Widget _inset(Widget child) => Padding(
    padding: const EdgeInsets.symmetric(horizontal: Space.x3),
    child: child,
  );

  /// The stock destination lays its label out in a Row with no width limit, so a long label (a large text size) runs
  /// off the drawer. This is what is left of the 304 dp drawer's tile (12 + 12 margin, 16 + 24 + 12 before the label).
  static const _labelWidth = 228.0;

  // The stock destination has no trailing slot, so Files' count sits on its icon. One icon, chosen here, so that exactly
  // one badge is built.
  NavigationDrawerDestination _destination(Destination d, int waiting) {
    final data = current == d ? d.selectedIcon : d.icon;
    return NavigationDrawerDestination(
      icon: d == Destination.files && waiting > 0
          ? Badge(label: Text('$waiting'), child: Icon(data))
          : Icon(data),
      label: ConstrainedBox(
        constraints: const BoxConstraints(maxWidth: _labelWidth),
        child: Text(d.label, maxLines: 1, overflow: TextOverflow.ellipsis),
      ),
    );
  }

  /// The label style the destinations get from the drawer theme, so every row reads alike: Open console and Settings
  /// are ListTiles, whose own title is larger and lighter.
  TextStyle? _rowStyle(BuildContext context) {
    final theme = Theme.of(context);
    final label = theme.navigationDrawerTheme.labelTextStyle?.resolve({});
    return (label ?? theme.textTheme.labelLarge)?.copyWith(
      color: theme.colorScheme.onSurfaceVariant,
    );
  }

  @override
  Widget build(BuildContext context) {
    final models = AppScope.of(context);
    final cs = Theme.of(context).colorScheme;
    return ListenableBuilder(
      listenable: models.files,
      builder: (context, _) {
        final waiting = models.files.waiting;
        return NavigationDrawer(
          backgroundColor: pinned ? cs.surfaceContainerLow : null,
          selectedIndex: current.index,
          onDestinationSelected: (i) => onSelect(Destination.values[i]),
          children: [
            // Material 3's drawer header: 16 above and 16 below the lockup, 28 from the edge as the items' text.
            _inset(
              const Padding(
                padding: EdgeInsets.all(Space.x4),
                child: Align(
                  alignment: Alignment.centerLeft,
                  child: BrandLockup(),
                ),
              ),
            ),
            _inset(const WorkspaceTile()),
            const SizedBox(height: Space.x2),
            _destination(Destination.machines, waiting),
            _inset(const SectionHeader('Connect')),
            for (final d in Destination.values.sublist(
              1,
              Destination.usage.index,
            ))
              _destination(d, waiting),
            _inset(const SectionHeader('Monitor')),
            _destination(Destination.usage, waiting),
            _inset(const Divider(height: Space.x6)),
            _inset(
              ListTile(
                leading: const Icon(Icons.language),
                title: const Text('Open console'),
                titleTextStyle: _rowStyle(context),
                minTileHeight: 56,
                horizontalTitleGap:
                    Space.x3, // the destinations' icon-to-label gap
                shape: const StadiumBorder(),
                contentPadding: const EdgeInsets.symmetric(
                  horizontal: Space.x4,
                ),
                trailing: Icon(
                  Icons.open_in_new,
                  size: 18,
                  color: cs.onSurfaceVariant,
                ),
                onTap: onConsole,
              ),
            ),
            _inset(
              ListTile(
                leading: const Icon(Icons.settings_outlined),
                title: const Text('Settings'),
                titleTextStyle: _rowStyle(context),
                minTileHeight: 56,
                horizontalTitleGap: Space.x3,
                shape: const StadiumBorder(),
                contentPadding: const EdgeInsets.symmetric(
                  horizontal: Space.x4,
                ),
                onTap: onSettings,
              ),
            ),
            // The drawer's own safe area stops at the bottom edge: the last row stays above the navigation bar.
            SizedBox(
              height: MediaQuery.viewPaddingOf(context).bottom + Space.x3,
            ),
          ],
        );
      },
    );
  }
}
