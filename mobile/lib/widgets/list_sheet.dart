import 'package:material_ui/material_ui.dart';

import '../theme/space.dart';

/// A modal bottom sheet for a list that can be long, as Material 3 does it: it opens at [initialSize] of the screen,
/// drags up to 90% (never under the status bar) and down to close. [builder] gets the controller of the list it shows
/// (hand it to the one scrollable); [title] is the sheet's heading under the drag handle.
Future<T?> showListSheet<T>(
  BuildContext context, {
  String? title,
  double initialSize = 0.6,
  required Widget Function(BuildContext context, ScrollController controller)
  builder,
}) => showModalBottomSheet<T>(
  context: context,
  isScrollControlled: true,
  useSafeArea: true,
  showDragHandle: true,
  builder: (_) => DraggableScrollableSheet(
    expand: false,
    initialChildSize: initialSize,
    minChildSize: 0.25,
    maxChildSize: 0.9,
    builder: (context, controller) => Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        if (title != null)
          Padding(
            padding: const EdgeInsets.fromLTRB(Space.x4, 0, Space.x4, Space.x2),
            child: Semantics(
              header: true,
              child: Text(
                title,
                style: Theme.of(context).textTheme.titleMedium,
              ),
            ),
          ),
        Expanded(child: builder(context, controller)),
      ],
    ),
  ),
);
