import 'dart:async';

import 'package:dynamic_color/dynamic_color.dart';
import 'package:material_ui/material_ui.dart';

import '../core/files_models.dart';
import '../core/models.dart';
import '../state/app_models.dart';
import '../state/errors.dart';
import '../state/settings.dart';
import '../theme/space.dart';
import '../widgets/address_marks.dart';
import '../widgets/copy.dart';
import '../widgets/nav_row.dart';
import '../widgets/section_header.dart';
import '../widgets/sheets.dart';
import 'about_screen.dart';
import 'ca_tutorial_screen.dart';
import 'permissions_screen.dart';
import 'report_problem_screen.dart';
import 'terminal/terminal_settings_screen.dart';
import 'workspace_switcher.dart';

/// Settings: account and device, appearance, terminal, files, browser HTTPS, help and privacy, Sign out.
class SettingsScreen extends StatelessWidget {
  const SettingsScreen({super.key});

  Future<void> _signOut(BuildContext context) async {
    final models = AppScope.of(context);
    final sure = await confirm(
      context,
      title: 'Sign out of Paperboat on this phone?',
      action: 'Sign out',
    );
    if (!sure) return;
    models.haptics.medium();
    try {
      await models.signOut();
    } catch (e) {
      if (context.mounted) showMessage(context, errorText(e));
    }
  }

  Future<void> _setHideEmail(BuildContext context, bool on) async {
    try {
      await AppScope.of(context).setHideEmail(on);
    } catch (e) {
      if (context.mounted) showMessage(context, errorText(e));
    }
  }

  Future<void> _setMode(BuildContext context, TransferMode mode) async {
    try {
      await AppScope.of(context).files.setTransferMode(mode);
    } catch (e) {
      if (context.mounted) showMessage(context, errorText(e));
    }
  }

  void _push(BuildContext context, Widget screen) => unawaited(
    Navigator.of(context).push(MaterialPageRoute<void>(builder: (_) => screen)),
  );

  @override
  Widget build(BuildContext context) {
    final models = AppScope.of(context);
    final cs = Theme.of(context).colorScheme;
    return ListenableBuilder(
      listenable: Listenable.merge([
        models.settings,
        models.session,
        models.cert,
        models.vpn,
        models.files,
        models.reportsTo,
      ]),
      builder: (context, _) {
        final settings = models.settings;
        final account = models.session.account;
        final info = models.session.appInfo;
        return FocusTraversalGroup(
          child: ListView(
            padding: Space.screen(context),
            children: [
              if (account != null)
                _AccountCard(
                  account: account,
                  email: settings.shownEmail(account.id, account.email),
                ),
              if (models.vpn.state.address != null)
                CopyRow(
                  label: 'App IP',
                  value: models.vpn.state.address!,
                  marks: [
                    phoneMark(vpnOn: models.vpn.state.phase == VpnPhase.on),
                  ],
                ),
              const SectionHeader('Appearance'),
              _ThemePicker(settings: settings, models: models),
              SwitchListTile(
                contentPadding: const EdgeInsets.symmetric(
                  horizontal: Space.x4,
                ),
                title: const Text('Vibration feedback'),
                value: settings.haptics,
                onChanged: settings.setHaptics,
              ),
              const SectionHeader('Terminal'),
              NavRow(
                icon: Icons.terminal,
                title: 'Terminal settings',
                subtitle: 'Text size, theme, bell, volume keys and extra keys',
                onTap: () => _push(context, const TerminalSettingsScreen()),
              ),
              const SectionHeader('File transfers'),
              const _SaveFolderRow(),
              // Over relays that are all the owner's own, transfers are always Unlimited.
              if (models.files.transferMode != null &&
                  !models.session.features.contains('own_accounts'))
                RadioGroup<TransferMode>(
                  groupValue: models.files.transferMode,
                  onChanged: (mode) {
                    if (mode != null) unawaited(_setMode(context, mode));
                  },
                  child: Column(
                    children: [
                      for (final mode in TransferMode.values)
                        RadioListTile<TransferMode>(
                          contentPadding: const EdgeInsets.symmetric(
                            horizontal: Space.x4,
                          ),
                          value: mode,
                          title: Text(mode.label),
                          subtitle: Text(mode.detail),
                        ),
                    ],
                  ),
                ),
              const SectionHeader('Browser'),
              _CertRow(installed: models.cert.installed),
              const SectionHeader('Help and privacy'),
              NavRow(
                icon: Icons.admin_panel_settings_outlined,
                title: 'Permissions',
                subtitle: 'Notifications, battery and always-on VPN',
                onTap: () => _push(context, const PermissionsScreen()),
              ),
              NavRow(
                icon: Icons.bug_report_outlined,
                title: 'Report a problem',
                subtitle: 'Send support what Paperboat recorded',
                onTap: () => _push(context, const ReportProblemScreen()),
              ),
              if (account != null)
                SwitchListTile(
                  contentPadding: const EdgeInsets.symmetric(
                    horizontal: Space.x4,
                  ),
                  title: const Text('Hide my email'),
                  subtitle: const Text('In apps, browsers and the menu bar'),
                  value: settings.hideEmail(account.id),
                  onChanged: (on) => unawaited(_setHideEmail(context, on)),
                ),
              SwitchListTile(
                contentPadding: const EdgeInsets.symmetric(
                  horizontal: Space.x4,
                ),
                title: const Text('Send error reports'),
                subtitle: Text(switch (models.reportsTo.value) {
                  ReportsTo.server => 'Crash and error reports go to your server. They never hold your files or terminal text.',
                  // Signed in to Paperboat, only another account on a server of its own makes the core say nobody.
                  ReportsTo.nobody when account != null => 'Nothing is sent from this account while another one on this phone uses its own server.',
                  _ => 'Crash and error reports help fix problems. They never hold your files or terminal text.',
                }),
                value: settings.errorReports,
                onChanged: settings.setErrorReports,
              ),
              NavRow(
                icon: Icons.info_outline,
                title: 'About Paperboat',
                subtitle: info == null ? null : 'Version ${info.version}',
                onTap: () => _push(context, const AboutScreen()),
              ),
              const Divider(height: Space.x6),
              NavRow(
                icon: Icons.logout,
                iconColor: cs.error,
                title: 'Sign out',
                titleColor: cs.error,
                opens: false,
                onTap: () => _signOut(context),
              ),
            ],
          ),
        );
      },
    );
  }
}

class _AccountCard extends StatelessWidget {
  const _AccountCard({required this.account, required this.email});

  final Account account;

  /// The account's address as the app shows it.
  final String email;

  @override
  Widget build(BuildContext context) {
    final initial = (account.displayName.isNotEmpty
        ? account.displayName
        : email);
    return Card.filled(
      margin: const EdgeInsets.all(Space.x4),
      child: ListTile(
        contentPadding: const EdgeInsets.symmetric(
          horizontal: Space.x4,
          vertical: Space.x1,
        ),
        leading: ExcludeSemantics(
          child: CircleAvatar(
            child: Text(
              initial.isEmpty
                  ? '?'
                  : String.fromCharCode(initial.runes.first).toUpperCase(),
            ),
          ),
        ),
        title: Text(
          account.displayName.isNotEmpty ? account.displayName : email,
        ),
        subtitle: account.displayName.isNotEmpty ? Text(email) : null,
        // The account in use, and a way to use another: the accounts signed in on this device, as the drawer lists them.
        trailing: const Icon(Icons.unfold_more),
        onTap: () => showAccountSheet(context),
      ),
    );
  }
}

/// Browser HTTPS: whether this device's certificate is installed; opens the steps.
class _CertRow extends StatelessWidget {
  const _CertRow({required this.installed});

  final bool? installed;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    return NavRow(
      icon: installed == true
          ? Icons.check_circle_outline
          : Icons.workspace_premium_outlined,
      iconColor: installed == true ? cs.success : null,
      title: 'Browser HTTPS',
      good: installed == true ? 'Certificate installed' : null,
      subtitle: switch (installed) {
        true => null,
        false => 'Certificate not installed',
        null => 'Set up so Chrome trusts machine names',
      },
      onTap: () async {
        final models = AppScope.of(context);
        await Navigator.of(context).push(
          MaterialPageRoute<void>(builder: (_) => const CaTutorialScreen()),
        );
        await models.cert.refresh();
      },
    );
  }
}

/// System, Light, Dark as a segmented button; the choice applies at once. Wallpaper colors below it, on Android 12+.
class _ThemePicker extends StatelessWidget {
  const _ThemePicker({required this.settings, required this.models});

  final Settings settings;
  final AppModels models;

  @override
  Widget build(BuildContext context) {
    // Three words beside three icons break "System" in two on a small phone or with large text.
    final icons =
        MediaQuery.sizeOf(context).width >=
        MediaQuery.textScalerOf(context).scale(340);
    return Column(
      children: [
        Padding(
          padding: const EdgeInsets.fromLTRB(Space.x4, Space.x2, Space.x4, 0),
          child: SizedBox(
            width: double.infinity,
            child: SegmentedButton<ThemeMode>(
              showSelectedIcon: false,
              segments: [
                ButtonSegment(
                  value: ThemeMode.system,
                  icon: icons ? const Icon(Icons.contrast) : null,
                  label: const Text('System'),
                ),
                ButtonSegment(
                  value: ThemeMode.light,
                  icon: icons ? const Icon(Icons.light_mode_outlined) : null,
                  label: const Text('Light'),
                ),
                ButtonSegment(
                  value: ThemeMode.dark,
                  icon: icons ? const Icon(Icons.dark_mode_outlined) : null,
                  label: const Text('Dark'),
                ),
              ],
              selected: {settings.themeMode},
              onSelectionChanged: (modes) {
                models.haptics.selection();
                settings.setThemeMode(modes.single);
              },
            ),
          ),
        ),
        // Hidden where the OS gives no wallpaper colors: before Android 12, and off Android.
        DynamicColorBuilder(
          builder: (light, dark) => light == null
              ? const SizedBox.shrink()
              : SwitchListTile(
                  contentPadding: const EdgeInsets.symmetric(
                    horizontal: Space.x4,
                  ),
                  title: const Text('Use wallpaper colors'),
                  subtitle: const Text(
                    'Take the app’s colors from your wallpaper instead of Paperboat blue.',
                  ),
                  value: settings.dynamicColor,
                  onChanged: (on) {
                    models.haptics.selection();
                    settings.setDynamicColor(on);
                  },
                ),
        ),
      ],
    );
  }
}

/// Where received files are saved: the folder's name (Downloads/Paperboat until one is chosen), Choose, and Reset.
class _SaveFolderRow extends StatefulWidget {
  const _SaveFolderRow();

  @override
  State<_SaveFolderRow> createState() => _SaveFolderRowState();
}

class _SaveFolderRowState extends State<_SaveFolderRow> {
  static const _default = 'Downloads/Paperboat';
  String? _folder;

  @override
  void initState() {
    super.initState();
    unawaited(_run(AppScope.read(context).core.saveFolder));
  }

  Future<void> _run(Future<String?> Function() call) async {
    try {
      final folder = await call();
      if (mounted) setState(() => _folder = folder);
    } catch (e) {
      if (mounted) showMessage(context, errorText(e));
    }
  }

  @override
  Widget build(BuildContext context) {
    final core = AppScope.of(context).core;
    return Column(
      children: [
        NavRow(
          icon: Icons.folder_outlined,
          title: 'Save received files to',
          subtitle: _folder ?? _default,
          onTap: () => _run(core.chooseSaveFolder),
        ),
        if (_folder != null)
          Align(
            alignment: Alignment.centerLeft,
            child: Padding(
              padding: const EdgeInsets.symmetric(horizontal: Space.x4),
              child: TextButton(
                onPressed: () => _run(() async {
                  await core.resetSaveFolder();
                  return null;
                }),
                child: const Text('Reset to $_default'),
              ),
            ),
          ),
      ],
    );
  }
}
