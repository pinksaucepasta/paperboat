import 'dart:async';

import 'package:material_ui/material_ui.dart';

import '../core/files_models.dart';
import '../core/models.dart';
import '../state/app_models.dart';
import '../state/errors.dart';
import '../state/machines_model.dart';
import '../theme/space.dart';
import '../widgets/device_icon.dart';
import '../widgets/reason_card.dart';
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

/// Why nothing can be sent to the app machine [name] now.
Widget noMachineToHold(String name) => ReasonCard(
  icon: Icons.cloud_off,
  title: 'None of your machines is online',
  fix:
      'Files for $name wait on one of your machines. '
      'Turn one on, then try again.',
);

/// Chooses the machines and phones that get something: tags and the search narrow the list, "Add all" takes what is left
/// of it, and what was chosen stays in sight above the one Send button. [phones] lists the account's other phones too;
/// [chosen] is a machine chosen from the start. [from] is the machine that sends files of its own Inbox: it is no
/// destination, and it takes them to a phone or an offline computer itself. [onSend] gets [keepers] for the chosen
/// computers that take no files now.
Future<void> showSendPicker(
  BuildContext context, {
  required String title,
  required bool phones,
  String? chosen,
  String? from,
  required void Function(
    List<Machine> machines,
    List<Phone> phones,
    List<Keeper> keepers,
  )
  onSend,
}) => showListSheet<void>(
  context,
  title: title,
  builder: (sheet, controller) => _Picker(
    controller: controller,
    files: true,
    phones: phones,
    selected: chosen,
    from: from,
    onSend: (machines, phones, keepers) {
      Navigator.of(sheet).pop();
      onSend(machines, phones, keepers);
    },
  ),
);

/// The one way to choose a machine: a sheet with the machines that can do it first ([files]: take files, otherwise open
/// a terminal). One that cannot is greyed with a word why, and a tap on it says what to do. [onThisDevice] adds this
/// device as the first row; [selected] is the one in use now ('' = this device). [only] leaves the others out.
Future<void> showMachinePicker(
  BuildContext context, {
  required String title,
  required bool files,
  required void Function(Machine machine) onChosen,
  VoidCallback? onThisDevice,
  String? selected,
  bool Function(Machine machine)? only,
}) => showListSheet<void>(
  context,
  title: title,
  builder: (sheet, controller) => _Picker(
    controller: controller,
    files: files,
    selected: selected,
    only: only,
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
    this.from,
    this.only,
    this.onSend,
  });

  final ScrollController controller;
  final bool files;
  final void Function(Machine machine)? onChosen;
  final VoidCallback? onThisDevice;
  final String? selected;
  final bool phones;
  final String? from;
  final bool Function(Machine machine)? only;

  /// Set when several can be chosen; else a tap on one is the choice.
  final void Function(
    List<Machine> machines,
    List<Phone> phones,
    List<Keeper> keepers,
  )?
  onSend;

  @override
  State<_Picker> createState() => _PickerState();
}

class _PickerState extends State<_Picker> {
  String _q = '';
  final _order = MachineOrder();

  /// The tags that are on, and the ids that were chosen, in that order.
  final _tags = <String>{};
  final _chosen = <String>{};

  void _toggle(Set<String> set, String value) => setState(() {
    if (!set.remove(value)) set.add(value);
    _asked.removeWhere((id) => !_keepers.containsKey(id)); // a failed question
  });

  @override
  void initState() {
    super.initState();
    if (widget.onSend != null) _chosen.addAll([?widget.selected]);
    if (!widget.phones) return;
    final files = AppScope.read(context).files;
    // Not while the tree is being built: the page behind the sheet listens too.
    WidgetsBinding.instance.addPostFrameCallback(
      (_) => unawaited(files.loadPhones()),
    );
  }

  bool _ready(Machine m) => widget.files ? m.filesReady : m.terminalReady;

  /// [m] can be chosen: it is ready, or its files can wait for it.
  bool _can(Machine m, bool canCarry) =>
      _ready(m) || (widget.onSend != null && m.canReceiveLater && canCarry);

  /// What keeps files for the chosen computers that take none now, by id; [_asked] are those it was asked for.
  final _keepers = <String, Keeper>{};
  final _asked = <String>{};
  String? _keepersError;

  Future<void> _askKeepers(List<String> ids) async {
    try {
      final keepers = await AppScope.read(context).files
          .keepers(ids, carrierId: widget.from ?? '');
      if (!mounted) return;
      setState(() {
        _keepersError = null;
        for (final k in keepers) {
          _keepers[k.id] = k;
        }
      });
    } catch (e) {
      if (mounted) setState(() => _keepersError = errorText(e));
    }
  }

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
    final others = [
      for (final m in model.machines)
        if (m.id != widget.from && (widget.only?.call(m) ?? true)) m,
    ];
    final shown = [
      for (final m in _order.of(
        others,
        ready: _ready,
        // Not whether something can keep the files: that changes meanwhile.
        can: widget.onSend == null ? null : (m) => m.canReceiveLater,
      ))
        if (m.alias.toLowerCase().contains(needle) &&
            _tags.every(m.tags.contains))
          m,
    ];
    final shownPhones = [
      for (final p in phones)
        if (p.name.toLowerCase().contains(needle) &&
            _tags.every(p.tags.contains))
          p,
    ];
    // What is sent to a phone or an offline computer goes to a machine that is on first.
    final canHold = widget.from != null || model.canHold;
    final canCarry = widget.from != null || model.canCarry;
    final note = shown.isNotEmpty || shownPhones.isNotEmpty
        ? null
        : needle.isNotEmpty
        ? 'No machines match “$_q”'
        : model.state == LoadState.loading
        ? 'Loading machines…'
        : others.isNotEmpty
        ? 'No machines have all these tags'
        : widget.from != null
        ? 'No other machines yet. Add one first.'
        : 'No machines yet. Add one first.';
    final tags = widget.onSend == null
        ? const <String>[]
        : ({
            for (final m in others) ...m.tags,
            for (final p in phones) ...p.tags,
            ..._tags,
          }.toList()..sort());
    final addable = widget.onSend == null
        ? const <String>[]
        : [
            for (final m in shown)
              if (_can(m, canCarry) && !_chosen.contains(m.id)) m.id,
            for (final p in shownPhones)
              if (canHold && !_chosen.contains(p.id)) p.id,
          ];
    final device = needle.isEmpty ? widget.onThisDevice : null;
    return Column(
      mainAxisSize: MainAxisSize.min,
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        if (others.length + phones.length > _searchAbove)
          SearchField(
            hint: 'Search machines',
            onChanged: (v) => setState(() => _q = v.trim()),
          ),
        Flexible(
          child: ListView(
            controller: widget.controller,
            shrinkWrap: true,
            padding: widget.onSend == null
                ? Space.list(context)
                : EdgeInsets.zero,
            children: [
              if (tags.isNotEmpty)
                // One line however many there are: the machines stay in sight.
                SingleChildScrollView(
                  scrollDirection: Axis.horizontal,
                  padding: const EdgeInsets.symmetric(horizontal: Space.x4),
                  child: Row(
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
                      DeviceIcon(
                        model.all
                                .where((m) => m.phone?.own ?? false)
                                .firstOrNull
                                ?.deviceType ??
                            'phone',
                        color: cs.onSurfaceVariant,
                      ),
                      const SizedBox(width: Space.x3),
                      Expanded(
                        child: Text('This phone', style: text.titleMedium),
                      ),
                      if (widget.selected == '') const Icon(Icons.check),
                    ],
                  ),
                ),
              for (final m in shown) _row(context, m, canCarry),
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
          _sendBar(context, others, phones, onSend),
      ],
    );
  }

  /// What was chosen, each to be taken out again, and Send. One that left the lists is not sent to.
  Widget _sendBar(
    BuildContext context,
    List<Machine> machines,
    List<Phone> phones,
    void Function(
      List<Machine> machines,
      List<Phone> phones,
      List<Keeper> keepers,
    )
    onSend,
  ) {
    final to = [for (final id in _chosen) ...machines.where((m) => m.id == id)];
    final toPhones = [
      for (final id in _chosen) ...phones.where((p) => p.id == id),
    ];
    final later = [
      for (final m in to)
        if (!m.filesReady) m,
    ];
    final ask = [
      for (final m in later)
        if (_asked.add(m.id)) m.id,
    ];
    if (ask.isNotEmpty) {
      WidgetsBinding.instance.addPostFrameCallback(
        (_) => unawaited(_askKeepers(ask)),
      );
    }
    final keepers = [for (final m in later) ?_keepers[m.id]];
    final note = laterNote(later, keepers, _keepersError);
    final ready =
        keepers.length == later.length && keepers.every((k) => k.keeps);
    final chosen = {
      for (final m in to) m.id: m.alias,
      for (final p in toPhones) p.id: p.name,
    };
    return Padding(
      padding: EdgeInsets.only(
        top: Space.x2,
        bottom: Space.x4 + MediaQuery.paddingOf(context).bottom,
      ),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          if (note != null)
            Padding(
              padding: const EdgeInsets.fromLTRB(
                Space.x4,
                0,
                Space.x4,
                Space.x2,
              ),
              child: Semantics(
                liveRegion: true,
                child: Text(
                  note,
                  style: Theme.of(context).textTheme.bodyMedium?.copyWith(
                    color: Theme.of(context).colorScheme.onSurfaceVariant,
                  ),
                ),
              ),
            ),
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
            padding: const EdgeInsets.fromLTRB(Space.x4, Space.x2, Space.x4, 0),
            child: FilledButton(
              onPressed: chosen.isEmpty || !ready
                  ? null
                  : () => onSend(to, toPhones, keepers),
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
          : () => showReason(context, noMachineToHold(p.name)),
      child: Row(
        children: [
          DeviceIcon(p.deviceType, color: cs.onSurfaceVariant),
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

  Widget _row(BuildContext context, Machine m, bool canCarry) {
    final cs = Theme.of(context).colorScheme;
    final can = _can(m, canCarry);
    final why = widget.files ? m.filesWhy : m.terminalWhy;
    final note = _ready(m)
        ? null
        : blockedWord(why) ?? machineStatus(m, DateTime.now());
    return TapRow(
      onTap: can || _chosen.contains(m.id)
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
                  opacity: can ? 1 : 0.6,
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
                      color: why == Blocked.offline || can
                          ? cs.onSurfaceVariant
                          : cs.warning,
                    ),
                  ),
              ],
            ),
          ),
          if (widget.onSend == null && widget.selected == m.id)
            const Icon(Icons.check)
          else if (widget.onSend != null && (can || _chosen.contains(m.id)))
            _check(context, m.id),
        ],
      ),
    );
  }
}
