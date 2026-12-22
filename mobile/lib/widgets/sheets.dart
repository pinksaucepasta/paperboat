import 'package:material_ui/material_ui.dart';

import '../theme/space.dart';

/// The app's sheets and dialogs: every one opens through here, so they look and move alike.

/// A sheet that is as tall as its content (and scrolls itself when that is more than the screen): Material 3's modal
/// bottom sheet with its drag handle, below the status bar.
Future<T?> showSheet<T>(
  BuildContext context, {
  required WidgetBuilder builder,
}) => showModalBottomSheet<T>(
  context: context,
  isScrollControlled: true,
  useSafeArea: true,
  showDragHandle: true,
  builder: builder,
);

/// A dialog: Material 3's, with the theme's shape and motion.
Future<T?> showAppDialog<T>(
  BuildContext context, {
  required WidgetBuilder builder,
}) => showDialog<T>(context: context, builder: builder);

/// Asks before something that cannot be undone; true only when the person chose [action], which is in the error colour.
Future<bool> confirm(
  BuildContext context, {
  required String title,
  String? body,
  required String action,
}) async =>
    await showAppDialog<bool>(
      context,
      builder: (dialog) => AlertDialog(
        title: Text(title),
        content: body == null ? null : Text(body),
        actions: [
          TextButton(
            onPressed: () => Navigator.of(dialog).pop(false),
            child: const Text('Cancel'),
          ),
          TextButton(
            style: TextButton.styleFrom(
              foregroundColor: Theme.of(dialog).colorScheme.error,
            ),
            onPressed: () => Navigator.of(dialog).pop(true),
            child: Text(action),
          ),
        ],
      ),
    ) ??
    false;

const _minSize = 0.25;
const _maxSize = 0.9;

/// A modal bottom sheet for a list that can be long, as Material 3 does it: it opens at [initialSize] of the screen,
/// drags up to 90% (never under the status bar) and down to close. [builder] gets the controller of the list it shows
/// (hand it to the one scrollable); [title] is the sheet's heading under the drag handle, and dragging it moves the
/// sheet too, so a list that opened scrolled to its chosen row can still be pulled up.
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
  builder: (_) =>
      _ListSheet(title: title, initialSize: initialSize, builder: builder),
);

class _ListSheet extends StatefulWidget {
  const _ListSheet({
    required this.title,
    required this.initialSize,
    required this.builder,
  });

  final String? title;
  final double initialSize;
  final Widget Function(BuildContext, ScrollController) builder;

  @override
  State<_ListSheet> createState() => _ListSheetState();
}

class _ListSheetState extends State<_ListSheet> {
  final _sheet = DraggableScrollableController();

  @override
  void dispose() {
    _sheet.dispose();
    super.dispose();
  }

  void _drag(DragUpdateDetails d) {
    if (!_sheet.isAttached) return;
    final screen = MediaQuery.sizeOf(context).height;
    _sheet.jumpTo(
      (_sheet.size - d.delta.dy / screen).clamp(_minSize, _maxSize),
    );
  }

  @override
  Widget build(BuildContext context) {
    final title = widget.title;
    return DraggableScrollableSheet(
      controller: _sheet,
      expand: false,
      initialChildSize: widget.initialSize,
      minChildSize: _minSize,
      maxChildSize: _maxSize,
      builder: (context, list) => Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          if (title != null)
            GestureDetector(
              behavior: HitTestBehavior.opaque,
              onVerticalDragUpdate: _drag,
              child: Padding(
                padding: const EdgeInsets.fromLTRB(
                  Space.x4,
                  0,
                  Space.x4,
                  Space.x2,
                ),
                child: Semantics(
                  header: true,
                  child: Text(
                    title,
                    style: Theme.of(context).textTheme.titleMedium,
                  ),
                ),
              ),
            ),
          Expanded(child: widget.builder(context, list)),
        ],
      ),
    );
  }
}
