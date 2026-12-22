import 'package:material_ui/material_ui.dart';

import '../../state/app_models.dart';
import '../../state/settings.dart';
import '../../theme/app_theme.dart';
import '../../theme/space.dart';
import '../../widgets/sheets.dart';
import '../../widgets/section_header.dart';
import 'extra_key_defs.dart';
import 'extra_keys_editor_screen.dart';
import 'terminal_prefs.dart';
import 'terminal_themes.dart';

/// The terminal's own settings: the text size, the colour theme, the bell, the volume keys and the extra-keys row. Opened
/// from the terminal's menu and from Settings.
class TerminalSettingsScreen extends StatelessWidget {
  const TerminalSettingsScreen({super.key});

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
          return ListView(
            padding: Space.screen(context),
            children: [
              const SectionHeader('Text and colours'),
              ListenableBuilder(
                listenable: models.settings,
                builder: (context, _) =>
                    _FontSize(settings: models.settings, models: models),
              ),
              ListTile(
                contentPadding: padding,
                leading: _ThemeSwatch(_chosen(context, prefs)),
                title: const Text('Theme'),
                subtitle: Text(
                  prefs.themeId == null
                      ? 'Automatic: ${_chosen(context, prefs).name}'
                      : _chosen(context, prefs).name,
                ),
                trailing: const Icon(Icons.chevron_right),
                onTap: () => _pickTheme(context, prefs),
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
                value: bell.notify,
                onChanged: (on) =>
                    prefs.setBell(prefs.bell.copyWith(notify: on)),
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

TerminalTheme _chosen(BuildContext context, TerminalPrefs prefs) =>
    resolveTerminalTheme(
      prefs.themeId,
      dark: Theme.of(context).brightness == Brightness.dark,
    );

/// Automatic first (Paperboat Dark or Light to suit the app, as the console does), then the console's themes. The
/// list opens scrolled to the theme in use.
Future<void> _pickTheme(BuildContext context, TerminalPrefs prefs) =>
    showListSheet<void>(
      context,
      title: 'Theme',
      builder: (sheet, controller) =>
          _ThemeList(prefs: prefs, controller: controller),
    );

/// The theme rows; opens scrolled so the chosen theme is in view (once: the sheet rebuilds as it is dragged).
class _ThemeList extends StatefulWidget {
  const _ThemeList({required this.prefs, required this.controller});

  final TerminalPrefs prefs;
  final ScrollController controller;

  @override
  State<_ThemeList> createState() => _ThemeListState();
}

class _ThemeListState extends State<_ThemeList> {
  static const _rowHeight = 64.0;

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addPostFrameCallback((_) {
      final c = widget.controller;
      if (!mounted || !c.hasClients) return;
      final target = ((_selected - 1) * _rowHeight).clamp(
        0.0,
        c.position.maxScrollExtent,
      );
      c.jumpTo(target);
    });
  }

  int get _selected =>
      _rows(context).indexWhere((r) => r.$1 == widget.prefs.themeId);

  List<(String?, TerminalTheme, String)> _rows(BuildContext context) {
    final automatic = resolveTerminalTheme(
      null,
      dark: Theme.of(context).brightness == Brightness.dark,
    );
    return [
      (null, automatic, 'Automatic'),
      for (final t in terminalThemes) (t.id, t, t.name),
    ];
  }

  @override
  Widget build(BuildContext context) {
    final rows = _rows(context);
    return ListView.builder(
      controller: widget.controller,
      itemExtent: _rowHeight,
      itemCount: rows.length,
      itemBuilder: (context, i) {
        final (id, theme, title) = rows[i];
        return ListTile(
          leading: _ThemeSwatch(theme),
          title: Text(title),
          trailing: widget.prefs.themeId == id ? const Icon(Icons.check) : null,
          onTap: () {
            widget.prefs.setTheme(id);
            Navigator.of(context).pop();
          },
        );
      },
    );
  }
}

/// A theme at a glance: its background with the text colour and the six hues.
class _ThemeSwatch extends StatelessWidget {
  const _ThemeSwatch(this.theme);

  final TerminalTheme theme;

  @override
  Widget build(BuildContext context) {
    return ExcludeSemantics(
      child: Container(
        width: 56,
        height: 40,
        padding: const EdgeInsets.all(5),
        decoration: BoxDecoration(
          color: theme.backgroundColor,
          borderRadius: BorderRadius.circular(6),
          border: Border.all(
            color: Theme.of(context).colorScheme.outlineVariant,
          ),
        ),
        child: Column(
          mainAxisAlignment: MainAxisAlignment.spaceBetween,
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            Text(
              'Aa',
              style: TextStyle(
                color: theme.foregroundColor,
                fontSize: 12,
                height: 1,
                fontWeight: FontWeight.w600,
              ),
            ),
            Row(
              children: [
                for (var i = 1; i <= 6; i++)
                  Container(
                    width: 6,
                    height: 6,
                    margin: const EdgeInsets.only(right: 1),
                    color: theme.ansiColor(i),
                  ),
              ],
            ),
          ],
        ),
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
