import 'package:material_ui/material_ui.dart';

/// One icon a machine can have: a device kind (a Material [icon]) or an operating-system logo (no [icon]: the
/// `OsIcon` draws it). The ids are the server's (`shared/devicetype`, the `device_type` enum in its OpenAPI file).
@immutable
class DeviceType {
  const DeviceType(this.id, this.label, [this.icon]);

  final String id;
  final String label;

  /// Null for an operating-system logo.
  final IconData? icon;
}

/// Every type, in the order the picker shows them: the device kinds, then the operating-system logos.
const deviceTypes = [
  DeviceType('laptop', 'Laptop', Icons.laptop),
  DeviceType('desktop', 'Desktop', Icons.desktop_windows_outlined),
  DeviceType('server', 'Server', Icons.dns_outlined),
  DeviceType('cloud', 'Cloud VM', Icons.cloud_outlined),
  DeviceType('mac-mini', 'Mac mini', Icons.desktop_mac_outlined),
  DeviceType('mac-studio', 'Mac Studio', Icons.computer_outlined),
  DeviceType('raspberry-pi', 'Raspberry Pi', Icons.developer_board),
  DeviceType('phone', 'Phone', Icons.smartphone),
  DeviceType('linux', 'Linux'),
  DeviceType('macos', 'macOS'),
  DeviceType('windows', 'Windows'),
  DeviceType('android', 'Android'),
];

/// The type with [id], or null for '' (unknown) and any id this app does not know.
DeviceType? deviceTypeOf(String id) {
  for (final t in deviceTypes) {
    if (t.id == id) return t;
  }
  return null;
}
