import 'package:material_ui/material_ui.dart';

import '../state/machines_model.dart';
import '../theme/app_theme.dart';
import '../theme/space.dart';
import '../widgets/reason_card.dart';
import '../widgets/skeleton.dart';
import '../widgets/status_dot.dart';
import '../widgets/tap_row.dart';

String bareUrl(String url) => url.replaceFirst(RegExp('^https?://'), '');

String stateWord(String state) => state.isEmpty
    ? ''
    : state[0].toUpperCase() + state.substring(1).replaceAll('_', ' ');

bool isLive(String state) =>
    const {'active', 'online', 'connected', 'running', 'up'}.contains(state);

/// One line of a machine's terminals, previews or tunnels list.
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

/// Past this many items a list gets search and a status filter; a handful is shorter than the controls.
const searchFrom = 8;

/// A list that scales: lazy rows, search and a status filter once it is long, and one honest state for loading,
/// failure and empty. The rows are compact; tapping one opens it.
class ItemList extends StatefulWidget {
  const ItemList({
    super.key,
    required this.state,
    required this.items,
    required this.empty,
    required this.failedTitle,
    this.error,
    this.onRetry,
    this.header,
    this.footer,
    this.openIcon = Icons.chevron_right,
  });

  final LoadState state;
  final List<ListItem> items;
  final String empty;
  final String failedTitle;
  final String? error;
  final VoidCallback? onRetry;
  final Widget? header;
  final String? footer;
  final IconData openIcon;

  @override
  State<ItemList> createState() => _ItemListState();
}

class _ItemListState extends State<ItemList> {
  String _query = '';
  String? _status; // null: all; 'live'; 'other'

  List<ListItem> get _shown {
    final q = _query.trim().toLowerCase();
    return [
      for (final i in widget.items)
        if ((_status == null || (_status == 'live') == i.live) &&
            (q.isEmpty ||
                '${i.title} ${i.subtitle} ${i.note}'.toLowerCase().contains(q)))
          i,
    ];
  }

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final text = Theme.of(context).textTheme;
    if (widget.state == LoadState.loading) {
      return const Padding(
        padding: EdgeInsets.all(Space.x4),
        child: Skeleton(height: 16),
      );
    }
    if (widget.state == LoadState.failed) {
      return ListView(
        padding: const EdgeInsets.all(Space.x4),
        children: [
          ProblemCard(
            title: widget.failedTitle,
            message: widget.error,
            onRetry: widget.onRetry,
          ),
        ],
      );
    }
    final long = widget.items.length > searchFrom;
    final shown = _shown;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        ?widget.header,
        if (long)
          Padding(
            padding: const EdgeInsets.fromLTRB(
              Space.x4,
              Space.x2,
              Space.x4,
              Space.x1,
            ),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                SearchBar(
                  hintText: 'Search',
                  elevation: const WidgetStatePropertyAll(0),
                  leading: const Icon(Icons.search),
                  onChanged: (v) => setState(() => _query = v),
                ),
                const SizedBox(height: Space.x2),
                Wrap(
                  spacing: Space.x2,
                  children: [
                    for (final (value, label) in const [
                      (null, 'All'),
                      ('live', 'Active'),
                      ('other', 'Stopped'),
                    ])
                      FilterChip(
                        label: Text(label),
                        selected: _status == value,
                        onSelected: (_) => setState(() => _status = value),
                      ),
                  ],
                ),
              ],
            ),
          ),
        Expanded(
          child: widget.items.isEmpty || shown.isEmpty
              ? Padding(
                  padding: const EdgeInsets.all(Space.x4),
                  child: Text(
                    widget.items.isEmpty ? widget.empty : 'Nothing matches.',
                    style: text.bodyMedium?.copyWith(
                      color: cs.onSurfaceVariant,
                    ),
                  ),
                )
              : ListView.builder(
                  itemCount: shown.length + (widget.footer == null ? 0 : 1),
                  itemBuilder: (context, i) => i == shown.length
                      ? Padding(
                          padding: const EdgeInsets.all(Space.x4),
                          child: Text(
                            widget.footer!,
                            style: text.bodySmall?.copyWith(
                              color: cs.onSurfaceVariant,
                            ),
                          ),
                        )
                      : _Row(item: shown[i], icon: widget.openIcon),
                ),
        ),
      ],
    );
  }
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
