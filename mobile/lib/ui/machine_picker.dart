import 'dart:async';

import 'package:material_ui/material_ui.dart';

import '../core/files_models.dart';
import '../core/models.dart';
import '../state/app_models.dart';
import '../state/machines_model.dart';
import '../theme/space.dart';
import '../widgets/device_icon.dart';
import '../widgets/search_field.dart';
import '../widgets/sheets.dart';
import '../widgets/status_dot.dart';
import '../widgets/tap_row.dart';
import 'format.dart';
import 'machine_actions.dart';
import 'machine_order.dart';
import 'machine_row.dart';

/// How many machines it takes before the picker has a search box.
const _searchAbove = 6;

/// Chooses the machines and phones that get something: tags and the search narrow the list, "Add all" takes what is left
/// of it, and what was chosen stays in sight above the one Send button. [phones] lists the account's other phones too.
Future<void> showSendPicker(
  BuildContext context, {
  required String title,
  required bool phones,
  required void Function(List<Machine> machines, List<Phone> phones) onSend,
}) => showListSheet<void>(
  context,
  title: title,
  initialSize: 0.9,
  builder: (sheet, controller) => _Picker(
    controller: controller,
    files: true,
    phones: phones,
    onSend: (machines, phones) {
      Navigator.of(sheet).pop();
      onSend(machines, phones);
    },
  ),
);

/// The one way to choose a machine: a sheet with the machines that can do it first ([files]: take files, otherwise open
/// a terminal). One that cannot is greyed with a word why, and a tap on it says what to do. [onThisDevice] adds this
/// device as the first row; [selected] is the one in use now ('' = this device).
Future<void> showMachinePicker(
  BuildContext context, {
  required String title,
  required bool files,
  required void Function(Machine machine) onChosen,
  VoidCallback? onThisDevice,
  String? selected,
}) => showListSheet<void>(
  context,
  title: title,
  builder: (sheet, controller) => _Picker(
    controller: controller,
    files: files,
    selected: selected,
    onThisDevice: onThisDevice == null
        ? null
        : () {
            Navigator.of(sheet).pop();
            onThisDevice();
          },
    onChosen: (m) {
      Navigator.of(sheet).pop();
      onChosen(m);
    },
  ),
);

class _Picker extends StatefulWidget {
  const _Picker({
    required this.controller,
    required this.files,
    this.onChosen,
    this.onThisDevice,
    this.selected,
    this.phones = false,
    this.onSend,
  });

  final ScrollController controller;
  final bool files;
  final void Function(Machine machine)? onChosen;
  final VoidCallback? onThisDevice;
  final String? selected;
  final bool phones;

  /// Set when several can be chosen; else a tap on one is the choice.
  final void Function(List<Machine> machines, List<Phone> phones)? onSend;

  @override
  State<_Picker> createState() => _PickerState();
}

class _PickerState extends State<_Picker> {
  String _q = '';
  final _order = MachineOrder();

  /// The tags that are on, and the ids that were chosen, in that order.
  final _tags = <String>{};
  final _chosen = <String>{};

  void _toggle(Set<String> set, String value) =>
      setState(() => set.remove(value) || set.add(value));

  @override
  void initState() {
    super.initState();
    if (!widget.phones) return;
    final files = AppScope.read(context).files;
    // Not while the tree is being built: the page behind the sheet listens too.
    WidgetsBinding.instance.addPostFrameCallback(
      (_) => unawaited(files.loadPhones()),
    );
  }

  bool _ready(Machine m) => widget.files ? m.filesReady : m.terminalReady;

  @override
  Widget build(BuildContext context) {
    final models = AppScope.of(context);
    final machines = models.machines;
    // The list follows the machines (they may still be loading, or change), in the order it was first shown.
    return ListenableBuilder(
      listenable: Listenable.merge([machines, models.files]),
      builder: (context, _) => _content(
        context,
        machines,
        widget.phones ? models.files.phones : const [],
        widget.phones ? models.files.phonesError : null,
      ),
    );
  }

  Widget _content(
    BuildContext context,
    MachinesModel model,
    List<Phone> phones,
    String? phonesError,
  ) {
    final text = Theme.of(context).textTheme;
    final cs = Theme.of(context).colorScheme;
    final needle = _q.toLowerCase();
    final shown = [
      for (final m in _order.of(model.machines, ready: _ready))
        if (m.alias.toLowerCase().contains(needle) &&
            _tags.every(m.tags.contains))
          m,
    ];
    final shownPhones = [
      for (final p in phones)
        // A phone has no tags.
        if (_tags.isEmpty && p.name.toLowerCase().contains(needle)) p,
    ];
    // What is sent to a phone waits on one of the person's own machines until the phone collects it.
    final canHold = model.machines.any((m) => m.filesReady && !m.shared);
    final note = shown.isNotEmpty || shownPhones.isNotEmpty
        ? null
        : needle.isNotEmpty
        ? 'No machines match “$_q”'
        : model.state == LoadState.loading
        ? 'Loading machines…'
        : model.machines.isNotEmpty
        ? 'No machines have all these tags'
        : 'No machines yet. Add one first.';
    final tags = widget.onSend == null
        ? const <String>[]
        : ({for (final m in model.machines) ...m.tags, ..._tags}.toList()
            ..sort());
    final addable = widget.onSend == null
        ? const <String>[]
        : [
            for (final m in shown)
              if (_ready(m) && !_chosen.contains(m.id)) m.id,
            for (final p in shownPhones)
              if (canHold && !_chosen.contains(p.id)) p.id,
          ];
    final device = needle.isEmpty ? widget.onThisDevice : null;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        if (model.machines.length + phones.length > _searchAbove)
          SearchField(
            hint: 'Search machines',
            onChanged: (v) => setState(() => _q = v.trim()),
          ),
        Expanded(
          child: ListView(
            controller: widget.controller,
            padding: Space.list(context),
            children: [
              if (tags.isNotEmpty)
                Padding(
                  padding: const EdgeInsets.symmetric(horizontal: Space.x4),
                  child: Wrap(
                    spacing: Space.x2,
                    children: [
                      for (final tag in tags)
                        FilterChip(
                          label: Text(tag.replaceFirst('tag:', '')),
                          selected: _tags.contains(tag),
                          onSelected: (_) => _toggle(_tags, tag),
                        ),
                    ],
                  ),
                ),
              if (addable.length > 1)
                TapRow(
                  onTap: () => setState(() => _chosen.addAll(addable)),
                  child: Row(
                    children: [
                      Icon(Icons.add, color: cs.primary),
                      const SizedBox(width: Space.x3),
                      Expanded(
                        child: Text(
                          'Add all ${addable.length}',
                          style: text.titleMedium?.copyWith(color: cs.primary),
                        ),
                      ),
                    ],
                  ),
                ),
              if (device != null)
                TapRow(
                  onTap: device,
                  child: Row(
                    children: [
                      Icon(Icons.smartphone, color: cs.onSurfaceVariant),
                      const SizedBox(width: Space.x3),
                      Expanded(
                        child: Text('This phone', style: text.titleMedium),
                      ),
                      if (widget.selected == '') const Icon(Icons.check),
                    ],
                  ),
                ),
              for (final m in shown) _row(context, m),
              for (final p in shownPhones) _phoneRow(context, p, canHold),
              for (final line in [?note, ?phonesError])
                Padding(
                  padding: const EdgeInsets.all(Space.x4),
                  child: Text(
                    line,
                    style: text.bodyMedium?.copyWith(
                      color: cs.onSurfaceVariant,
                    ),
                  ),
                ),
            ],
          ),
        ),
        if (widget.onSend case final onSend?)
          _sendBar(context, model.machines, phones, onSend),
      ],
    );
  }

  /// What was chosen, each to be taken out again, and Send. One that left the lists is not sent to.
  Widget _sendBar(
    BuildContext context,
    List<Machine> machines,
    List<Phone> phones,
    void Function(List<Machine> machines, List<Phone> phones) onSend,
  ) {
    final to = [
      for (final id in _chosen) ...machines.where((m) => m.id == id),
    ];
    final toPhones = [
      for (final id in _chosen) ...phones.where((p) => p.id == id),
    ];
    final chosen = {
      for (final m in to) m.id: m.alias,
      for (final p in toPhones) p.id: p.name,
    };
    return Padding(
      padding: EdgeInsets.only(
        top: Space.x2,
        bottom:
            Space.x4 +
            MediaQuery.paddingOf(context).bottom +
            MediaQuery.viewInsetsOf(context).bottom,
      ),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          if (chosen.isNotEmpty)
            SingleChildScrollView(
              scrollDirection: Axis.horizontal,
              padding: const EdgeInsets.symmetric(horizontal: Space.x4),
              child: Row(
                spacing: Space.x2,
                children: [
                  for (final MapEntry(key: id, value: name) in chosen.entries)
                    InputChip(
                      label: Text(name),
                      deleteButtonTooltipMessage: 'Remove $name',
                      onDeleted: () => _toggle(_chosen, id),
                    ),
                ],
              ),
            ),
          Padding(
            padding: const EdgeInsets.fromLTRB(
              Space.x4,
              Space.x2,
              Space.x4,
              0,
            ),
            child: FilledButton(
              onPressed: chosen.isEmpty ? null : () => onSend(to, toPhones),
              child: Text(
                switch (chosen.length) {
                  0 => 'Choose a machine',
                  1 => 'Send to ${chosen.values.single}',
                  final n => 'Send to $n machines',
                },
                maxLines: 1,
                overflow: TextOverflow.ellipsis,
              ),
            ),
          ),
        ],
      ),
    );
  }

  Widget _check(BuildContext context, String id) => _chosen.contains(id)
      ? Icon(
          Icons.check_circle,
          color: Theme.of(context).colorScheme.primary,
          semanticLabel: 'Chosen',
        )
      : Icon(
          Icons.radio_button_unchecked,
          color: Theme.of(context).colorScheme.onSurfaceVariant,
        );

  /// A closed phone can be sent files too; without a machine to hold them no phone can.
  Widget _phoneRow(BuildContext context, Phone p, bool canHold) {
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    final seen = p.lastSeenAt;
    final detail = !canHold
        ? 'Needs one of your machines online'
        : p.online || seen == null
        ? null
        : 'Last seen ${relativeTime(seen, DateTime.now())}';
    return TapRow(
      onTap: canHold || _chosen.contains(p.id)
          ? () => _toggle(_chosen, p.id)
          : null,
      child: Row(
        children: [
          DeviceIcon('phone', color: cs.onSurfaceVariant),
          const SizedBox(width: Space.x3),
          Expanded(
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Opacity(
                  opacity: canHold ? 1 : 0.6,
                  child: Row(
                    children: [
                      Flexible(
                        child: Text(
                          p.name,
                          maxLines: 1,
                          overflow: TextOverflow.ellipsis,
                          style: text.titleMedium,
                        ),
                      ),
                      const SizedBox(width: Space.x2),
                      Semantics(
                        label: p.online ? 'Connected' : 'Offline',
                        child: StatusDot(
                          on: p.online,
                          letters: DotLetters.mixed,
                        ),
                      ),
                    ],
                  ),
                ),
                if (detail != null)
                  Text(
                    detail,
                    style: text.bodyMedium?.copyWith(
                      color: cs.onSurfaceVariant,
                    ),
                  ),
              ],
            ),
          ),
          if (canHold) _check(context, p.id),
        ],
      ),
    );
  }

  Widget _row(BuildContext context, Machine m) {
    final cs = Theme.of(context).colorScheme;
    final ready = _ready(m);
    final why = widget.files ? m.filesWhy : m.terminalWhy;
    final note = ready
        ? null
        : blockedWord(why) ?? machineStatus(m, DateTime.now());
    return TapRow(
      onTap: ready || _chosen.contains(m.id)
          ? () => widget.onSend == null
                ? widget.onChosen!(m)
                : _toggle(_chosen, m.id)
          : () => showWhyBlocked(context, m, files: widget.files),
      child: Row(
        children: [
          DeviceIcon(m.deviceType, color: cs.onSurfaceVariant),
          const SizedBox(width: Space.x3),
          Expanded(
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Opacity(
                  opacity: ready ? 1 : 0.6,
                  child: MachineName(
                    m,
                    letters: widget.phones
                        ? DotLetters.mixed
                        : DotLetters.small,
                  ),
                ),
                // The dot after the name already says a bare Offline or Connected.
                if (note != null && note != 'Offline' && note != 'Connected')
                  Text(
                    note,
                    style: Theme.of(context).textTheme.bodyMedium?.copyWith(
                      color: why == Blocked.offline
                          ? cs.onSurfaceVariant
                          : cs.warning,
                    ),
                  ),
              ],
            ),
          ),
          if (widget.selected == m.id)
            const Icon(Icons.check)
          else if (!ready)
            Icon(Icons.info_outline, size: 20, color: cs.onSurfaceVariant)
          else if (widget.onSend != null)
            _check(context, m.id),
        ],
      ),
    );
  }
}
