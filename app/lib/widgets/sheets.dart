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

/// A modal bottom sheet for a list: it opens as tall as its content, up to the space below the status bar (and above
/// the keyboard), and scrolls only when the content is taller. [builder] gets the list's controller (hand it to the
/// scrollable, with `shrinkWrap: true`); [title] is the sheet's heading under the drag handle.
Future<T?> showListSheet<T>(
  BuildContext context, {
  String? title,
  required Widget Function(BuildContext context, ScrollController controller)
  builder,
}) => showSheet<T>(
  context,
  builder: (_) => _ListSheet(title: title, builder: builder),
);

class _ListSheet extends StatefulWidget {
  const _ListSheet({required this.title, required this.builder});

  final String? title;
  final Widget Function(BuildContext, ScrollController) builder;

  @override
  State<_ListSheet> createState() => _ListSheetState();
}

class _ListSheetState extends State<_ListSheet> {
  final _controller = ScrollController();

  @override
  void dispose() {
    _controller.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    final title = widget.title;
    return Padding(
      padding: EdgeInsets.only(bottom: MediaQuery.viewInsetsOf(context).bottom),
      child: Column(
        mainAxisSize: MainAxisSize.min,
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          if (title != null)
            Padding(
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
          Flexible(child: widget.builder(context, _controller)),
        ],
      ),
    );
  }
}
