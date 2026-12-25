import 'package:material_ui/material_ui.dart';

import '../theme/space.dart';
import 'status_dot.dart';
import 'tap_row.dart';

/// A settings row that opens another page or another app: icon, title, one line under it, and a trailing mark
/// (a chevron inside the app, "open in" for the browser or Android's settings).
class NavRow extends StatelessWidget {
  const NavRow({
    super.key,
    required this.icon,
    required this.title,
    this.subtitle,
    this.iconColor,
    this.titleColor,
    this.subtitleColor,
    this.opens = true,
    this.external = false,
    this.good,
    this.onTap,
  });

  final IconData icon;
  final String title;
  final String? subtitle;

  /// A state that is fine: a green dot behind the title, which a screen reader hears as this.
  final String? good;
  final Color? iconColor;
  final Color? titleColor;
  final Color? subtitleColor;

  /// False for a row that acts here (sign out): no chevron.
  final bool opens;

  /// Leaves the app (browser, Android settings): shown with the open-in mark instead of a chevron.
  final bool external;
  final VoidCallback? onTap;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    return TapRow(
      onTap: onTap,
      child: Row(
        children: [
          Icon(icon, size: 24, color: iconColor ?? cs.onSurfaceVariant),
          const SizedBox(width: Space.x3),
          Expanded(
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                if (good == null)
                  Text(
                    title,
                    style: text.bodyLarge?.copyWith(color: titleColor),
                  )
                else
                  DotName(
                    title,
                    state: good!,
                    on: true,
                    letters: DotLetters.capital,
                    style: text.bodyLarge?.copyWith(color: titleColor),
                  ),
                if (subtitle != null)
                  Text(
                    subtitle!,
                    style: text.bodyMedium?.copyWith(
                      color: subtitleColor ?? cs.onSurfaceVariant,
                    ),
                  ),
              ],
            ),
          ),
          if (onTap != null && opens)
            Icon(
              external ? Icons.open_in_new : Icons.chevron_right,
              size: 18,
              color: cs.onSurfaceVariant,
            ),
        ],
      ),
    );
  }
}
