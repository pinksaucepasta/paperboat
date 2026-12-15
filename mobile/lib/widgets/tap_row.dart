import 'package:material_ui/material_ui.dart';

import '../theme/tokens.dart';

/// A list row at least 56dp high, with the console's divider line and a visible focus ring for D-pad use.
class TapRow extends StatefulWidget {
  const TapRow({
    super.key,
    required this.child,
    this.onTap,
    this.onLongPress,
    this.minHeight = 56,
    this.divider = true,
  });

  final Widget child;
  final VoidCallback? onTap;
  final VoidCallback? onLongPress;
  final double minHeight;
  final bool divider;

  @override
  State<TapRow> createState() => _TapRowState();
}

class _TapRowState extends State<TapRow> {
  bool _focused = false;

  @override
  Widget build(BuildContext context) {
    final t = Tokens.of(context);
    return MergeSemantics(
      child: InkWell(
        onTap: widget.onTap,
        onLongPress: widget.onLongPress,
        onFocusChange: (focused) => setState(() => _focused = focused),
        child: Container(
          constraints: BoxConstraints(minHeight: widget.minHeight),
          padding: const EdgeInsets.symmetric(
            horizontal: Space.x4,
            vertical: Space.x2,
          ),
          alignment: Alignment.centerLeft,
          decoration: BoxDecoration(
            border: _focused
                ? Border.all(color: t.brandInk, width: 2)
                : (widget.divider
                      ? Border(bottom: BorderSide(color: t.divider))
                      : null),
          ),
          child: widget.child,
        ),
      ),
    );
  }
}
