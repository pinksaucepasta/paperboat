import 'dart:async';

import 'package:material_ui/material_ui.dart';

import '../../core/models.dart';
import '../../state/app_models.dart';
import '../../state/errors.dart';
import '../../state/settings.dart';
import '../../theme/app_theme.dart';
import '../../theme/space.dart';
import '../../widgets/copy.dart';
import '../../widgets/section_header.dart';
import 'extra_key_defs.dart';
import 'extra_keys_editor_screen.dart';
import 'terminal_prefs.dart';
import 'terminal_theme_sheet.dart';
import 'terminal_themes.dart';

/// The terminal's own settings: the text size, the colour theme, the bell, the volume keys and the extra-keys row. Opened
/// from the terminal's menu and from Settings.
class TerminalSettingsScreen extends StatefulWidget {
  const TerminalSettingsScreen({super.key});

  @override
  State<TerminalSettingsScreen> createState() => _TerminalSettingsScreenState();
}

class _TerminalSettingsScreenState extends State<TerminalSettingsScreen>
    with WidgetsBindingObserver {
  /// Whether Android lets Paperboat notify; null while unknown.
  bool? _allowed;

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addObserver(this);
    unawaited(_readPermission());
  }

  @override
  void dispose() {
    WidgetsBinding.instance.removeObserver(this);
    super.dispose();
  }

  // Back from Android's settings, the switch shows what was allowed there.
  @override
  void didChangeAppLifecycleState(AppLifecycleState state) {
    if (state == AppLifecycleState.resumed) unawaited(_readPermission());
  }

  Future<void> _readPermission() async {
    final core = AppScope.read(context).core;
    try {
      final allowed = (await core.permissions()).notifications;
      if (mounted) setState(() => _allowed = allowed);
    } catch (_) {
      // Unknown: the switch shows the choice.
    }
  }

  void _setBellNotify(TerminalPrefs prefs, bool on) {
    prefs.setBell(prefs.bell.copyWith(notify: on));
    unawaited(_askPermission(on));
  }

  void _setNotices(TerminalPrefs prefs, bool on) {
    prefs.setNotices(on);
    unawaited(_askPermission(on));
  }

  Future<void> _askPermission(bool on) async {
    if (!on || _allowed != false) return;
    final core = AppScope.of(context).core;
    try {
      await core.openSystemSettings(SystemSettingsPage.notifications);
    } catch (e) {
      if (mounted) showMessage(context, errorText(e));
    }
  }

  @override
  Widget build(BuildContext context) {
    final models = AppScope.of(context);
    final prefs = models.terminalPrefs;
    const padding = EdgeInsets.symmetric(horizontal: Space.x4);
    return Scaffold(
      appBar: AppBar(title: const Text('Terminal settings')),
      body: ListenableBuilder(
        listenable: prefs,
        builder: (context, _) {
          final bell = prefs.bell;
          final dark = Theme.of(context).brightness == Brightness.dark;
          return ListView(
            padding: Space.screen(context),
            children: [
              const SectionHeader('Text and colors'),
              ListenableBuilder(
                listenable: models.settings,
                builder: (context, _) =>
                    _FontSize(settings: models.settings, models: models),
              ),
              ListTile(
                contentPadding: padding,
                leading: TerminalThemeSwatch(
                  resolveTerminalTheme(prefs.accountTheme, dark: dark),
                ),
                title: const Text('Theme'),
                subtitle: Text(
                  'Account default: ${themeName(prefs.accountTheme)}',
                ),
                trailing: const Icon(Icons.chevron_right),
                onTap: () => pickAccountTheme(context, models),
              ),
              if (prefs.ownTheme case final own?)
                ListTile(
                  contentPadding: padding,
                  title: Text('This phone uses ${themeName(own)}'),
                  trailing: TextButton(
                    onPressed: () => prefs.setOwnTheme(null),
                    child: const Text('Use account default'),
                  ),
                ),
              const SectionHeader('Notifications'),
              SwitchListTile(
                contentPadding: padding,
                title: const Text('Notify me'),
                subtitle: const Text(
                  'When a terminal needs you or finishes long work',
                ),
                value: prefs.notices && _allowed != false,
                onChanged: (on) => _setNotices(prefs, on),
              ),
              const SectionHeader('Bell'),
              SwitchListTile(
                contentPadding: padding,
                title: const Text('Vibrate'),
                subtitle: const Text('When a program rings the terminal bell'),
                value: bell.vibrate,
                onChanged: (on) =>
                    prefs.setBell(prefs.bell.copyWith(vibrate: on)),
              ),
              SwitchListTile(
                contentPadding: padding,
                title: const Text('Sound'),
                value: bell.sound,
                onChanged: (on) =>
                    prefs.setBell(prefs.bell.copyWith(sound: on)),
              ),
              if (bell.sound)
                ListTile(
                  contentPadding: padding,
                  title: const Text('Bell volume'),
                  subtitle: Slider(
                    value: bell.volume,
                    divisions: 20,
                    label: '${(bell.volume * 100).round()}%',
                    semanticFormatterCallback: (v) => '${(v * 100).round()}%',
                    onChanged: (v) =>
                        prefs.setBell(prefs.bell.copyWith(volume: v)),
                  ),
                ),
              SwitchListTile(
                contentPadding: padding,
                title: const Text('Notification'),
                subtitle: const Text(
                  'When a terminal rings its bell while it is not on screen',
                ),
                value: bell.notify && _allowed != false,
                onChanged: (on) => _setBellNotify(prefs, on),
              ),
              const SectionHeader('Keys'),
              SwitchListTile(
                contentPadding: padding,
                title: const Text('Volume keys change text size'),
                subtitle: const Text(
                  'Volume up makes the text larger, volume down smaller',
                ),
                value: prefs.volumeKeys,
                onChanged: prefs.setVolumeKeys,
              ),
              ListTile(
                contentPadding: padding,
                title: const Text('Key height'),
                subtitle: Slider(
                  value: prefs.keyScale,
                  min: TerminalPrefs.minKeyScale,
                  max: TerminalPrefs.maxKeyScale,
                  divisions: 15,
                  label: '${(prefs.keyScale * 100).round()}%',
                  semanticFormatterCallback: (v) => '${(v * 100).round()}%',
                  onChanged: prefs.setKeyScale,
                ),
              ),
              ListTile(
                contentPadding: padding,
                title: const Text('Extra keys'),
                subtitle: Text(
                  '${extraKeyRows(prefs.extraKeys).fold<int>(0, (n, r) => n + r.length)} keys '
                  'in ${extraKeyRows(prefs.extraKeys).length} '
                  '${extraKeyRows(prefs.extraKeys).length == 1 ? 'row' : 'rows'} above the keyboard',
                ),
                trailing: const Icon(Icons.chevron_right),
                onTap: () => Navigator.of(context).push(
                  MaterialPageRoute<void>(
                    builder: (_) => const ExtraKeysEditorScreen(),
                  ),
                ),
              ),
            ],
          );
        },
      ),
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
              'Text size',
              style: Theme.of(context).textTheme.bodyLarge,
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
