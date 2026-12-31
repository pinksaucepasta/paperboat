import 'dart:async';

import 'package:material_ui/material_ui.dart';

import '../core/device_types.dart';
import '../core/models.dart';
import '../state/app_models.dart';
import '../state/errors.dart';
import '../theme/space.dart';
import '../widgets/copy.dart';
import '../widgets/device_icon.dart';
import '../widgets/sheets.dart';
import '../widgets/tap_row.dart';

/// The icon picker for [machine]: Automatic (what the machine reports) first, then the device kinds, then the
/// operating-system logos. A pick closes the sheet, is saved, and the list is read again quietly; a refusal is
/// said in a message.
Future<void> showMachineIconSheet(BuildContext context, Machine machine) {
  final models = AppScope.of(context);
  final messenger = ScaffoldMessenger.of(context);
  final chosen = machine.deviceTypeOverride;
  final detected = deviceTypeOf(machine.deviceTypeDetected);

  Future<void> save(String id) async {
    try {
      await models.core.setDeviceType(machine.id, id);
      await models.machines.load(silent: true);
    } catch (e) {
      showMessageOn(messenger, errorText(e));
    }
  }

  return showListSheet<void>(
    context,
    title: 'Icon for ${machine.alias}',
    builder: (sheet, controller) {
      final text = Theme.of(sheet).textTheme;
      final cs = Theme.of(sheet).colorScheme;
      Widget row(
        String id,
        String label, {
        required bool selected,
        String? icon,
      }) => TapRow(
        minHeight: 56,
        onTap: () {
          Navigator.of(sheet).pop();
          unawaited(save(id));
        },
        child: Row(
          children: [
            DeviceIcon(icon ?? id, color: cs.onSurfaceVariant),
            const SizedBox(width: Space.x3),
            Expanded(child: Text(label, style: text.titleMedium)),
            if (selected) const Icon(Icons.check),
          ],
        ),
      );
      return ListView(
        controller: controller,
        shrinkWrap: true,
        padding: Space.list(sheet),
        children: [
          row(
            '',
            detected == null ? 'Automatic' : 'Automatic (${detected.label})',
            selected: chosen == null,
            icon: machine.deviceTypeDetected,
          ),
          for (final t in deviceTypes.where((t) => t.icon != null))
            row(t.id, t.label, selected: chosen == t.id),
          Padding(
            padding: const EdgeInsets.fromLTRB(
              Space.x4,
              Space.x4,
              Space.x4,
              Space.x2,
            ),
            child: Semantics(
              header: true,
              child: Text(
                'Operating system',
                style: text.titleSmall?.copyWith(color: cs.onSurfaceVariant),
              ),
            ),
          ),
          for (final t in deviceTypes.where((t) => t.icon == null))
            row(t.id, t.label, selected: chosen == t.id),
        ],
      );
    },
  );
}
