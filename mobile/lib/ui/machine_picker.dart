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

/// The one way to choose a machine: a sheet with the machines that can do it first ([files]: take files, otherwise open
/// a terminal). One that cannot is greyed with a word why, and a tap on it says what to do. [onThisDevice] adds this
/// device as the first row, [onPhone] the account's other phones after the machines; [selected] is the one in use now
/// ('' = this device).
Future<void> showMachinePicker(
  BuildContext context, {
  required String title,
  required bool files,
  required void Function(Machine machine) onChosen,
  VoidCallback? onThisDevice,
  void Function(Phone phone)? onPhone,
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
    onPhone: onPhone == null
        ? null
        : (p) {
            Navigator.of(sheet).pop();
            onPhone(p);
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
    required this.onChosen,
    this.onThisDevice,
    this.onPhone,
    this.selected,
  });

  final ScrollController controller;
  final bool files;
  final void Function(Machine machine) onChosen;
  final VoidCallback? onThisDevice;
  final void Function(Phone phone)? onPhone;
  final String? selected;

  @override
  State<_Picker> createState() => _PickerState();
}

class _PickerState extends State<_Picker> {
  String _q = '';
  final _order = MachineOrder();

  @override
  void initState() {
    super.initState();
    if (widget.onPhone == null) return;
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
        widget.onPhone == null ? const [] : models.files.phones,
        widget.onPhone == null ? null : models.files.phonesError,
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
        if (m.alias.toLowerCase().contains(needle)) m,
    ];
    final shownPhones = [
      for (final p in phones)
        if (p.name.toLowerCase().contains(needle)) p,
    ];
    // What is sent to a phone waits on one of the person's own machines until the phone collects it.
    final canHold = model.machines.any((m) => m.filesReady && !m.shared);
    final note = shown.isNotEmpty || shownPhones.isNotEmpty
        ? null
        : needle.isNotEmpty
        ? 'No machines match “$_q”'
        : model.state == LoadState.loading
        ? 'Loading machines…'
        : 'No machines yet. Add one first.';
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
      ],
    );
  }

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
      onTap: canHold ? () => widget.onPhone!(p) : null,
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
      onTap: ready
          ? () => widget.onChosen(m)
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
                    letters: widget.onPhone == null
                        ? DotLetters.small
                        : DotLetters.mixed,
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
            Icon(Icons.info_outline, size: 20, color: cs.onSurfaceVariant),
        ],
      ),
    );
  }
}
