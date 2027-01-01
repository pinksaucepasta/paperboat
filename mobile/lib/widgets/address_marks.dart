import 'package:material_ui/material_ui.dart';

import '../theme/space.dart';

/// Next to a "Computer IP" label: where the address works, read out, and shown on a long press.
const computerMark = AddressMark(
  Icons.computer,
  'Works on computers running pb',
);

/// Next to an "App IP" label; dimmed while the VPN is off.
AddressMark phoneMark({required bool vpnOn}) => AddressMark(
  Icons.smartphone,
  vpnOn
      ? 'Works in the Paperboat app with the VPN on'
      : 'Works in the Paperboat app with the VPN on. The VPN is off',
  dim: !vpnOn,
);

class AddressMark extends StatelessWidget {
  const AddressMark(this.icon, this.hint, {super.key, this.dim = false});

  final IconData icon;
  final String hint;
  final bool dim;

  @override
  Widget build(BuildContext context) {
    final ink = Theme.of(context).colorScheme.onSurfaceVariant;
    return Padding(
      padding: const EdgeInsets.only(left: Space.x2),
      child: Tooltip(
        message: hint,
        child: Icon(
          icon,
          size: 16,
          color: dim ? ink.withValues(alpha: 0.35) : ink,
        ),
      ),
    );
  }
}
