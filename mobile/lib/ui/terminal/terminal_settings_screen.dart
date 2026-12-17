import 'package:material_ui/material_ui.dart';

import '../../state/app_models.dart';
import '../../theme/space.dart';
import '../../widgets/section_header.dart';
import 'extra_key_defs.dart';
import 'extra_keys_editor_screen.dart';
import 'terminal_prefs.dart';

/// The terminal's own settings: the bell, the volume keys and the extra-keys row. Opened from the terminal's menu;
/// Settings links here too, next to the text size.
class TerminalSettingsScreen extends StatelessWidget {
  const TerminalSettingsScreen({super.key});

  @override
  Widget build(BuildContext context) {
    final prefs = AppScope.of(context).terminalPrefs;
    const padding = EdgeInsets.symmetric(horizontal: Space.x4);
    return Scaffold(
      appBar: AppBar(title: const Text('Terminal settings')),
      body: ListenableBuilder(
        listenable: prefs,
        builder: (context, _) {
          final bell = prefs.bell;
          return ListView(
            children: [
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
