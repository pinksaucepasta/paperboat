import 'package:material_ui/material_ui.dart';

import '../theme/motion.dart';

/// A sliver list that fades and folds rows in and out as [items] change, matched by id.
class AnimatedKeyedSliver<T> extends StatefulWidget {
  const AnimatedKeyedSliver({
    super.key,
    required this.items,
    required this.idOf,
    required this.itemBuilder,
  });

  final List<T> items;
  final String Function(T item) idOf;
  final Widget Function(BuildContext context, T item) itemBuilder;

  @override
  State<AnimatedKeyedSliver<T>> createState() => _AnimatedKeyedSliverState<T>();
}

class _AnimatedKeyedSliverState<T> extends State<AnimatedKeyedSliver<T>> {
  final _key = GlobalKey<SliverAnimatedListState>();
  late List<T> _items = List.of(widget.items);

  @override
  void didUpdateWidget(AnimatedKeyedSliver<T> old) {
    super.didUpdateWidget(old);
    _sync();
  }

  Widget _animated(Widget child, Animation<double> animation) => SizeTransition(
    sizeFactor: animation,
    child: FadeTransition(opacity: animation, child: child),
  );

  void _sync() {
    final list = _key.currentState;
    final next = widget.items;
    if (list == null) {
      _items = List.of(next);
      return;
    }
    final nextIds = {for (final item in next) widget.idOf(item)};
    for (var i = _items.length - 1; i >= 0; i--) {
      if (nextIds.contains(widget.idOf(_items[i]))) continue;
      final gone = _items.removeAt(i);
      list.removeItem(
        i,
        (context, animation) =>
            _animated(widget.itemBuilder(context, gone), animation),
        duration: Motion.of(context, Motion.short4),
      );
    }
    final present = {for (final item in _items) widget.idOf(item)};
    for (var i = 0; i < next.length; i++) {
      final id = widget.idOf(next[i]);
      if (i < _items.length && widget.idOf(_items[i]) == id) {
        _items[i] = next[i];
        continue;
      }
      if (present.contains(id)) {
        final moved = _items.indexWhere((e) => widget.idOf(e) == id);
        _items.removeAt(moved);
        list.removeItem(
          moved,
          (context, animation) => const SizedBox.shrink(),
          duration: Duration.zero,
        );
      }
      _items.insert(i, next[i]);
      list.insertItem(i, duration: Motion.of(context, Motion.medium1));
    }
  }

  @override
  Widget build(BuildContext context) {
    return SliverAnimatedList(
      key: _key,
      initialItemCount: _items.length,
      itemBuilder: (context, index, animation) =>
          _animated(widget.itemBuilder(context, _items[index]), animation),
    );
  }
}
