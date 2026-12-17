import 'package:material_ui/material_ui.dart';

import '../../state/app_models.dart';
import '../../theme/app_theme.dart';
import '../../theme/space.dart';
import '../../widgets/section_header.dart';
import 'extra_key_defs.dart';

/// Edit the extra-keys row: reorder, remove, add a key from the catalog or one of the person's own
/// (ConnectBot's keyboard editor, data/keyboard/KeyboardRepository.kt).
class ExtraKeysEditorScreen extends StatelessWidget {
  const ExtraKeysEditorScreen({super.key});

  Future<void> _add(BuildContext context) async {
    final prefs = AppScope.of(context).terminalPrefs;
    final key = await showModalBottomSheet<ExtraKeyDef>(
      context: context,
      isScrollControlled: true,
      showDragHandle: true,
      builder: (sheet) =>
          _KeyPicker(have: {for (final k in prefs.extraKeys) k.id}),
    );
    if (key != null) prefs.setExtraKeys([...prefs.extraKeys, key]);
  }

  Future<void> _edit(BuildContext context, int index) async {
    final prefs = AppScope.of(context).terminalPrefs;
    final key = await showDialog<ExtraKeyDef>(
      context: context,
      builder: (dialog) => _CustomKeyDialog(initial: prefs.extraKeys[index]),
    );
    if (key == null) return;
    final keys = [...prefs.extraKeys];
    keys[index] = key;
    prefs.setExtraKeys(keys);
  }

  @override
  Widget build(BuildContext context) {
    final prefs = AppScope.of(context).terminalPrefs;
    final cs = Theme.of(context).colorScheme;
    return ListenableBuilder(
      listenable: prefs,
      builder: (context, _) {
        final keys = prefs.extraKeys;
        final full = keys.length >= ExtraKeyDef.maxKeys;
        return Scaffold(
          appBar: AppBar(
            title: const Text('Extra keys'),
            actions: [
              IconButton(
                tooltip: 'Restore the default keys',
                onPressed: prefs.extraKeysAreDefault
                    ? null
                    : prefs.resetExtraKeys,
                icon: const Icon(Icons.restart_alt),
              ),
            ],
          ),
          body: Column(
            children: [
              Expanded(
                child: keys.isEmpty
                    ? const Center(
                        child: Padding(
                          padding: EdgeInsets.all(Space.x6),
                          child: Text(
                            'No keys. The row keeps Paste and the keyboard button.',
                          ),
                        ),
                      )
                    : ReorderableListView.builder(
                        buildDefaultDragHandles: false,
                        itemCount: keys.length,
                        onReorder: (from, to) {
                          final moved = [...keys];
                          final key = moved.removeAt(from);
                          moved.insert(to > from ? to - 1 : to, key);
                          prefs.setExtraKeys(moved);
                        },
                        itemBuilder: (context, i) {
                          final key = keys[i];
                          return ListTile(
                            key: ObjectKey(key),
                            leading: Container(
                              constraints: const BoxConstraints(minWidth: 48),
                              padding: const EdgeInsets.symmetric(
                                horizontal: Space.x2,
                                vertical: Space.x1,
                              ),
                              alignment: Alignment.center,
                              decoration: BoxDecoration(
                                color: cs.secondaryContainer,
                                borderRadius: BorderRadius.circular(8),
                              ),
                              child: ExcludeSemantics(
                                child: Text(
                                  key.label,
                                  style: AppText.mono(weight: 500)
                                      .copyWith(color: cs.onSecondaryContainer),
                                ),
                              ),
                            ),
                            title: Text(key.custom ? key.label : key.semantics),
                            subtitle: key.custom
                                ? Text(
                                    '${key.text}${key.enter ? ' ⏎' : ''}',
                                    maxLines: 1,
                                    overflow: TextOverflow.ellipsis,
                                    style: AppText.mono(size: 12),
                                  )
                                : null,
                            onTap: key.custom ? () => _edit(context, i) : null,
                            trailing: Row(
                              mainAxisSize: MainAxisSize.min,
                              children: [
                                IconButton(
                                  tooltip: 'Remove ${key.semantics}',
                                  icon: const Icon(Icons.close),
                                  onPressed: () => prefs.setExtraKeys([
                                    for (var j = 0; j < keys.length; j++)
                                      if (j != i) keys[j],
                                  ]),
                                ),
                                ReorderableDragStartListener(
                                  index: i,
                                  child: const Padding(
                                    padding: EdgeInsets.all(Space.x3),
                                    child: Icon(Icons.drag_handle),
                                  ),
                                ),
                              ],
                            ),
                          );
                        },
                      ),
              ),
              SafeArea(
                top: false,
                child: Padding(
                  padding: const EdgeInsets.all(Space.x4),
                  child: SizedBox(
                    width: double.infinity,
                    child: FilledButton.icon(
                      onPressed: full ? null : () => _add(context),
                      icon: const Icon(Icons.add),
                      label: Text(full ? 'The row is full' : 'Add a key'),
                    ),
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

/// The catalog by group, and a way to make a key of one's own. Pops the chosen key.
class _KeyPicker extends StatelessWidget {
  const _KeyPicker({required this.have});

  final Set<String> have;

  @override
  Widget build(BuildContext context) {
    return DraggableScrollableSheet(
      expand: false,
      initialChildSize: 0.7,
      maxChildSize: 0.95,
      builder: (context, controller) => ListView(
        controller: controller,
        children: [
          ListTile(
            leading: const Icon(Icons.edit_outlined),
            title: const Text('Your own key'),
            subtitle: const Text('Text you type often, such as a command'),
            onTap: () async {
              final key = await showDialog<ExtraKeyDef>(
                context: context,
                builder: (dialog) => const _CustomKeyDialog(),
              );
              if (key != null && context.mounted) {
                Navigator.of(context).pop(key);
              }
            },
          ),
          for (final group in extraKeyGroups.entries) ...[
            SectionHeader(group.key),
            Padding(
              padding: const EdgeInsets.symmetric(horizontal: Space.x4),
              child: Wrap(
                spacing: Space.x2,
                runSpacing: Space.x2,
                children: [
                  for (final key in group.value)
                    Semantics(
                      label: key.semantics,
                      excludeSemantics: true,
                      button: true,
                      enabled: !have.contains(key.id),
                      child: ActionChip(
                        label: Text(key.label, style: AppText.mono()),
                        onPressed: have.contains(key.id)
                            ? null
                            : () => Navigator.of(context).pop(key),
                      ),
                    ),
                ],
              ),
            ),
          ],
          const SizedBox(height: Space.x6),
        ],
      ),
    );
  }
}

/// A key of the person's own: what it says on the key, what it types, and whether it presses Enter after.
class _CustomKeyDialog extends StatefulWidget {
  const _CustomKeyDialog({this.initial});

  final ExtraKeyDef? initial;

  @override
  State<_CustomKeyDialog> createState() => _CustomKeyDialogState();
}

class _CustomKeyDialogState extends State<_CustomKeyDialog> {
  late final _label = TextEditingController(text: widget.initial?.label);
  late final _text = TextEditingController(text: widget.initial?.text);
  late bool _enter = widget.initial?.enter ?? false;

  @override
  void dispose() {
    _label.dispose();
    _text.dispose();
    super.dispose();
  }

  bool get _valid => _label.text.trim().isNotEmpty && _text.text.isNotEmpty;

  @override
  Widget build(BuildContext context) {
    return AlertDialog(
      title: Text(widget.initial == null ? 'Your own key' : 'Edit key'),
      content: Column(
        mainAxisSize: MainAxisSize.min,
        children: [
          TextField(
            controller: _label,
            maxLength: ExtraKeyDef.maxLabel,
            decoration: const InputDecoration(labelText: 'Name on the key'),
            onChanged: (_) => setState(() {}),
          ),
          TextField(
            controller: _text,
            maxLength: ExtraKeyDef.maxText,
            autocorrect: false,
            enableSuggestions: false,
            decoration: const InputDecoration(labelText: 'Types'),
            onChanged: (_) => setState(() {}),
          ),
          SwitchListTile(
            contentPadding: EdgeInsets.zero,
            title: const Text('Press Enter after'),
            value: _enter,
            onChanged: (on) => setState(() => _enter = on),
          ),
        ],
      ),
      actions: [
        TextButton(
          onPressed: () => Navigator.of(context).pop(),
          child: const Text('Cancel'),
        ),
        TextButton(
          onPressed: _valid
              ? () => Navigator.of(context).pop(
                  ExtraKeyDef.custom(
                    _label.text.trim(),
                    _text.text,
                    enter: _enter,
                  ),
                )
              : null,
          child: const Text('Save'),
        ),
      ],
    );
  }
}
