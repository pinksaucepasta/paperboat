import 'package:material_ui/material_ui.dart';

import '../theme/space.dart';

/// A tappable list row at least 56dp high, as a Material list item: state layers and focus come from the theme.
/// [child] reads as one item to a screen reader; [trailing] holds the row's own buttons, which stay items of their own
/// (merged into the row, TalkBack could not reach them).
class TapRow extends StatelessWidget {
  const TapRow({
    super.key,
    required this.child,
    this.trailing,
    this.onTap,
    this.onLongPress,
    this.minHeight = 56,
  });

  final Widget child;
  final Widget? trailing;
  final VoidCallback? onTap;
  final VoidCallback? onLongPress;
  final double minHeight;

  @override
  Widget build(BuildContext context) {
    final trailing = this.trailing;
    final row = MergeSemantics(
      child: InkWell(
        onTap: onTap,
        onLongPress: onLongPress,
        child: Container(
          constraints: BoxConstraints(minHeight: minHeight),
          padding: EdgeInsets.only(
            left: Space.x4,
            right: trailing == null ? Space.x4 : Space.x2,
            top: Space.x2,
            bottom: Space.x2,
          ),
          alignment: Alignment.centerLeft,
          child: child,
        ),
      ),
    );
    if (trailing == null) return row;
    return Row(
      children: [
        Expanded(child: row),
        trailing,
        const SizedBox(width: Space.x1),
      ],
    );
  }
}
