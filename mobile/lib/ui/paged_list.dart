import 'dart:async';

import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../state/errors.dart';
import '../state/list_refresh.dart';
import '../state/machines_model.dart';
import '../state/page_cache.dart';
import '../theme/app_theme.dart';
import '../theme/space.dart';
import '../widgets/async_content.dart';
import '../widgets/reason_card.dart';
import '../widgets/row_skeletons.dart';
import '../widgets/status_dot.dart';
import '../widgets/tap_row.dart';

String bareUrl(String url) => url.replaceFirst(RegExp('^https?://'), '');

String stateWord(String state) => state.isEmpty
    ? ''
    : state[0].toUpperCase() + state.substring(1).replaceAll('_', ' ');

bool isLive(String state) => const {
  'active',
  'online',
  'connected',
  'running',
  'ready',
  'up',
}.contains(state);

/// One line of a terminals, previews or tunnels list.
class ListItem {
  const ListItem({
    required this.title,
    this.subtitle = '',
    this.state = '',
    this.note = '',
    this.onTap,
    this.semantics = '',
  });

  final String title;
  final String subtitle;
  final String state;
  final String note;
  final String semantics;

  /// Null when the item cannot be opened (a stopped tunnel).
  final VoidCallback? onTap;

  bool get live => isLive(state);
}

/// Past this many items a short list gets search; a handful is shorter than the control.
const searchFrom = 8;

/// A choice of what a list shows (Open or Closed, Live or Ended): the first one is the default.
typedef ListFilter = ({String value, String label});

/// One of the console's lists on a phone: the server searches and pages, so it works at hundreds of items. Rows are
/// compact and lazy; "Show more" fetches the next page; loading, failure and empty each say so once.
class PagedList<T> extends StatefulWidget {
  const PagedList({
    super.key,
    required this.cacheKey,
    required this.fetch,
    this.kept,
    required this.toItem,
    required this.noun,
    required this.empty,
    required this.failedTitle,
    this.filters = const [],
    this.alwaysSearch = false,
    this.onTotal,
    this.footer,
    this.openIcon = Icons.chevron_right,
  });

  /// What this list is (kind and machine), for the pages kept of it: with the filter and search it names the first
  /// page seen, which shows at once the next time the list is opened while it refreshes.
  final String cacheKey;

  /// One page: [next] is null for the first, or the previous page's `next`.
  final Future<Paged<T>> Function(String q, String filter, String? next) fetch;

  /// What the device kept of this list's first page (no search) from an earlier run: shown at a cold start while the
  /// first read runs.
  final Future<Paged<T>?> Function(String filter)? kept;
  final ListItem Function(T item) toItem;

  /// Plural, lower case: "terminals" for "Search terminals" and "No terminals match “x”".
  final String noun;

  /// What an empty list says, for the chosen filter.
  final String Function(String filter) empty;
  final String failedTitle;
  final List<ListFilter> filters;

  /// Search is always shown (a whole-account list), not only once the list is long.
  final bool alwaysSearch;

  /// The total of the default view, for a tab's count; not called while searching or filtering.
  final void Function(int total)? onTotal;
  final String? footer;
  final IconData openIcon;

  @override
  State<PagedList<T>> createState() => _PagedListState<T>();
}

class _PagedListState<T> extends State<PagedList<T>>
    with AutomaticKeepAliveClientMixin {
  var _q = '';
  late var _filter = widget.filters.isEmpty ? '' : widget.filters.first.value;
  var _state = LoadState.loading;
  var _items = <T>[];
  var _total = 0;
  String? _next;
  String? _error;
  var _moreBusy = false;
  String? _moreError;
  var _wasLong = false;
  String? _shownKey; // the search and filter the rows on screen are the page of
  var _generation = 0; // a late answer to an older search or filter is dropped
  Timer? _debounce;
  late final PageCache _cache;
  late final ListRefresh _lists;
  var _pagedFurther = false;

  /// Why the refresh behind a list shown from memory failed; the rows stay.
  String? _refreshError;

  @override
  bool get wantKeepAlive => true;

  String get _key => '${widget.cacheKey}|$_filter|$_q';

  @override
  void initState() {
    super.initState();
    final models = AppScope.read(context);
    _cache = models.pages;
    _lists = models.lists..addListener(_listsMoved);
    final seen = _cache.read<T>(_key);
    if (seen != null) _show(seen);
    _fetch();
    // After _fetch: its generation is the read the kept page waits behind.
    if (seen == null) unawaited(_showKept());
  }

  /// The app asks for a read: it came back to the front, a page was chosen again, or the core says this kind of list
  /// moved. Quiet when there are rows (they stay); a list that never loaded or failed reads again too. A list the
  /// person has paged further keeps its rows (it would jump back to the first page).
  void _listsMoved() {
    final kind = widget.cacheKey.split(':').first;
    if (_lists.covers(kind) && !_pagedFurther) {
      unawaited(_load(keep: true));
    }
  }

  @override
  void dispose() {
    _lists.removeListener(_listsMoved);
    _debounce?.cancel();
    super.dispose();
  }

  /// Reads the first page again. What was seen for this search and filter shows meanwhile; with nothing seen the rows
  /// already on screen stay until the reply (a filter or search changes what they are, never to a skeleton and back),
  /// and a list with nothing yet shows its skeleton.
  Future<void> _load({bool keep = false}) {
    final seen = _cache.read<T>(_key);
    setState(() {
      _moreError = null;
      _refreshError = null;
      if (seen != null) {
        _show(seen);
      } else if (!keep && _state != LoadState.ready) {
        _state = LoadState.loading;
      }
    });
    return _fetch();
  }

  /// Puts [page] on screen as the list; the caller makes it a setState when the widget is built.
  void _show(Paged<T> page) {
    _items = [...page.items];
    _pagedFurther = false;
    _total = page.total;
    _next = page.next;
    _wasLong = _wasLong || page.total > searchFrom;
    _state = LoadState.ready;
    _shownKey = _key;
    _refreshError = null;
    if (_q.isEmpty && _filter == _defaultFilter) {
      // A parent's count is set after the frame: this can run in initState.
      final total = page.total;
      WidgetsBinding.instance.addPostFrameCallback((_) {
        if (mounted) widget.onTotal?.call(total);
      });
    }
  }

  /// Shows what the device kept while the first read is out; the read replaces it (and a failure leaves it).
  Future<void> _showKept() async {
    final read = widget.kept;
    if (read == null || _q.isNotEmpty) return;
    final generation = _generation;
    Paged<T>? kept;
    try {
      kept = await read(_filter);
    } catch (_) {
      return;
    }
    if (kept == null ||
        !mounted ||
        generation != _generation ||
        _state != LoadState.loading ||
        _stale(kept)) {
      return;
    }
    final page = kept;
    setState(() => _show(page));
  }

  /// A page read in another workspace than the app shows (a reply that crossed a switch) is not this list's.
  bool _stale(Paged<T> page) {
    final shown = AppScope.read(context).workspace.current?.id;
    return shown != null && page.workspace != null && page.workspace != shown;
  }

  Future<void> _fetch() async {
    final generation = ++_generation;
    final key = _key;
    final scope = _cache.scope;
    try {
      final page = await widget.fetch(_q, _filter, null);
      if (!mounted ||
          generation != _generation ||
          scope != _cache.scope ||
          _stale(page)) {
        return;
      }
      _cache.write<T>(key, page, scope: scope);
      setState(() => _show(page));
    } catch (e) {
      if (!mounted || generation != _generation) return;
      setState(() {
        if (_state == LoadState.ready && _shownKey == key) {
          _refreshError = errorText(
            e,
          ); // what is shown stays, and says it is not fresh
        } else {
          _error = errorText(e);
          _state = LoadState.failed;
        }
      });
    }
  }

  String get _defaultFilter =>
      widget.filters.isEmpty ? '' : widget.filters.first.value;

  Future<void> _more() async {
    final generation = _generation;
    final scope = _cache.scope;
    setState(() {
      _moreBusy = true;
      _moreError = null;
    });
    try {
      final page = await widget.fetch(_q, _filter, _next);
      if (!mounted ||
          generation != _generation ||
          scope != _cache.scope ||
          _stale(page)) {
        return;
      }
      setState(() {
        _items = [..._items, ...page.items];
        _pagedFurther = true;
        _total = page.total;
        _next = page.next;
        _moreBusy = false;
      });
    } catch (e) {
      if (!mounted || generation != _generation) return;
      setState(() {
        _moreError = errorText(e);
        _moreBusy = false;
      });
    }
  }

  void _search(String value) {
    _debounce?.cancel();
    _debounce = Timer(const Duration(milliseconds: 300), () {
      _q = value.trim();
      _load();
    });
  }

  @override
  Widget build(BuildContext context) {
    super.build(context);
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    final muted = text.bodySmall?.copyWith(color: cs.onSurfaceVariant);
    final searchable = widget.alwaysSearch || _wasLong || _q.isNotEmpty;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        if (searchable)
          Padding(
            padding: const EdgeInsets.fromLTRB(
              Space.x4,
              Space.x2,
              Space.x4,
              Space.x1,
            ),
            child: SearchBar(
              hintText: 'Search ${widget.noun}',
              elevation: const WidgetStatePropertyAll(0),
              leading: const Icon(Icons.search),
              onChanged: _search,
            ),
          ),
        if (widget.filters.isNotEmpty)
          Padding(
            padding: const EdgeInsets.symmetric(
              horizontal: Space.x4,
              vertical: Space.x1,
            ),
            child: Wrap(
              spacing: Space.x2,
              children: [
                for (final f in widget.filters)
                  ChoiceChip(
                    label: Text(f.label),
                    selected: _filter == f.value,
                    onSelected: (_) {
                      _filter = f.value;
                      _load();
                    },
                  ),
              ],
            ),
          ),
        if (_refreshError != null)
          Padding(
            padding: const EdgeInsets.symmetric(
              horizontal: Space.x4,
              vertical: Space.x1,
            ),
            child: Row(
              children: [
                Expanded(
                  child: Text(
                    'Couldn’t refresh: $_refreshError',
                    style: muted?.copyWith(color: cs.error),
                  ),
                ),
                TextButton(
                  onPressed: () => _load(keep: true),
                  child: const Text('Retry'),
                ),
              ],
            ),
          ),
        if (_state == LoadState.ready && _total > 0)
          Padding(
            padding: const EdgeInsets.symmetric(
              horizontal: Space.x4,
              vertical: Space.x1,
            ),
            child: Text(
              _items.length < _total
                  ? 'Showing ${_items.length} of $_total ${widget.noun}'
                  : '$_total ${widget.noun}',
              style: muted,
            ),
          ),
        Expanded(child: _body(cs, text, muted)),
      ],
    );
  }

  Widget _body(ColorScheme cs, TextTheme text, TextStyle? muted) {
    return AsyncContent(
      state: _state,
      skeleton: const TwoLineListSkeleton(),
      failed: (context) => ListView(
        padding: const EdgeInsets.all(Space.x4),
        children: [
          ProblemCard(
            title: widget.failedTitle,
            message: _error,
            onRetry: _load,
          ),
        ],
      ),
      ready: (context) => _rows(cs, text, muted),
    );
  }

  Widget _rows(ColorScheme cs, TextTheme text, TextStyle? muted) {
    if (_items.isEmpty) {
      return ListView(
        padding: const EdgeInsets.all(Space.x4),
        children: [
          Text(
            _q.isNotEmpty
                ? 'No ${widget.noun} match “$_q”'
                : widget.empty(_filter),
            style: text.bodyMedium?.copyWith(color: cs.onSurfaceVariant),
          ),
        ],
      );
    }
    final tail = (_next != null ? 1 : 0) + (widget.footer == null ? 0 : 1);
    return RefreshIndicator(
      onRefresh: () => _load(keep: true),
      child: ListView.builder(
        itemCount: _items.length + tail,
        itemBuilder: (context, i) {
          if (i < _items.length) {
            return _Row(item: widget.toItem(_items[i]), icon: widget.openIcon);
          }
          if (_next != null && i == _items.length) return _moreRow(muted);
          return Padding(
            padding: const EdgeInsets.all(Space.x4),
            child: Text(widget.footer!, style: muted),
          );
        },
      ),
    );
  }

  Widget _moreRow(TextStyle? muted) => Padding(
    padding: const EdgeInsets.all(Space.x2),
    child: Column(
      children: [
        if (_moreError != null)
          Padding(
            padding: const EdgeInsets.only(bottom: Space.x1),
            child: Text(_moreError!, style: muted),
          ),
        if (_moreBusy)
          const Padding(
            padding: EdgeInsets.all(Space.x2),
            child: SizedBox.square(
              dimension: 24,
              child: CircularProgressIndicator(strokeWidth: 2),
            ),
          )
        else
          TextButton(
            onPressed: _more,
            child: Text(
              _moreError == null
                  ? 'Show more (${_total - _items.length} left)'
                  : 'Try again',
            ),
          ),
      ],
    ),
  );
}

class _Row extends StatelessWidget {
  const _Row({required this.item, required this.icon});

  final ListItem item;
  final IconData icon;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    final muted = text.bodySmall?.copyWith(color: cs.onSurfaceVariant);
    final enabled = item.onTap != null;
    return Opacity(
      opacity: enabled ? 1 : 0.6,
      child: Semantics(
        hint: item.semantics.isEmpty ? null : item.semantics,
        child: TapRow(
          onTap: item.onTap,
          minHeight: 56,
          child: Row(
            children: [
              if (item.state.isNotEmpty) ...[
                StatusDot(on: item.live),
                const SizedBox(width: Space.x3),
              ],
              Expanded(
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    Text(
                      item.title,
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: AppText.mono().copyWith(color: cs.onSurface),
                    ),
                    if (item.subtitle.isNotEmpty)
                      Text(
                        item.subtitle,
                        maxLines: 1,
                        overflow: TextOverflow.ellipsis,
                        style: muted,
                      ),
                    if (item.note.isNotEmpty || item.state.isNotEmpty)
                      Text(
                        [
                          if (item.state.isNotEmpty) stateWord(item.state),
                          if (item.note.isNotEmpty) item.note,
                        ].join(' · '),
                        style: muted,
                      ),
                  ],
                ),
              ),
              if (enabled) Icon(icon, size: 20, color: cs.onSurfaceVariant),
            ],
          ),
        ),
      ),
    );
  }
}
