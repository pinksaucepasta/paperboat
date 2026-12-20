import '../core/models.dart';

/// The first page of each list the person has looked at (terminals, previews and tunnels, by machine, filter and
/// search), kept while the app runs: a list shows at once when it is opened again, and refreshes behind it. The app
/// held nothing between visits, so every list, and Back to one, started from a skeleton. Tailscale's app keeps what
/// it last knew in memory in the same way. A workspace or account switch and a sign-out empty it: the rows belong to
/// that scope.
class PageCache {
  /// More than a person looks at in a session; the oldest go first.
  static const _max = 64;

  final Map<String, Paged<Object?>> _pages = {};

  Paged<T>? read<T>(String key) {
    final page = _pages[key];
    if (page == null) return null;
    return Paged<T>(
      page.items.cast<T>().toList(),
      page.total,
      page.next,
      workspace: page.workspace,
    );
  }

  void write<T>(String key, Paged<T> page) {
    _pages.remove(key); // the newest is last
    _pages[key] = Paged<Object?>(
      page.items,
      page.total,
      page.next,
      workspace: page.workspace,
    );
    while (_pages.length > _max) {
      _pages.remove(_pages.keys.first);
    }
  }

  void clear() => _pages.clear();
}
