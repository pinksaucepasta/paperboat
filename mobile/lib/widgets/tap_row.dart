import 'package:material_ui/material_ui.dart';

import '../theme/space.dart';

/// A tappable list row at least 56dp high, as a Material list item: state layers and focus come from the theme.
class TapRow extends StatelessWidget {
  const TapRow({
    super.key,
    required this.child,
    this.onTap,
    this.onLongPress,
    this.minHeight = 56,
  });

  final Widget child;
  final VoidCallback? onTap;
  final VoidCallback? onLongPress;
  final double minHeight;

  @override
  Widget build(BuildContext context) {
    return MergeSemantics(
      child: InkWell(
        onTap: onTap,
        onLongPress: onLongPress,
        child: Container(
          constraints: BoxConstraints(minHeight: minHeight),
          padding: const EdgeInsets.symmetric(
            horizontal: Space.x4,
            vertical: Space.x2,
          ),
          alignment: Alignment.centerLeft,
          child: child,
        ),
      ),
    );
  }
}
