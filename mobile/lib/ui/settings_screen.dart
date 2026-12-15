import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../state/errors.dart';
import '../state/settings.dart';
import '../theme/app_theme.dart';
import '../theme/icons.dart';
import '../theme/tokens.dart';
import '../widgets/copy.dart';
import '../widgets/section_header.dart';
import '../widgets/tap_row.dart';
import 'ca_tutorial_screen.dart';

/// The Settings tab: account, appearance, browser HTTPS, terminal text size, server and version, Sign out.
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
      listenable: Listenable.merge([
        models.settings,
        models.session,
        models.cert,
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
              if (info != null && info.phoneName.isNotEmpty)
                _Value(label: 'This phone', value: info.phoneName),
              Padding(
                padding: const EdgeInsets.fromLTRB(
                  Space.x4,
                  Space.x2,
                  Space.x4,
                  0,
                ),
                child: Text(
                  'Signed in on this phone as a Phone',
                  style: text.bodySmall?.copyWith(color: t.mutedForeground),
                ),
              ),
              const SectionHeader('Appearance'),
              _ThemePicker(settings: settings, models: models),
              const SectionHeader('Browser'),
              _CertRow(installed: models.cert.installed),
              const SectionHeader('Terminal'),
              _FontSize(settings: settings, models: models),
              SwitchListTile(
                contentPadding: const EdgeInsets.symmetric(
                  horizontal: Space.x4,
                ),
                title: const Text('Vibration feedback'),
                value: settings.haptics,
                onChanged: settings.setHaptics,
              ),
              const SectionHeader('About'),
              if (info != null && info.serverUrl.isNotEmpty)
                _Value(label: 'Server', value: info.serverUrl, mono: true),
              if (info != null)
                _Value(
                  label: 'Version',
                  value: '${info.version} (${info.build})',
                ),
              Padding(
                padding: const EdgeInsets.all(Space.x4),
                child: SizedBox(
                  width: double.infinity,
                  child: OutlinedButton.icon(
                    style: OutlinedButton.styleFrom(
                      foregroundColor: t.destructive,
                      side: BorderSide(
                        color: t.destructive.withValues(alpha: 0.5),
                      ),
                    ),
                    onPressed: () => _signOut(context),
                    icon: const Icon(PhIcons.signOut, size: 20),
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
    final t = Tokens.of(context);
    final text = Theme.of(context).textTheme;
    final initial = (account.displayName.isNotEmpty
        ? account.displayName
        : account.email);
    return Padding(
      padding: const EdgeInsets.all(Space.x4),
      child: Container(
        padding: const EdgeInsets.all(Space.x4),
        decoration: BoxDecoration(
          color: t.surface,
          borderRadius: BorderRadius.circular(Radii.xl),
        ),
        child: Row(
          children: [
            ExcludeSemantics(
              child: Container(
                width: 48,
                height: 48,
                alignment: Alignment.center,
                decoration: const BoxDecoration(
                  shape: BoxShape.circle,
                  color: Tokens.brand,
                ),
                child: Text(
                  initial.isEmpty
                      ? '?'
                      : String.fromCharCode(initial.runes.first).toUpperCase(),
                  style: text.titleLarge?.copyWith(color: Colors.white),
                ),
              ),
            ),
            const SizedBox(width: Space.x3),
            Expanded(
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  if (account.displayName.isNotEmpty)
                    Text(account.displayName, style: text.titleMedium),
                  Text(
                    account.email,
                    maxLines: 1,
                    overflow: TextOverflow.ellipsis,
                    style: text.bodyMedium?.copyWith(color: t.mutedForeground),
                  ),
                ],
              ),
            ),
          ],
        ),
      ),
    );
  }
}

/// Browser HTTPS: whether this phone's certificate is installed; opens the steps.
class _CertRow extends StatelessWidget {
  const _CertRow({required this.installed});

  final bool? installed;

  @override
  Widget build(BuildContext context) {
    final t = Tokens.of(context);
    final text = Theme.of(context).textTheme;
    final word = switch (installed) {
      true => 'Certificate installed',
      false => 'Certificate not installed',
      null => 'Set up so Chrome trusts machine names',
    };
    return TapRow(
      onTap: () async {
        final models = AppScope.of(context);
        await Navigator.of(context).push(
          MaterialPageRoute<void>(builder: (_) => const CaTutorialScreen()),
        );
        await models.cert.refresh();
      },
      child: Row(
        children: [
          Icon(
            installed == true ? PhIcons.checkCircle : PhIcons.certificate,
            size: 22,
            color: installed == true ? t.success : t.mutedForeground,
          ),
          const SizedBox(width: Space.x3),
          Expanded(
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Text('Browser HTTPS', style: text.titleMedium),
                Text(
                  word,
                  style: text.bodySmall?.copyWith(color: t.mutedForeground),
                ),
              ],
            ),
          ),
          Icon(PhIcons.caretRight, size: 18, color: t.mutedForeground),
        ],
      ),
    );
  }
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

/// System, Light, Dark as three cards that show what each looks like; the choice applies at once.
class _ThemePicker extends StatelessWidget {
  const _ThemePicker({required this.settings, required this.models});

  final Settings settings;
  final AppModels models;

  @override
  Widget build(BuildContext context) {
    return Padding(
      padding: const EdgeInsets.fromLTRB(Space.x4, Space.x2, Space.x4, 0),
      child: Row(
        children: [
          for (final (mode, label) in const [
            (ThemeMode.system, 'System'),
            (ThemeMode.light, 'Light'),
            (ThemeMode.dark, 'Dark'),
          ]) ...[
            if (mode != ThemeMode.system) const SizedBox(width: Space.x3),
            Expanded(
              child: _ThemeChoice(
                mode: mode,
                label: label,
                selected: settings.themeMode == mode,
                onTap: () {
                  models.haptics.selection();
                  settings.setThemeMode(mode);
                },
              ),
            ),
          ],
        ],
      ),
    );
  }
}

class _ThemeChoice extends StatelessWidget {
  const _ThemeChoice({
    required this.mode,
    required this.label,
    required this.selected,
    required this.onTap,
  });

  final ThemeMode mode;
  final String label;
  final bool selected;
  final VoidCallback onTap;

  @override
  Widget build(BuildContext context) {
    final t = Tokens.of(context);
    final text = Theme.of(context).textTheme;
    final shape = RoundedRectangleBorder(
      borderRadius: BorderRadius.circular(Radii.lg),
      side: BorderSide(
        color: selected ? t.brandInk : t.border,
        width: selected ? 2 : 1,
      ),
    );
    return Semantics(
      button: true,
      selected: selected,
      inMutuallyExclusiveGroup: true,
      label: '$label theme',
      excludeSemantics: true,
      onTap: onTap,
      child: Material(
        color: t.surface,
        shape: shape,
        clipBehavior: Clip.antiAlias,
        child: InkWell(
          onTap: onTap,
          customBorder: shape,
          child: Padding(
            padding: const EdgeInsets.all(Space.x2),
            child: Column(
              children: [
                SizedBox(
                  height: 64,
                  child: ClipRRect(
                    borderRadius: BorderRadius.circular(Radii.md),
                    child: switch (mode) {
                      ThemeMode.system => Row(
                        children: const [
                          Expanded(child: _Preview(Tokens.light)),
                          Expanded(child: _Preview(Tokens.dark)),
                        ],
                      ),
                      ThemeMode.light => const _Preview(Tokens.light),
                      ThemeMode.dark => const _Preview(Tokens.dark),
                    },
                  ),
                ),
                const SizedBox(height: Space.x2),
                Row(
                  mainAxisAlignment: MainAxisAlignment.center,
                  children: [
                    if (selected) ...[
                      Icon(PhIcons.check, size: 16, color: t.brandInk),
                      const SizedBox(width: Space.x1),
                    ],
                    Text(
                      label,
                      style: text.titleSmall?.copyWith(
                        color: selected ? t.brandInk : t.foreground,
                      ),
                    ),
                  ],
                ),
              ],
            ),
          ),
        ),
      ),
    );
  }
}

/// A tiny screen in one theme's colours: a title bar, a row, the brand switch.
class _Preview extends StatelessWidget {
  const _Preview(this.tokens);

  final Tokens tokens;

  @override
  Widget build(BuildContext context) {
    Widget bar(double width, Color color) => Container(
      width: width,
      height: 6,
      decoration: BoxDecoration(
        color: color,
        borderRadius: BorderRadius.circular(3),
      ),
    );
    return Container(
      color: tokens.background,
      padding: const EdgeInsets.all(Space.x2),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          bar(28, tokens.foreground),
          const SizedBox(height: Space.x2),
          Container(
            height: 22,
            padding: const EdgeInsets.symmetric(horizontal: 6),
            decoration: BoxDecoration(
              color: tokens.surface,
              borderRadius: BorderRadius.circular(Radii.sm),
            ),
            child: Row(
              children: [
                Flexible(child: bar(18, tokens.mutedForeground)),
                const Spacer(),
                Container(
                  width: 10,
                  height: 8,
                  decoration: BoxDecoration(
                    color: Tokens.brand,
                    borderRadius: BorderRadius.circular(4),
                  ),
                ),
              ],
            ),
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
                    settings.setFontSize(settings.fontSize - 1);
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
                    settings.setFontSize(settings.fontSize + 1);
                  },
            icon: const Text('A+'),
          ),
        ],
      ),
    );
  }
}
