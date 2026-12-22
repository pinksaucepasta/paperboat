import 'dart:async';

import 'package:flutter/services.dart';
import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../state/errors.dart';
import '../theme/space.dart';
import '../widgets/sheets.dart';

/// Renames [machine] as the console does: the name is made a valid one as it is typed, and its address follows it.
Future<void> showRenameMachine(BuildContext context, Machine machine) {
  if (machine.phone != null) return showRenamePhone(context, machine);
  final models = AppScope.of(context);
  final domain = models.machines.localDomain;
  return showAppDialog<void>(
    context,
    builder: (_) => _RenameDialog(
      title: 'Rename machine',
      current: machine.alias,
      formatters: [
        TextInputFormatter.withFunction((_, typed) => _machineName(typed)),
        LengthLimitingTextInputFormatter(63),
      ],
      hint: (name) => domain == null || !_ascii.hasMatch(name)
          ? null
          : 'Reachable as ${name.replaceFirst(RegExp(r'-+$'), '')}.$domain',
      save: (name) async {
        await models.core.renameMachine(machine.id, name);
        unawaited(models.machines.load(silent: true));
      },
    ),
  );
}

/// Renames a phone of the account, the one in hand without [phone]. Its name is no address, so it stays as typed.
Future<void> showRenamePhone(BuildContext context, [Machine? phone]) {
  final models = AppScope.of(context);
  return showAppDialog<void>(
    context,
    builder: (_) => _RenameDialog(
      title: 'Rename machine',
      current: phone?.alias ?? models.session.deviceName,
      formatters: [LengthLimitingTextInputFormatter(120)],
      save: (name) async {
        if (phone == null || phone.phone!.own) {
          models.session.setDeviceName(await models.core.renameDevice(name));
        } else {
          await models.core.renameMachine(phone.id, name, phone: true);
        }
        unawaited(models.machines.load(silent: true));
      },
    ),
  );
}

final _ascii = RegExp(r'^[a-z0-9-]+$');

/// What the console's normalizeName does as a person types: lower case, no apostrophes, one hyphen for anything between
/// letters and digits. Accented letters stay here; the core writes them plainly when it saves.
TextEditingValue _machineName(TextEditingValue typed) {
  String clean(String s) => s
      .toLowerCase()
      .replaceAll(RegExp("['’`ʼ]"), '')
      .replaceAll(RegExp(r'[^\p{L}\p{M}\p{N}]+', unicode: true), '-')
      .replaceFirst(RegExp('^-'), '');
  final name = clean(typed.text);
  if (name == typed.text) return typed;
  final cursor = typed.selection.isValid ? typed.selection.end : 0;
  return TextEditingValue(
    text: name,
    selection: TextSelection.collapsed(
      offset: clean(typed.text.substring(0, cursor)).length,
    ),
  );
}

/// The one rename dialog. It stays open until the name is saved, and says in place why it was not.
class _RenameDialog extends StatefulWidget {
  const _RenameDialog({
    required this.title,
    required this.current,
    required this.formatters,
    required this.save,
    this.hint,
  });

  final String title;
  final String current;
  final List<TextInputFormatter> formatters;
  final Future<void> Function(String name) save;

  /// A line under the field about the name typed so far.
  final String? Function(String name)? hint;

  @override
  State<_RenameDialog> createState() => _RenameDialogState();
}

class _RenameDialogState extends State<_RenameDialog> {
  late final _controller = TextEditingController(text: widget.current)
    ..addListener(_typed);
  late String _name = widget.current;
  bool _saving = false;
  String? _error;

  @override
  void dispose() {
    _controller.dispose();
    super.dispose();
  }

  void _typed() {
    if (_controller.text == _name) return;
    setState(() {
      _name = _controller.text;
      _error = null;
    });
  }

  Future<void> _save() async {
    final name = _name.trim();
    if (_saving || name.isEmpty) return;
    if (name == widget.current) return Navigator.of(context).pop();
    setState(() => _saving = true);
    try {
      await widget.save(name);
      if (mounted) Navigator.of(context).pop();
    } catch (e) {
      if (mounted) {
        setState(() {
          _saving = false;
          _error = errorText(e);
        });
      }
    }
  }

  @override
  Widget build(BuildContext context) {
    final blank = _name.trim().isEmpty;
    return AlertDialog(
      title: Text(widget.title),
      scrollable: true,
      content: Padding(
        // Room for the field's floating label, which a scrolling dialog would cut.
        padding: const EdgeInsets.only(top: Space.x2),
        child: TextField(
          controller: _controller,
          autofocus: true,
          autocorrect: false,
          enableSuggestions: false,
          readOnly: _saving,
          inputFormatters: widget.formatters,
          textInputAction: TextInputAction.done,
          decoration: InputDecoration(
            border: const OutlineInputBorder(),
            labelText: 'Name',
            errorText: blank ? 'Enter a name' : _error,
            errorMaxLines: 6,
            helperText: widget.hint?.call(_name),
            helperMaxLines: 3,
          ),
          onSubmitted: (_) => _save(),
        ),
      ),
      actions: [
        TextButton(
          onPressed: () => Navigator.of(context).pop(),
          child: const Text('Cancel'),
        ),
        TextButton(
          onPressed: blank || _saving ? null : _save,
          child: Text(_saving ? 'Saving…' : 'Save'),
        ),
      ],
    );
  }
}
