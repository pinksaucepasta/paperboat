import 'dart:async';

import 'package:dynamic_color/dynamic_color.dart';
import 'package:material_ui/material_ui.dart';

import '../core/files_models.dart';
import '../core/models.dart';
import '../state/app_models.dart';
import '../state/errors.dart';
import '../state/settings.dart';
import '../theme/app_theme.dart';
import '../theme/space.dart';
import '../widgets/copy.dart';
import '../widgets/nav_row.dart';
import '../widgets/section_header.dart';
import '../widgets/sheets.dart';
import '../widgets/tap_row.dart';
import 'about_screen.dart';
import 'ca_tutorial_screen.dart';
import 'permissions_screen.dart';
import 'report_problem_screen.dart';
import 'terminal/terminal_settings_screen.dart';
import 'workspace_switcher.dart';

/// Settings: account, appearance, browser HTTPS, terminal text size, Help (permissions, report a problem, about), Sign out.
class SettingsScreen extends StatelessWidget {
  const SettingsScreen({super.key});

  Future<void> _signOut(BuildContext context) async {
    final models = AppScope.of(context);
    final sure = await showAppDialog<bool>(
      context,
      builder: (dialog) => AlertDialog(
        title: const Text('Sign out of Paperboat on this device?'),
        actions: [
          TextButton(
            onPressed: () => Navigator.of(dialog).pop(false),
            child: const Text('Cancel'),
          ),
          TextButton(
            style: TextButton.styleFrom(
              foregroundColor: Theme.of(dialog).colorScheme.error,
            ),
            onPressed: () => Navigator.of(dialog).pop(true),
            child: const Text('Sign out'),
          ),
        ],
      ),
    );
    if (sure != true) return;
    models.haptics.medium();
    try {
      await models.signOut();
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
    final text = Theme.of(context).textTheme;
    return ListenableBuilder(
      listenable: Listenable.merge([
        models.settings,
        models.session,
        models.cert,
        models.vpn,
        models.files,
      ]),
      builder: (context, _) {
        final settings = models.settings;
        final account = models.session.account;
        final info = models.session.appInfo;
        return FocusTraversalGroup(
          child: ListView(
            padding: const EdgeInsets.only(bottom: Space.x8),
            children: [
              if (account != null) _AccountCard(account: account),
              if (info != null && info.deviceName.isNotEmpty)
                _DeviceName(fallback: info.deviceName),
              if (models.vpn.state.address != null)
                CopyRow(label: 'VPN address', value: models.vpn.state.address!),
              Padding(
                padding: const EdgeInsets.fromLTRB(
                  Space.x4,
                  Space.x2,
                  Space.x4,
                  0,
                ),
                child: Text(
                  'Signed in on this device as the Paperboat app',
                  style: text.bodySmall?.copyWith(color: cs.onSurfaceVariant),
                ),
              ),
              const SectionHeader('Appearance'),
              _ThemePicker(settings: settings, models: models),
              if (models.files.transferMode != null) ...[
                const SectionHeader('File transfers'),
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
              ],
              const SectionHeader('Browser'),
              _CertRow(installed: models.cert.installed),
              const SectionHeader('Received files'),
              const _SaveFolderRow(),
              const SectionHeader('Terminal'),
              _FontSize(settings: settings, models: models),
              NavRow(
                icon: Icons.keyboard_outlined,
                title: 'Terminal settings',
                subtitle: 'Theme, bell, volume keys and extra keys',
                onTap: () => _push(context, const TerminalSettingsScreen()),
              ),
              SwitchListTile(
                contentPadding: const EdgeInsets.symmetric(
                  horizontal: Space.x4,
                ),
                title: const Text('Vibration feedback'),
                value: settings.haptics,
                onChanged: settings.setHaptics,
              ),
              SwitchListTile(
                contentPadding: const EdgeInsets.symmetric(
                  horizontal: Space.x4,
                ),
                title: const Text('Send error reports'),
                subtitle: const Text(
                  'Crash and error reports help fix problems. They never hold your files or terminal text.',
                ),
                value: settings.errorReports,
                onChanged: settings.setErrorReports,
              ),
              const SectionHeader('Help'),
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
              NavRow(
                icon: Icons.info_outline,
                title: 'About Paperboat',
                subtitle: info == null
                    ? 'Version, privacy policy and licences'
                    : 'Version ${info.version} (${info.build}), privacy policy and licences',
                onTap: () => _push(context, const AboutScreen()),
              ),
              Padding(
                padding: const EdgeInsets.all(Space.x4),
                child: SizedBox(
                  width: double.infinity,
                  child: OutlinedButton.icon(
                    style: OutlinedButton.styleFrom(
                      foregroundColor: cs.error,
                      side: BorderSide(color: cs.error.withValues(alpha: 0.5)),
                    ),
                    onPressed: () => _signOut(context),
                    icon: const Icon(Icons.logout, size: 20),
                    label: const Text('Sign out'),
                  ),
                ),
              ),
            ],
          ),
        );
      },
    );
  }
}

class _AccountCard extends StatelessWidget {
  const _AccountCard({required this.account});

  final Account account;

  @override
  Widget build(BuildContext context) {
    final initial = (account.displayName.isNotEmpty
        ? account.displayName
        : account.email);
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
          account.displayName.isNotEmpty ? account.displayName : account.email,
        ),
        subtitle: account.displayName.isNotEmpty ? Text(account.email) : null,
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
      subtitle: switch (installed) {
        true => 'Certificate installed',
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

/// "This device" and the name the server has for it (what the console's devices list shows); tapping renames it.
class _DeviceName extends StatefulWidget {
  const _DeviceName({required this.fallback});

  /// The model name, shown until the server's answer arrives or when it cannot be read.
  final String fallback;

  @override
  State<_DeviceName> createState() => _DeviceNameState();
}

class _DeviceNameState extends State<_DeviceName> {
  String? _name;

  @override
  void initState() {
    super.initState();
    unawaited(_load());
  }

  Future<void> _load() async {
    try {
      final name = await AppScope.read(context).core.deviceName();
      if (mounted && name.isNotEmpty) setState(() => _name = name);
    } catch (_) {
      // The model name stays.
    }
  }

  Future<void> _rename() async {
    final models = AppScope.of(context);
    final current = _name ?? widget.fallback;
    final typed = await showAppDialog<String>(
      context,
      builder: (_) => _NameDialog(current: current),
    );
    if (typed == null || typed.trim().isEmpty || typed.trim() == current) {
      return;
    }
    try {
      final kept = await models.core.renameDevice(typed);
      if (mounted) setState(() => _name = kept);
    } catch (e) {
      if (mounted) showMessage(context, errorText(e));
    }
  }

  @override
  Widget build(BuildContext context) => _Value(
    label: 'This device',
    value: _name ?? widget.fallback,
    onTap: _rename,
  );
}

/// The rename dialog owns its field: the field is still drawn while the dialog closes, after the answer is back.
class _NameDialog extends StatefulWidget {
  const _NameDialog({required this.current});

  final String current;

  @override
  State<_NameDialog> createState() => _NameDialogState();
}

class _NameDialogState extends State<_NameDialog> {
  late final _controller = TextEditingController(text: widget.current);

  @override
  void dispose() {
    _controller.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) => AlertDialog(
    title: const Text('Device name'),
    content: TextField(
      controller: _controller,
      autofocus: true,
      maxLength: 120,
      decoration: const InputDecoration(border: OutlineInputBorder()),
      onSubmitted: (value) => Navigator.of(context).pop(value),
    ),
    actions: [
      TextButton(
        onPressed: () => Navigator.of(context).pop(),
        child: const Text('Cancel'),
      ),
      TextButton(
        onPressed: () => Navigator.of(context).pop(_controller.text),
        child: const Text('Save'),
      ),
    ],
  );
}

class _Value extends StatelessWidget {
  const _Value({required this.label, required this.value, this.onTap});

  final String label;
  final String value;
  final VoidCallback? onTap;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    return TapRow(
      onTap: onTap,
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Text(
            label,
            style: text.bodySmall?.copyWith(color: cs.onSurfaceVariant),
          ),
          Text(value, style: text.bodyMedium),
        ],
      ),
    );
  }
}

/// System, Light, Dark as a segmented button; the choice applies at once. Wallpaper colours below it, on Android 12+.
class _ThemePicker extends StatelessWidget {
  const _ThemePicker({required this.settings, required this.models});

  final Settings settings;
  final AppModels models;

  @override
  Widget build(BuildContext context) {
    return Column(
      children: [
        Padding(
          padding: const EdgeInsets.fromLTRB(Space.x4, Space.x2, Space.x4, 0),
          child: SizedBox(
            width: double.infinity,
            child: SegmentedButton<ThemeMode>(
              showSelectedIcon: false,
              segments: const [
                ButtonSegment(
                  value: ThemeMode.system,
                  icon: Icon(Icons.contrast),
                  label: Text('System'),
                ),
                ButtonSegment(
                  value: ThemeMode.light,
                  icon: Icon(Icons.light_mode_outlined),
                  label: Text('Light'),
                ),
                ButtonSegment(
                  value: ThemeMode.dark,
                  icon: Icon(Icons.dark_mode_outlined),
                  label: Text('Dark'),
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
        // Hidden where the OS gives no wallpaper colours: before Android 12, and off Android.
        DynamicColorBuilder(
          builder: (light, dark) => light == null
              ? const SizedBox.shrink()
              : SwitchListTile(
                  contentPadding: const EdgeInsets.symmetric(
                    horizontal: Space.x4,
                  ),
                  title: const Text('Use wallpaper colours'),
                  subtitle: const Text(
                    'Take the app’s colours from your wallpaper instead of Paperboat blue.',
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

/// Terminal text size: A−, the size, A+.
class _FontSize extends StatelessWidget {
  const _FontSize({required this.settings, required this.models});

  final Settings settings;
  final AppModels models;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final size = settings.fontSize;
    return Container(
      constraints: const BoxConstraints(minHeight: 56),
      padding: const EdgeInsets.only(left: Space.x4, right: Space.x2),
      child: Row(
        children: [
          Expanded(
            child: Text(
              'Terminal text size',
              style: Theme.of(context).textTheme.bodyMedium,
            ),
          ),
          IconButton(
            tooltip: 'Smaller terminal text',
            onPressed: size <= Settings.minFontSize
                ? null
                : () {
                    models.haptics.selection();
                    settings.setFontSize(
                      Settings.steppedFontSize(
                        settings.fontSize,
                        larger: false,
                      ),
                    );
                  },
            icon: const Text('A−'),
          ),
          Semantics(
            label: 'Terminal text size ${size.round()}',
            excludeSemantics: true,
            child: Text(
              '${size.round()}',
              style: AppText.mono().copyWith(color: cs.onSurface),
            ),
          ),
          IconButton(
            tooltip: 'Larger terminal text',
            onPressed: size >= Settings.maxFontSize
                ? null
                : () {
                    models.haptics.selection();
                    settings.setFontSize(
                      Settings.steppedFontSize(settings.fontSize, larger: true),
                    );
                  },
            icon: const Text('A+'),
          ),
        ],
      ),
    );
  }
}

/// Where received files are saved: the folder's name (Downloads/Paperboat until one is chosen), Choose, and Reset
/// (Tailscale's Taildrop folder setting).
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
