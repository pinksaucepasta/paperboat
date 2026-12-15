import 'package:flutter/material.dart';
import 'package:phosphor_flutter/phosphor_flutter.dart';

import '../state/app_models.dart';
import '../state/errors.dart';
import '../state/settings.dart';
import '../theme/app_theme.dart';
import '../theme/tokens.dart';
import '../widgets/copy.dart';
import '../widgets/tap_row.dart';

/// The Settings tab: account, appearance, terminal text size, server and version, Sign out.
class SettingsScreen extends StatelessWidget {
  const SettingsScreen({super.key});

  Future<void> _signOut(BuildContext context) async {
    final models = AppScope.of(context);
    final sure = await showDialog<bool>(
      context: context,
      builder: (dialog) => AlertDialog(
        title: const Text('Sign out of Paperboat on this phone?'),
        actions: [
          TextButton(
            onPressed: () => Navigator.of(dialog).pop(false),
            child: const Text('Cancel'),
          ),
          TextButton(
            style: TextButton.styleFrom(
              foregroundColor: Tokens.of(dialog).destructive,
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

  @override
  Widget build(BuildContext context) {
    final models = AppScope.of(context);
    final t = Tokens.of(context);
    final text = Theme.of(context).textTheme;
    return ListenableBuilder(
      listenable: Listenable.merge([models.settings, models.session]),
      builder: (context, _) {
        final settings = models.settings;
        final account = models.session.account;
        final info = models.session.appInfo;
        return FocusTraversalGroup(
          child: ListView(
            children: [
              const _Heading('Account'),
              if (account != null) ...[
                _Value(label: 'Email', value: account.email),
                if (account.displayName.isNotEmpty)
                  _Value(label: 'Name', value: account.displayName),
              ],
              if (info != null && info.phoneName.isNotEmpty)
                _Value(label: 'This phone', value: info.phoneName),
              Padding(
                padding: const EdgeInsets.all(Space.x4),
                child: Text(
                  'Signed in on this phone as a Phone',
                  style: text.bodySmall?.copyWith(color: t.mutedForeground),
                ),
              ),
              const _Heading('Appearance'),
              Padding(
                padding: const EdgeInsets.all(Space.x4),
                child: SegmentedButton<ThemeMode>(
                  showSelectedIcon: false,
                  segments: const [
                    ButtonSegment(
                      value: ThemeMode.system,
                      label: Text('System'),
                    ),
                    ButtonSegment(value: ThemeMode.light, label: Text('Light')),
                    ButtonSegment(value: ThemeMode.dark, label: Text('Dark')),
                  ],
                  selected: {settings.themeMode},
                  onSelectionChanged: (s) {
                    models.haptics.selection();
                    settings.setThemeMode(s.first);
                  },
                ),
              ),
              _FontSize(settings: settings, models: models),
              SwitchListTile(
                contentPadding: const EdgeInsets.symmetric(
                  horizontal: Space.x4,
                ),
                title: const Text('Vibration feedback'),
                value: settings.haptics,
                onChanged: settings.setHaptics,
              ),
              const _Heading('About'),
              if (info != null && info.serverUrl.isNotEmpty)
                _Value(label: 'Server', value: info.serverUrl, mono: true),
              if (info != null)
                _Value(
                  label: 'Version',
                  value: '${info.version} (${info.build})',
                ),
              Padding(
                padding: const EdgeInsets.all(Space.x4),
                child: Align(
                  alignment: Alignment.centerLeft,
                  child: FilledButton.icon(
                    style: FilledButton.styleFrom(
                      backgroundColor: t.destructive,
                      foregroundColor: Colors.white,
                    ),
                    onPressed: () => _signOut(context),
                    icon: const PhosphorIcon(
                      PhosphorIconsRegular.signOut,
                      size: 20,
                    ),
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

class _Heading extends StatelessWidget {
  const _Heading(this.title);

  final String title;

  @override
  Widget build(BuildContext context) => Container(
    width: double.infinity,
    color: Tokens.of(context).surface,
    padding: const EdgeInsets.symmetric(
      horizontal: Space.x4,
      vertical: Space.x3,
    ),
    child: Semantics(
      header: true,
      child: Text(title, style: Theme.of(context).textTheme.titleMedium),
    ),
  );
}

class _Value extends StatelessWidget {
  const _Value({required this.label, required this.value, this.mono = false});

  final String label;
  final String value;
  final bool mono;

  @override
  Widget build(BuildContext context) {
    final t = Tokens.of(context);
    final text = Theme.of(context).textTheme;
    return TapRow(
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Text(
            label,
            style: text.bodySmall?.copyWith(color: t.mutedForeground),
          ),
          Text(
            value,
            style: mono
                ? AppText.mono().copyWith(color: t.foreground)
                : text.bodyMedium,
          ),
        ],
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
    final t = Tokens.of(context);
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
                    settings.setFontSize(size - 1);
                  },
            icon: const Text('A−'),
          ),
          Semantics(
            label: 'Terminal text size ${size.round()}',
            excludeSemantics: true,
            child: Text(
              '${size.round()}',
              style: AppText.mono().copyWith(color: t.foreground),
            ),
          ),
          IconButton(
            tooltip: 'Larger terminal text',
            onPressed: size >= Settings.maxFontSize
                ? null
                : () {
                    models.haptics.selection();
                    settings.setFontSize(size + 1);
                  },
            icon: const Text('A+'),
          ),
        ],
      ),
    );
  }
}
