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
  previews('Previews', Icons.visibility_outlined, Icons.visibility),
  tunnels('Tunnels', Icons.cable_outlined, Icons.cable),
  files('Files', Icons.folder_outlined, Icons.folder);

  const Destination(this.label, this.icon, this.selectedIcon);

  final String label;
  final IconData icon;
  final IconData selectedIcon;
}

/// A console page the app does not show itself: it opens in the browser, where the console has it.
typedef WebPage = ({String label, IconData icon, String path});

/// The console sidebar (console/lib/sections.ts) 1:1: the same entries under the same headings, in the same order.
/// Machines stands alone; Connect is Terminals, Previews, Tunnels, Files; the rest open the console.
const webGroups = <(String, List<WebPage>)>[
  (
    'Configure',
    [
      (label: 'Recipes', icon: Icons.receipt_long_outlined, path: '/recipes'),
      (label: 'Environment', icon: Icons.key_outlined, path: '/environment'),
      (label: 'Config sync', icon: Icons.sync_alt, path: '/config'),
      (label: 'Network', icon: Icons.share_outlined, path: '/network'),
    ],
  ),
  (
    'Monitor',
    [
      (label: 'Usage', icon: Icons.bar_chart, path: '/usage'),
      (label: 'Logs', icon: Icons.history, path: '/logs'),
    ],
  ),
  (
    'Workspace',
    [
      (label: 'Team', icon: Icons.groups_outlined, path: '/team'),
      (label: 'Access', icon: Icons.verified_user_outlined, path: '/access'),
      (
        label: 'API tokens',
        icon: Icons.lock_outline,
        path: '/settings/api-tokens',
      ),
      (label: 'Billing', icon: Icons.credit_card_outlined, path: '/billing'),
    ],
  ),
];

class AppDrawer extends StatelessWidget {
  const AppDrawer({
    super.key,
    required this.current,
    required this.onSelect,
    required this.onWeb,
    required this.onSettings,
  });

  final Destination current;
  final void Function(Destination) onSelect;
  final void Function(WebPage) onWeb;
  final VoidCallback onSettings;

  Widget _tile(BuildContext context, Destination d, {Widget? trailing}) =>
      ListTile(
        leading: Icon(current == d ? d.selectedIcon : d.icon),
        title: Text(d.label),
        selected: current == d,
        selectedTileColor: Theme.of(context).colorScheme.secondaryContainer,
        shape: const StadiumBorder(),
        contentPadding: const EdgeInsets.symmetric(horizontal: Space.x4),
        trailing: trailing,
        onTap: () => onSelect(d),
      );

  @override
  Widget build(BuildContext context) {
    final models = AppScope.of(context);
    final inset = MediaQuery.viewPaddingOf(context);
    return Drawer(
      // The list starts below the status bar and is clipped there. A ListTile's colour is painted by the nearest
      // Material, not by the list, so the list gets a Material of its own inside the clip: otherwise a scrolled
      // pill is drawn over the status bar (the Drawer's own Material is as tall as the screen).
      child: Padding(
        padding: EdgeInsets.only(top: inset.top),
        child: ClipRect(
          child: Material(
            type: MaterialType.transparency,
            child: ListenableBuilder(
              listenable: Listenable.merge([models.files, models.session]),
              builder: (context, _) {
                final waiting = models.files.inbox.length;
                return ListView(
                  padding: EdgeInsets.fromLTRB(
                    Space.x3,
                    0,
                    Space.x3,
                    inset.bottom + Space.x3,
                  ),
                  children: [
                    // Material 3's drawer header: 16 above and 16 below the lockup, 28 from the edge as the items' text.
                    const Padding(
                      padding: EdgeInsets.fromLTRB(
                        Space.x4,
                        Space.x4,
                        Space.x4,
                        Space.x4,
                      ),
                      child: Align(
                        alignment: Alignment.centerLeft,
                        child: BrandLockup(),
                      ),
                    ),
                    const WorkspaceTile(),
                    const SizedBox(height: Space.x2),
                    _tile(context, Destination.machines),
                    const SectionHeader('Connect'),
                    _tile(context, Destination.terminals),
                    _tile(context, Destination.previews),
                    _tile(context, Destination.tunnels),
                    _tile(
                      context,
                      Destination.files,
                      trailing: waiting > 0
                          ? Badge(label: Text('$waiting'))
                          : null,
                    ),
                    for (final (group, pages) in webGroups) ...[
                      SectionHeader(group),
                      for (final p in pages)
                        ListTile(
                          leading: Icon(p.icon),
                          title: Text(p.label),
                          shape: const StadiumBorder(),
                          contentPadding: const EdgeInsets.symmetric(
                            horizontal: Space.x4,
                          ),
                          trailing: Icon(
                            Icons.open_in_new,
                            size: 18,
                            color: Theme.of(context)
                                .colorScheme
                                .onSurfaceVariant,
                          ),
                          onTap: () => onWeb(p),
                        ),
                    ],
                    const Divider(height: Space.x6),
                    ListTile(
                      leading: const Icon(Icons.settings_outlined),
                      title: const Text('Settings'),
                      shape: const StadiumBorder(),
                      contentPadding: const EdgeInsets.symmetric(
                        horizontal: Space.x4,
                      ),
                      onTap: onSettings,
                    ),
                  ],
                );
              },
            ),
          ),
        ),
      ),
    );
  }
}
