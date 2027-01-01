import 'package:material_ui/material_ui.dart';

import '../../state/app_models.dart';
import '../../state/errors.dart';
import '../../theme/space.dart';
import '../../widgets/copy.dart';
import '../../widgets/sheets.dart';
import 'terminal_themes.dart';

String themeName(String id) =>
    terminalThemes.where((t) => t.id == id).firstOrNull?.name ?? 'Automatic';

/// Terminal settings: picks the account's default theme.
Future<void> pickAccountTheme(BuildContext context, AppModels models) async {
  final id = await showListSheet<String>(
    context,
    title: 'Theme',
    builder: (sheet, controller) => _ThemeList(
      selected: models.terminalPrefs.accountTheme,
      controller: controller,
      onPick: Navigator.of(sheet).pop,
    ),
  );
  if (id != null && context.mounted) await _save(context, models, id);
}

/// A terminal's theme menu. A pick is for this phone and shows in the terminal above the sheet, which stays open;
/// "Use everywhere" makes it the account's default.
Future<void> showTerminalThemes(BuildContext context, AppModels models) {
  final prefs = models.terminalPrefs;
  return showListSheet<void>(
    context,
    title: 'Theme',
    builder: (sheet, controller) => ListenableBuilder(
      listenable: prefs,
      builder: (sheet, _) {
        final own = prefs.ownTheme;
        return Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            Flexible(
              child: _ThemeList(
                selected: prefs.themeId,
                controller: controller,
                onPick: prefs.setOwnTheme,
              ),
            ),
            const Divider(height: 1),
            SafeArea(
              top: false,
              minimum: const EdgeInsets.all(Space.x2),
              child: Wrap(
                alignment: WrapAlignment.center,
                spacing: Space.x2,
                children: [
                  TextButton(
                    onPressed: own == null
                        ? null
                        : () async {
                            Navigator.of(sheet).pop();
                            // The account's default is this phone's theme from then on, so a later change shows here.
                            if (await _save(context, models, own)) {
                              prefs.setOwnTheme(null);
                            }
                          },
                    child: const Text('Use everywhere'),
                  ),
                  TextButton(
                    onPressed: own == null
                        ? null
                        : () => prefs.setOwnTheme(null),
                    child: const Text('Use account default'),
                  ),
                ],
              ),
            ),
          ],
        );
      },
    ),
  );
}

/// Makes [id] the account's default; says so when it could not.
Future<bool> _save(BuildContext context, AppModels models, String id) async {
  try {
    await models.setAccountTheme(id);
    return true;
  } catch (e) {
    if (context.mounted) showMessage(context, errorText(e));
    return false;
  }
}

/// Automatic first (Paperboat Dark or Light to suit the app, as the console does), then the console's themes. Opens
/// scrolled so the chosen theme is in view (once: the sheet rebuilds as it is dragged).
class _ThemeList extends StatefulWidget {
  const _ThemeList({
    required this.selected,
    required this.controller,
    required this.onPick,
  });

  /// A theme's id or [automaticTheme].
  final String selected;
  final ScrollController controller;
  final ValueChanged<String> onPick;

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
      c.jumpTo((_selected * _rowHeight).clamp(0.0, c.position.maxScrollExtent));
    });
  }

  /// The chosen theme's place in [terminalThemes], which is one row further down; -1 is Automatic.
  int get _selected =>
      terminalThemes.indexWhere((t) => t.id == widget.selected);

  @override
  Widget build(BuildContext context) {
    final dark = Theme.of(context).brightness == Brightness.dark;
    return ListView.builder(
      controller: widget.controller,
      shrinkWrap: true,
      itemExtent: _rowHeight,
      itemCount: terminalThemes.length + 1,
      itemBuilder: (context, i) {
        final theme = i == 0
            ? resolveTerminalTheme(null, dark: dark)
            : terminalThemes[i - 1];
        return ListTile(
          leading: TerminalThemeSwatch(theme),
          title: Text(i == 0 ? 'Automatic' : theme.name),
          trailing: _selected == i - 1 ? const Icon(Icons.check) : null,
          onTap: () => widget.onPick(i == 0 ? automaticTheme : theme.id),
        );
      },
    );
  }
}

/// A theme at a glance: its background with the text colour and the six hues.
class TerminalThemeSwatch extends StatelessWidget {
  const TerminalThemeSwatch(this.theme, {super.key});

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
