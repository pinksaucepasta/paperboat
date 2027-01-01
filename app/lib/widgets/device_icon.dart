import 'package:material_ui/material_ui.dart';

import '../core/device_types.dart';
import 'os_icon.dart';

/// A machine's icon for a device type id: its Material icon, or the operating system's logo; a plain computer for ''
/// and any id the app does not know. Tinted like an [Icon].
class DeviceIcon extends StatelessWidget {
  const DeviceIcon(this.type, {super.key, this.color});

  final String type;
  final Color? color;

  @override
  Widget build(BuildContext context) {
    final known = deviceTypeOf(type);
    if (known == null) return Icon(Icons.computer_outlined, color: color);
    final icon = known.icon;
    return icon == null
        ? OsIcon(known.id, color: color)
        : Icon(icon, color: color);
  }
}
