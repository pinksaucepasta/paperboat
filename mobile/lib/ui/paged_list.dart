import 'dart:async';

import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../state/app_models.dart';
import '../state/errors.dart';
import '../state/list_refresh.dart';
import '../state/machines_model.dart';
import '../state/page_cache.dart';
import '../theme/space.dart';
import '../widgets/async_content.dart';
import '../widgets/copy.dart';
import '../widgets/reason_card.dart';
import '../widgets/row_skeletons.dart';
import '../widgets/search_field.dart';
import '../widgets/shown.dart';
import '../widgets/status_dot.dart';
import '../widgets/tap_row.dart';
import 'format.dart';

/// How a row's state dot looks: working, nothing going on, something to look at, or what a terminal's program says: it
/// asks for the person, is done, or failed.
enum Tone {
  good,
  idle,
  warn,
  asks,
  done,
  failed;

  /// The dot's own color; null for [StatusDot]'s online and offline ones.
  Color? color(ColorScheme cs) => switch (this) {
    good || idle => null,
    warn || asks => cs.warning,
    done => cs.primary,
    failed => cs.error,
  };
}

/// States the dot behind a row's name says in full; any other word says why or what to do, and takes the line.
const _dotOnly = {
  'In use', 'Idle', 'Running', 'Closed', // terminals
  'Live', 'Paused', 'Ended', 'Connecting', 'Starting', // tunnels
  'On', 'Waking', 'Offline', // services
};

/// One line of a terminals, tunnels or services list.
class ListItem {
  const ListItem({
    required this.title,
    this.icon,
    this.iconLabel,
    this.subtitle = '',
    this.subtitleLines = 1,
    this.state = '',
    this.tone = Tone.idle,
    this.says = false,
    this.note = '',
    this.url = '',
    this.onTap,
  });

  final String title;

  /// Optional icon shown directly before [title], with [iconLabel] as its tooltip and accessible name.
  final IconData? icon;
  final String? iconLabel;
  final String subtitle;

  /// More than one where cutting its end off would leave out what people need.
  final int subtitleLines;

  /// What it is doing, in the console's words: a dot in [tone] behind the title, and on a line when it says more.
  final String state;

  /// [state] is a word beside the dot: what a terminal's program says.
  final bool says;
  final Tone tone;
  final String note;

  /// The link the row stands for: its ⋮ menu opens, copies and shares it. Empty for none.
  final String url;

  /// Null when the item cannot be opened (a stopped tunnel).
  final VoidCallback? onTap;
}

/// Past this many items a short list gets search; a handful is shorter than the control.
const searchFrom = 8;

/// A choice of what a list shows (Open or Closed, Live or Ended): the first one is the default.
typedef ListFilter = ({String value, String label});

/// One of the console's lists on a phone: the server searches and pages, so it works at hundreds of items. Rows are
/// compact and lazy; the next page is read as the end comes near; loading, failure and empty each say so once.
class PagedList<T> extends StatefulWidget {
  const PagedList({
    super.key,
    required this.cacheKey,
    required this.fetch,
    this.kept,
    this.fill,
    required this.toItem,
    required this.noun,
    required this.empty,
    required this.failedTitle,
    this.filters = const [],
    this.alwaysSearch = false,
    this.onTotal,
    this.fab = false,
  });

  /// What this list is (kind and machine), for the pages kept of it: with the filter and search it names the first
  /// page seen, which shows at once the next time the list is opened while it refreshes.
  final String cacheKey;

  /// One page: [next] is null for the first, or the previous page's `next`.
  final Future<Paged<T>> Function(String q, String filter, String? next) fetch;

  /// What the device kept of this list's first page (no search) from an earlier run: shown at a cold start while the
  /// first read runs.
  final Future<Paged<T>?> Function(String filter)? kept;

  /// The rows with what is slower to know (what a terminal's machine says): the list shows its rows at once and then
  /// these in their place. A failure leaves the rows as they are.
  final Future<List<T>> Function(List<T> rows)? fill;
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

  /// The page has a floating button: the last row scrolls clear of it.
  final bool fab;

  @override
  State<PagedList<T>> createState() => _PagedListState<T>();
}

class _PagedListState<T> extends State<PagedList<T>>
    with AutomaticKeepAliveClientMixin, Shown {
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

  /// The list was asked to read again while it was not on screen: it does once it is.
  var _behind = false;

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
  /// moved. Quiet when there are rows (they stay); a list that never loaded or failed reads again too.
  void _listsMoved() {
    final kind = widget.cacheKey.split(':').first;
    if (!_lists.covers(kind)) return;
    if (shown) {
      unawaited(_load(keep: true));
    } else {
      _behind = true;
    }
  }

  @override
  void onShown() {
    if (!_behind) return;
    // Not while the tree is being built, which is when a list learns it is on screen.
    WidgetsBinding.instance.addPostFrameCallback((_) {
      // Choosing the page may have read it already.
      if (mounted && _behind) unawaited(_load(keep: true));
    });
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
    _behind = false;
    // Rows paged further stay: the first page kept of them would jump back.
    final seen = _pagedFurther && _shownKey == _key
        ? null
        : _cache.read<T>(_key);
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

  /// What is on its way for the rows on screen is theirs no more: its answer is dropped.
  void _drop() {
    _generation++;
    _moreBusy = false;
  }

  Future<void> _fetch() async {
    _drop();
    final generation = _generation;
    final key = _key;
    final scope = _cache.scope;
    // A list paged further is read again as far as it was, so its rows stay where they are.
    final deep = _pagedFurther && _shownKey == key ? _items.length : 0;
    bool gone(Paged<T> page) =>
        !mounted ||
        generation != _generation ||
        scope != _cache.scope ||
        _stale(page);
    try {
      final first = await widget.fetch(_q, _filter, null);
      if (gone(first)) return;
      var page = first;
      while (page.next != null && page.items.length < deep) {
        final more = await widget.fetch(_q, _filter, page.next);
        if (gone(more)) return;
        page = Paged(
          [...page.items, ...more.items],
          more.total,
          more.next,
          workspace: more.workspace,
        );
      }
      _cache.write<T>(key, first, scope: scope);
      setState(() {
        _drop(); // a next page asked for meanwhile was one of the old rows
        _show(page);
        _pagedFurther = page.items.length > first.items.length;
      });
      unawaited(_fill(0));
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

  Future<void> _fill(int from) async {
    final fill = widget.fill;
    if (fill == null) return;
    final generation = _generation;
    final scope = _cache.scope;
    final key = _key;
    final rows = _items.sublist(from);
    final List<T> filled;
    try {
      filled = await fill(rows);
    } catch (_) {
      return;
    }
    if (!mounted || generation != _generation || scope != _cache.scope) return;
    setState(
      () => _items = [
        ..._items.take(from),
        ...filled,
        ..._items.skip(from + rows.length),
      ],
    );
    final page = _cache.read<T>(key);
    if (from == 0 && page != null) {
      _cache.write<T>(
        key,
        Paged(
          filled.take(page.items.length).toList(), // the first page only
          page.total,
          page.next,
          workspace: page.workspace,
        ),
        scope: scope,
      );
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
      final from = _items.length;
      setState(() {
        _items = [..._items, ...page.items];
        _pagedFurther = true;
        _total = page.total;
        _next = page.next;
        _moreBusy = false;
      });
      unawaited(_fill(from));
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
    // A tab says its count itself; the line under it is for what the tab does not say.
    final counted =
        widget.onTotal == null ||
        _q.isNotEmpty ||
        _filter != _defaultFilter ||
        _items.length < _total;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        if (searchable)
          SearchField(hint: 'Search ${widget.noun}', onChanged: _search),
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
        if (_state == LoadState.ready && _total > 0 && counted)
          Padding(
            padding: const EdgeInsets.symmetric(
              horizontal: Space.x4,
              vertical: Space.x1,
            ),
            child: Text(
              shownOf(_items.length, _total, widget.noun),
              style: muted,
            ),
          ),
        Expanded(
          child: Stack(
            children: [
              _body(cs, text, muted),
              // Another filter or search is on its way and the old rows still show.
              if (_state == LoadState.ready &&
                  _shownKey != _key &&
                  _refreshError == null)
                const Align(
                  alignment: Alignment.topCenter,
                  child: LinearProgressIndicator(),
                ),
            ],
          ),
        ),
      ],
    );
  }

  Widget _body(ColorScheme cs, TextTheme text, TextStyle? muted) {
    return AsyncContent(
      state: _state,
      skeleton: const ListSkeleton(),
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
    final more = _next != null;
    return RefreshIndicator(
      onRefresh: () => _load(keep: true),
      child: ListView.builder(
        physics: const AlwaysScrollableScrollPhysics(),
        padding: Space.list(context, bottom: widget.fab ? Space.fab : Space.x4),
        itemCount: _items.isEmpty ? 1 : _items.length + (more ? 1 : 0),
        itemBuilder: (context, i) {
          if (_items.isEmpty) {
            return Padding(
              padding: const EdgeInsets.all(Space.x4),
              child: Text(
                _q.isNotEmpty
                    ? 'No ${widget.noun} match “$_q”'
                    : widget.empty(_filter),
                style: text.bodyMedium?.copyWith(color: cs.onSurfaceVariant),
              ),
            );
          }
          if (i < _items.length) return ListRow(item: widget.toItem(_items[i]));
          return _moreRow(muted);
        },
      ),
    );
  }

  /// The end of what is loaded came near: it reads the next page by itself, and asks only after a failure.
  Widget _moreRow(TextStyle? muted) {
    if (_moreError == null && !_moreBusy) {
      WidgetsBinding.instance.addPostFrameCallback((_) {
        if (mounted && !_moreBusy && _next != null && _moreError == null) {
          unawaited(_more());
        }
      });
    }
    return Padding(
      padding: const EdgeInsets.all(Space.x2),
      child: _moreError == null
          ? const Center(
              child: SizedBox.square(
                dimension: 24,
                child: CircularProgressIndicator(strokeWidth: 2),
              ),
            )
          : Column(
              children: [
                Text(_moreError!, style: muted),
                TextButton(onPressed: _more, child: const Text('Try again')),
              ],
            ),
    );
  }
}

enum _LinkAction { open, copy, share }

class ListRow extends StatelessWidget {
  const ListRow({super.key, required this.item});

  final ListItem item;

  Future<void> _share(BuildContext context) async {
    final messenger = ScaffoldMessenger.of(context);
    try {
      await AppScope.of(context).core.shareLink(item.url);
    } catch (e) {
      showMessageOn(messenger, errorText(e));
    }
  }

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    final muted = text.bodyMedium?.copyWith(color: cs.onSurfaceVariant);
    final enabled = item.onTap != null;
    final opens = item.url.startsWith('https://');
    final line = [
      if (!_dotOnly.contains(item.state) && !item.says) item.state,
      item.note,
    ].where((s) => s.isNotEmpty).join(' · ');
    return TapRow(
      onTap: item.onTap,
      minHeight: 64,
      trailing: item.url.isEmpty
          ? null
          : PopupMenuButton<_LinkAction>(
              tooltip: 'Actions for ${item.title}',
              icon: const Icon(Icons.more_vert),
              onSelected: (a) => switch (a) {
                _LinkAction.open => item.onTap?.call(),
                _LinkAction.copy => copyText(context, item.url, 'address'),
                _LinkAction.share => _share(context),
              },
              itemBuilder: (_) => [
                // The word behind the row's dot, beside the name.
                if (_dotOnly.contains(item.state))
                  PopupMenuItem(
                    enabled: false,
                    child: Row(
                      children: [
                        Flexible(
                          child: Text(
                            item.title,
                            maxLines: 1,
                            overflow: TextOverflow.ellipsis,
                          ),
                        ),
                        Text(' · ${item.state}'),
                      ],
                    ),
                  ),
                if (opens)
                  const PopupMenuItem(
                    value: _LinkAction.open,
                    child: Text('Open in browser'),
                  ),
                const PopupMenuItem(
                  value: _LinkAction.copy,
                  child: Text('Copy address'),
                ),
                const PopupMenuItem(
                  value: _LinkAction.share,
                  child: Text('Share'),
                ),
              ],
            ),
      child: Row(
        children: [
          Expanded(
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Row(
                  children: [
                    if (item.icon != null) ...[
                      Tooltip(
                        message: item.iconLabel ?? '',
                        child: Icon(
                          item.icon,
                          size: 18,
                          color: cs.onSurfaceVariant,
                          semanticLabel: item.iconLabel,
                        ),
                      ),
                      const SizedBox(width: Space.x2),
                    ],
                    Expanded(
                      child: DotName(
                        item.title,
                        state: item.state,
                        says: item.says,
                        // A row with no menu has no other place for the word.
                        tapSays: item.url.isEmpty,
                        on: item.tone == Tone.good,
                        color: item.tone.color(cs),
                        style: text.titleMedium?.copyWith(
                          color: enabled ? null : cs.onSurfaceVariant,
                        ),
                      ),
                    ),
                  ],
                ),
                if (item.subtitle.isNotEmpty)
                  Text(
                    item.subtitle,
                    maxLines: item.subtitleLines,
                    overflow: TextOverflow.ellipsis,
                    style: muted,
                  ),
                if (line.isNotEmpty)
                  Text(
                    line,
                    // What is wrong and what to do about it is not cut off.
                    maxLines: item.tone == Tone.warn ? 2 : 1,
                    overflow: TextOverflow.ellipsis,
                    style: muted,
                  ),
              ],
            ),
          ),
          if (enabled && item.url.isEmpty)
            Icon(Icons.chevron_right, size: 20, color: cs.onSurfaceVariant),
        ],
      ),
    );
  }
}
