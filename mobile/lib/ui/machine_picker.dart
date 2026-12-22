import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../state/machines_model.dart';
import '../theme/space.dart';
import '../widgets/device_icon.dart';
import '../widgets/search_field.dart';
import '../widgets/sheets.dart';
import '../widgets/tap_row.dart';
import 'format.dart';
import 'machine_actions.dart';
import 'machine_order.dart';
import 'machine_row.dart';

/// How many machines it takes before the picker has a search box.
const _searchAbove = 6;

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
    required this.onChosen,
    this.onThisDevice,
    this.selected,
  });

  final ScrollController controller;
  final bool files;
  final void Function(Machine machine) onChosen;
  final VoidCallback? onThisDevice;
  final String? selected;

  @override
  State<_Picker> createState() => _PickerState();
}

class _PickerState extends State<_Picker> {
  String _q = '';
  final _order = MachineOrder();

  bool _ready(Machine m) => widget.files ? m.filesReady : m.terminalReady;

  @override
  Widget build(BuildContext context) {
    final machines = AppScope.of(context).machines;
    // The list follows the machines (they may still be loading, or change), in the order it was first shown.
    return ListenableBuilder(
      listenable: machines,
      builder: (context, _) => _content(context, machines),
    );
  }

  Widget _content(BuildContext context, MachinesModel model) {
    final text = Theme.of(context).textTheme;
    final cs = Theme.of(context).colorScheme;
    final needle = _q.toLowerCase();
    final shown = [
      for (final m in _order.of(model.machines, ready: _ready))
        if (m.alias.toLowerCase().contains(needle)) m,
    ];
    final note = shown.isNotEmpty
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
        if (model.machines.length > _searchAbove)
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
                        child: Text('This device', style: text.titleMedium),
                      ),
                      if (widget.selected == '') const Icon(Icons.check),
                    ],
                  ),
                ),
              for (final m in shown) _row(context, m),
              if (note != null)
                Padding(
                  padding: const EdgeInsets.all(Space.x4),
                  child: Text(
                    note,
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

  Widget _row(BuildContext context, Machine m) {
    final cs = Theme.of(context).colorScheme;
    final ready = _ready(m);
    final why = widget.files ? m.filesWhy : m.terminalWhy;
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
                Opacity(opacity: ready ? 1 : 0.6, child: MachineName(m)),
                if (!ready)
                  Text(
                    blockedWord(why) ?? machineStatus(m, DateTime.now()),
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
