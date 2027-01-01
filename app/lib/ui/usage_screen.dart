import 'dart:async';
import 'dart:math';

import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../core/usage_models.dart';
import '../state/app_models.dart';
import '../state/errors.dart';
import '../state/list_refresh.dart';
import '../theme/space.dart';
import '../widgets/async_content.dart';
import '../widgets/row_skeletons.dart';
import '../widgets/section_header.dart';
import '../widgets/sheets.dart';
import '../widgets/shown.dart';
import '../widgets/states.dart';
import 'format.dart';
import 'open_url.dart';
import 'usage_parts.dart';

// The console's Usage page (console/components/usage/) in its numbers, words and colors: the included traffic, then one
// period's traffic in total, by path, over time and by machine. A machine's row opens the same for that machine alone.

/// The console's periods (console/lib/usage-period.ts) and its two names for the billing one.
const _periodNames = {
  'billing': 'This billing period',
  'month': 'This month',
  '24h': 'Last 24 hours',
  '7d': 'Last 7 days',
  '30d': 'Last 30 days',
};

/// Shows at once what was last read (this run's, else what the device kept), reads again behind it, and keeps it with
/// a note when that fails. With a [machine], that machine's usage alone, by resource.
class UsageScreen extends StatefulWidget {
  const UsageScreen({super.key, this.machine});

  final String? machine;

  @override
  State<UsageScreen> createState() => _UsageScreenState();
}

class _UsageScreenState extends State<UsageScreen> with Shown<UsageScreen> {
  static const _key = 'usage';

  late final AppModels _models;
  late final ListRefresh _refresh;
  UsageSummary? _data;

  /// Why the last read failed as a whole.
  String? _failed;
  var _generation = 0;
  var _behind = false;

  /// The chosen period (null: the console's default) and relays and edges.
  String? _period;
  var _source = 'all';

  /// Another period is being read; the drawn one stays until it arrives.
  var _switching = false;

  /// What the device keeps is the whole workspace's default period.
  bool get _kept => _period == null && widget.machine == null;

  @override
  void initState() {
    super.initState();
    _models = AppScope.read(context);
    _refresh = _models.lists..addListener(_moved);
    if (_kept) _data = _models.pages.read<UsageSummary>(_key)?.items.first;
    unawaited(_load());
    if (_data == null && _kept) unawaited(_showKept());
  }

  @override
  void dispose() {
    _refresh.removeListener(_moved);
    super.dispose();
  }

  void _moved() {
    if (!_refresh.covers(_key)) return;
    if (shown) {
      unawaited(_load());
    } else {
      _behind = true;
    }
  }

  @override
  void onShown() {
    if (!_behind) return;
    // Not while the tree is being built.
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (mounted && _behind) unawaited(_load());
    });
  }

  /// A reply read in another workspace than the app shows (it crossed a switch) is not this screen's.
  bool _stale(UsageSummary reply) {
    final current = _models.workspace.current?.id;
    return current != null &&
        reply.workspace != null &&
        reply.workspace != current;
  }

  Future<void> _load() async {
    _behind = false;
    final generation = ++_generation;
    final scope = _models.pages.scope;
    final keep = _kept;
    bool gone() =>
        !mounted || generation != _generation || scope != _models.pages.scope;
    try {
      final reply = await _models.core.usage(
        period: _period,
        machine: widget.machine,
      );
      if (gone() || _stale(reply)) return;
      final next = reply.over(_data);
      if (keep) {
        _models.pages.write<UsageSummary>(
          _key,
          Paged([next], 1, null),
          scope: scope,
        );
      }
      setState(() {
        _data = next;
        _failed = null;
        _switching = false;
      });
    } catch (e) {
      // `conflict`: the workspace changed while loading; the switch builds this screen again.
      if (gone() || errorCode(e) == 'conflict') return;
      setState(() {
        _failed = errorText(e);
        _switching = false;
      });
    }
  }

  Future<void> _showKept() async {
    final UsageSummary? kept;
    try {
      kept = await _models.core.keptUsage();
    } catch (_) {
      return;
    }
    if (kept == null || !mounted || _data != null || _stale(kept)) return;
    setState(() => _data = kept);
  }

  void _retry() {
    setState(() => _failed = null);
    unawaited(_load());
  }

  void _choosePeriod(String period) {
    setState(() {
      _period = period;
      _switching = true;
      _failed = null;
    });
    unawaited(_load());
  }

  @override
  Widget build(BuildContext context) => PollWhileShown(
    every: const Duration(minutes: 1), // no event says that traffic moved
    onTick: () => unawaited(_load()),
    child: _page(context),
  );

  Widget _page(BuildContext context) {
    final data = _data;
    final failed = _failed;
    if (data == null && failed != null) {
      return LoadError(what: 'usage', message: failed, onRetry: _retry);
    }
    return RefreshIndicator(
      onRefresh: _load,
      child: ListView(
        physics: const AlwaysScrollableScrollPhysics(),
        padding: Space.screen(context),
        children: data == null
            ? [
                DelayedSkeleton(
                  child: UsageSkeleton(
                    included:
                        widget.machine == null &&
                        _models.session.features.contains('billing'),
                  ),
                ),
              ]
            : _sections(data, failed),
      ),
    );
  }

  List<Widget> _sections(UsageSummary data, String? failed) {
    final included = data.included;
    final traffic = data.traffic;
    // What is on screen is older than the last try.
    final stale =
        failed ??
        (included != null ? data.includedError : null) ??
        (traffic != null ? data.trafficError : null);
    return [
      if (stale != null) _StaleNote(at: data.at, message: stale),
      if (included != null)
        ..._included(data, included)
      else if (data.includedError != null) ...[
        const SectionHeader('Included traffic'),
        _Missing(data.includedError!, _retry),
      ],
      if (traffic != null || data.trafficError != null)
        ..._traffic(data, traffic),
      if (included == null && traffic == null && data.error == null)
        const Padding(
          padding: EdgeInsets.all(Space.x4),
          child: Text('Usage is not shown to you in this workspace.'),
        ),
    ];
  }

  /// console/components/usage/fair-use.tsx.
  List<Widget> _included(UsageSummary data, IncludedTraffic included) {
    final theme = Theme.of(context);
    final cs = theme.colorScheme;
    final muted = mutedStyle(theme);
    final amount = included.amountBytes ?? 0;
    final until = included.resetsAt;
    final strong = theme.textTheme.titleMedium?.copyWith(
      fontWeight: FontWeight.w600,
    );
    return [
      const SectionHeader('Included traffic'),
      Padding(
        padding: const EdgeInsets.only(left: Space.x4, right: Space.x1),
        child: Row(
          children: [
            Expanded(
              child: included.ownEdges
                  ? Text('Unlimited', style: strong)
                  : included.throttled
                  ? Text(
                      'Slowed to ${speedText(included.throttleMbit)}'
                      '${until == null ? '' : ' until ${dayText(until)}'}',
                      style: strong,
                    )
                  : Wrap(
                      crossAxisAlignment: WrapCrossAlignment.end,
                      spacing: Space.x2,
                      children: [
                        OneLine(
                          trafficBytes(max(0, amount - included.usedBytes)),
                          figureStyle(theme),
                        ),
                        Padding(
                          padding: const EdgeInsets.only(bottom: 2),
                          child: OneLine(
                            'left of ${trafficBytes(amount)}',
                            muted,
                          ),
                        ),
                      ],
                    ),
            ),
            IconButton(
              tooltip: 'About hosted traffic',
              icon: const Icon(Icons.info_outline, size: 20),
              color: cs.onSurfaceVariant,
              onPressed: () => _explain(included),
            ),
          ],
        ),
      ),
      if (!included.ownEdges) ..._allowance(data, included, amount),
      if (included.nearly) _more(included),
    ];
  }

  /// The bar, its split by relay and edge, and when it starts over (console/components/usage/allowance.tsx).
  List<Widget> _allowance(
    UsageSummary data,
    IncludedTraffic included,
    int amount,
  ) {
    final theme = Theme.of(context);
    final cs = theme.colorScheme;
    final muted = mutedStyle(theme);
    final until = included.resetsAt;
    final split = data.split;
    final kinds = [
      (label: 'Relay', color: cs.pathRelay, bytes: split?.relay ?? 0),
      (label: 'Edge', color: cs.pathEdge, bytes: split?.edge ?? 0),
    ];
    return [
      inset(
        Semantics(
          label: 'Included traffic used',
          value:
              '${trafficBytes(included.usedBytes)} of ${trafficBytes(amount)}',
          child: Meter(
            share: amount > 0 ? min(1.0, included.usedBytes / amount) : 1.0,
            parts: split == null ? const [] : kinds,
            fallback: included.throttled ? cs.usedUp : cs.primary,
          ),
        ),
      ),
      const SizedBox(height: Space.x2),
      inset(
        Wrap(
          alignment: WrapAlignment.spaceBetween,
          crossAxisAlignment: WrapCrossAlignment.center,
          spacing: Space.x4,
          runSpacing: Space.x1,
          children: [
            if (split != null)
              Legend(kinds)
            else if (data.splitFailed)
              Wrap(
                crossAxisAlignment: WrapCrossAlignment.center,
                children: [
                  Text('Couldn’t load the split.', style: muted),
                  TextButton(onPressed: _retry, child: const Text('Retry')),
                ],
              ),
            if (until != null) Text('Resets ${dayText(until)}', style: muted),
          ],
        ),
      ),
    ];
  }

  /// Past 80%: more, on the console's Billing page, for who may buy it.
  Widget _more(IncludedTraffic included) {
    final theme = Theme.of(context);
    final workspace = _models.workspace.current?.id;
    void billing() => unawaited(
      openConsole(
        context,
        workspace == null ? '/billing' : '/billing?workspace=$workspace',
      ),
    );
    return Padding(
      padding: const EdgeInsets.fromLTRB(Space.x4, Space.x2, Space.x4, 0),
      child: included.canBuy
          ? Wrap(
              spacing: Space.x2,
              runSpacing: Space.x1,
              children: [
                if (!included.granted)
                  FilledButton(
                    onPressed: billing,
                    child: const Text('Add bandwidth'),
                  ),
                OutlinedButton(
                  onPressed: billing,
                  child: Text(included.granted ? 'Subscribe' : 'Change plan'),
                ),
              ],
            )
          : Text(
              'Ask the owner or a billing admin to add bandwidth.',
              style: mutedStyle(theme),
            ),
    );
  }

  /// The card's one explanation, the console's ⓘ.
  void _explain(IncludedTraffic f) {
    final seats = f.seats > 0
        ? ' (${trafficBytes(f.perSeatBytes)} × ${f.seats} seat${f.seats == 1 ? '' : 's'}, shared by the team)'
        : '';
    final text = f.ownEdges
        ? 'Traffic through your own edges and relays is never counted or limited. Tunnels on them have no plan limits.'
        : '${trafficBytes(f.amountBytes ?? 0)} a month$seats, shared by tunnels and relayed connections, plus files '
              'uploaded through a console terminal. Direct connections and terminal typing are not counted. Past it, '
              'speed drops to ${speedText(f.throttleMbit)} until the next billing date; nothing is cut off or billed '
              'extra. Until then relays run at up to ${speedText(f.relayMbit)}, edges at full speed.';
    unawaited(
      showSheet<void>(
        context,
        builder: (context) {
          final theme = Theme.of(context);
          return SingleChildScrollView(
            padding: const EdgeInsets.fromLTRB(Space.x4, 0, Space.x4, Space.x6),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.stretch,
              children: [
                Text('What counts', style: theme.textTheme.titleMedium),
                const SizedBox(height: Space.x2),
                Text(text, style: mutedStyle(theme)),
              ],
            ),
          );
        },
      ),
    );
  }

  /// console/components/usage/usage-page.tsx: the choices, then the chosen period.
  List<Widget> _traffic(UsageSummary data, Traffic? traffic) {
    final views = traffic?.views ?? const <String, TrafficView>{};
    final source = views.containsKey(_source) ? _source : 'all';
    final sources = data.noBilling
        ? const {
            'all': 'All nodes',
            'managed': 'Global nodes',
            'self_hosted': 'Own nodes',
          }
        : const {
            'all': 'Combined',
            'managed': 'Managed',
            'self_hosted': 'Self-hosted',
          };
    final view = views[source];
    return [
      const SectionHeader('Traffic'),
      Choices(
        names: {for (final p in data.periods) p: _periodNames[p] ?? p},
        selected: _switching ? _period! : data.period,
        onSelected: _choosePeriod,
      ),
      if (views.length > 1)
        Choices(
          names: sources,
          selected: source,
          onSelected: (s) => setState(() => _source = s),
        ),
      if (_switching) const LinearProgressIndicator(),
      if (traffic == null || view == null)
        _Missing(data.trafficError ?? '', _retry)
      else
        Opacity(
          opacity: _switching ? 0.6 : 1,
          child: Period(view, traffic, source: source, machine: widget.machine),
        ),
    ];
  }
}

/// A part that could not be read and was never shown: unknown, so no amount at all.
class _Missing extends StatelessWidget {
  const _Missing(this.message, this.onRetry);

  final String message;
  final VoidCallback onRetry;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    return Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: [
        inset(
          Text('Not available right now', style: theme.textTheme.titleMedium),
        ),
        inset(Text(message, style: mutedStyle(theme))),
        Align(
          alignment: Alignment.centerLeft,
          child: Padding(
            padding: const EdgeInsets.only(left: Space.x1),
            child: TextButton(onPressed: onRetry, child: const Text('Retry')),
          ),
        ),
      ],
    );
  }
}

/// "Couldn't update", over the numbers that stay.
class _StaleNote extends StatelessWidget {
  const _StaleNote({required this.at, required this.message});

  final DateTime? at;
  final String message;

  @override
  Widget build(BuildContext context) {
    final cs = Theme.of(context).colorScheme;
    final small = Theme.of(context).textTheme.bodySmall
        ?.copyWith(color: cs.onSurfaceVariant);
    final when = at;
    return Semantics(
      liveRegion: true,
      container: true,
      child: Padding(
        padding: const EdgeInsets.fromLTRB(Space.x4, Space.x2, Space.x4, 0),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            Text(
              when == null
                  ? 'Couldn’t update.'
                  : 'Couldn’t update. Numbers from '
                        '${relativeTime(when, DateTime.now())}.',
              style: small?.copyWith(color: cs.onSurface),
            ),
            Text(message, style: small),
          ],
        ),
      ),
    );
  }
}
