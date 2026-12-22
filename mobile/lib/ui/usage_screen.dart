import 'dart:async';
import 'dart:math';

import 'package:material_ui/material_ui.dart';

import '../core/models.dart';
import '../core/usage_models.dart';
import '../state/app_models.dart';
import '../state/errors.dart';
import '../state/list_refresh.dart';
import '../theme/space.dart';
import '../widgets/shown.dart';
import '../widgets/skeleton.dart';
import '../widgets/states.dart';
import 'format.dart';
import 'machine_actions.dart';
import 'machine_row.dart';
import 'open_url.dart';

// Basic usage of the selected workspace, in the console's numbers, words and colours (console/components/usage/,
// console/components/usage-limits.tsx); everything else is one link away on the console's Usage page.

/// Bytes as the console writes them (console/lib/format.ts): steps of 1000, one decimal under 100.
String trafficBytes(int bytes) {
  const units = ['B', 'KB', 'MB', 'GB', 'TB', 'PB'];
  var value = bytes.toDouble();
  var unit = 0;
  while (value >= 1000 && unit < units.length - 1) {
    value /= 1000;
    unit++;
  }
  final digits = unit == 0 || value >= 100 ? 0 : 1;
  return '${value.toStringAsFixed(digits)} ${units[unit]}';
}

/// "8 GB", not "8.0 GB".
String amountText(int bytes) =>
    trafficBytes(bytes).replaceFirst(RegExp(r'\.0(?= )'), '');

/// "1.1 of 5 GB": the unit once when both share it.
String usedOfText(int used, int amount) {
  final [value, unit] = amountText(used).split(' ');
  final [total, totalUnit] = amountText(amount).split(' ');
  return '$value${unit == totalUnit ? '' : ' $unit'} of $total $totalUnit';
}

/// "512 kbit/s", "1 Mbit/s".
String speedText(double mbit) {
  if (mbit < 1) return '${(mbit * 1000).round()} kbit/s';
  return '${mbit == mbit.roundToDouble() ? mbit.round() : mbit} Mbit/s';
}

const _months = [
  'Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', //
  'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec',
];

/// "Jan 3", in the phone's time zone.
String dayText(DateTime when) {
  final t = when.toLocal();
  return '${_months[t.month - 1]} ${t.day}';
}

String _bucketText(DateTime start, bool hourly) {
  if (!hourly) return dayText(start);
  final h = start.toLocal().hour;
  return '${h % 12 == 0 ? 12 : h % 12} ${h < 12 ? 'AM' : 'PM'}';
}

/// The console's path colours (globals.css --path-*) and its warning, in sRGB.
extension UsageColors on ColorScheme {
  bool get _dark => brightness == Brightness.dark;
  Color get pathDirect => Color(_dark ? 0xFF2E64EA : 0xFF0B3FD8);
  Color get pathRelay => Color(_dark ? 0xFF6496F4 : 0xFF437BF3);
  Color get pathEdge => Color(_dark ? 0xFFA0C2FC : 0xFF80ADFF);
  Color get pathOther => onSurfaceVariant.withValues(alpha: 0.5);
  Color get usedUp => Color(_dark ? 0xFFF7AC4D : 0xFFE48E26);
}

typedef _Path = ({String label, Color color, int bytes});

/// The paths to name, "Other" only when there is some.
List<_Path> _paths(PathBytes p, ColorScheme cs) => [
  (label: 'Direct', color: cs.pathDirect, bytes: p.direct),
  (label: 'Relay', color: cs.pathRelay, bytes: p.relay),
  (label: 'Edge', color: cs.pathEdge, bytes: p.edge),
  if (p.other > 0) (label: 'Other', color: cs.pathOther, bytes: p.other),
];

/// Shows at once what was last read (this run's, else what the device kept), reads again behind it, and keeps it with
/// a note when that fails.
class UsageScreen extends StatefulWidget {
  const UsageScreen({super.key});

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

  @override
  void initState() {
    super.initState();
    _models = AppScope.read(context);
    _refresh = _models.lists..addListener(_moved);
    _data = _models.pages.read<UsageSummary>(_key)?.items.first;
    unawaited(_load());
    if (_data == null) unawaited(_showKept());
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
    bool gone() =>
        !mounted || generation != _generation || scope != _models.pages.scope;
    try {
      final reply = await _models.core.usage();
      if (gone() || _stale(reply)) return;
      final next = reply.over(_data);
      _models.pages.write<UsageSummary>(
        _key,
        Paged([next], 1, null),
        scope: scope,
      );
      setState(() {
        _data = next;
        _failed = null;
      });
    } catch (e) {
      // `conflict`: the workspace changed while loading; the switch builds this screen again.
      if (gone() || errorCode(e) == 'conflict') return;
      setState(() => _failed = errorText(e));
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

  Widget _console() => Center(
    child: TextButton.icon(
      onPressed: () {
        final workspace = _models.workspace.current?.id ?? _data?.workspace;
        unawaited(
          openConsole(
            context,
            workspace == null ? '/usage' : '/usage?workspace=$workspace',
          ),
        );
      },
      icon: const Icon(Icons.open_in_new, size: 18),
      label: const Text('Details in the console'),
    ),
  );

  @override
  Widget build(BuildContext context) {
    final data = _data;
    final failed = _failed;
    if (data == null && failed != null) {
      return Column(
        children: [
          Expanded(
            child: LoadError(what: 'usage', message: failed, onRetry: _retry),
          ),
          _console(),
          SizedBox(height: MediaQuery.paddingOf(context).bottom + Space.x2),
        ],
      );
    }
    return RefreshIndicator(
      onRefresh: _load,
      child: ListView(
        physics: const AlwaysScrollableScrollPhysics(),
        padding: const EdgeInsets.fromLTRB(
          Space.x3,
          Space.x1,
          Space.x3,
          Space.x1,
        ).add(Space.list(context, bottom: 0)),
        children: data == null ? _skeleton() : _cards(data, failed),
      ),
    );
  }

  List<Widget> _skeleton() => [
    Semantics(label: 'Loading usage'),
    for (final height in const [120.0, 140.0, 260.0]) ...[
      Skeleton(height: height),
      const SizedBox(height: Space.x2),
    ],
  ];

  List<Widget> _cards(UsageSummary data, String? failed) {
    final included = data.included;
    final traffic = data.traffic;
    // What is on screen is older than the last try.
    final stale =
        failed ??
        (included != null ? data.includedError : null) ??
        (traffic != null ? data.trafficError : null);
    final cards = [
      if (included != null)
        _IncludedCard(included: included, traffic: traffic)
      else if (data.includedError != null)
        _Missing('Included traffic', data.includedError!, _retry),
      if (traffic != null) ...[
        _TrafficCard(traffic),
        if (traffic.machines.isNotEmpty) _MachinesCard(traffic.machines),
      ] else if (data.trafficError != null)
        _Missing('Traffic', data.trafficError!, _retry),
      if (included == null && traffic == null && data.error == null)
        const Padding(
          padding: EdgeInsets.all(Space.x4),
          child: Text('Usage is not shown to you in this workspace.'),
        ),
    ];
    return [
      if (stale != null) _StaleNote(at: data.at, message: stale),
      for (final card in cards) ...[card, const SizedBox(height: Space.x2)],
      _console(),
    ];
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
        padding: const EdgeInsets.fromLTRB(Space.x3, 0, Space.x3, Space.x2),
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

/// One card: its title, what stands beside it, and what it says.
class _Section extends StatelessWidget {
  const _Section({required this.title, required this.children, this.trailing});

  final String title;
  final String? trailing;
  final List<Widget> children;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final muted = theme.colorScheme.onSurfaceVariant;
    return Card.filled(
      margin: EdgeInsets.zero,
      color: theme.colorScheme.surfaceContainerLow,
      clipBehavior: Clip.antiAlias,
      child: Padding(
        padding: const EdgeInsets.symmetric(vertical: Space.x3),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            Padding(
              padding: const EdgeInsets.symmetric(horizontal: Space.x4),
              child: Wrap(
                alignment: WrapAlignment.spaceBetween,
                spacing: Space.x3,
                children: [
                  Semantics(
                    header: true,
                    child: Text(
                      title,
                      style: theme.textTheme.titleSmall?.copyWith(color: muted),
                    ),
                  ),
                  if (trailing != null)
                    Text(
                      trailing!,
                      style: theme.textTheme.bodySmall?.copyWith(color: muted),
                    ),
                ],
              ),
            ),
            const SizedBox(height: Space.x1),
            ...children,
          ],
        ),
      ),
    );
  }
}

Widget _inset(Widget child) => Padding(
  padding: const EdgeInsets.symmetric(horizontal: Space.x4),
  child: child,
);

/// A part that could not be read and was never shown: unknown, so no amount at all.
class _Missing extends StatelessWidget {
  const _Missing(this.title, this.message, this.onRetry);

  final String title;
  final String message;
  final VoidCallback onRetry;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    return _Section(
      title: title,
      children: [
        _inset(
          Text('Not available right now', style: theme.textTheme.titleMedium),
        ),
        _inset(
          Text(
            message,
            style: theme.textTheme.bodySmall?.copyWith(
              color: theme.colorScheme.onSurfaceVariant,
            ),
          ),
        ),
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

class _IncludedCard extends StatelessWidget {
  const _IncludedCard({required this.included, required this.traffic});

  final IncludedTraffic included;
  final Traffic? traffic;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final cs = theme.colorScheme;
    final muted = theme.textTheme.bodyMedium?.copyWith(
      color: cs.onSurfaceVariant,
    );
    final figure = theme.textTheme.headlineSmall?.copyWith(
      fontWeight: FontWeight.w600,
    );
    final amount = included.amountBytes;
    final until = included.resetsAt;
    if (included.ownEdges || amount == null) {
      return _Section(
        title: 'Included traffic',
        children: [
          _inset(
            Text(
              included.ownEdges
                  ? 'Unlimited'
                  : '${trafficBytes(included.usedBytes)} used',
              style: figure,
            ),
          ),
          _inset(
            Text(
              included.ownEdges ? 'On your own edges: no limit.' : 'No limit',
              style: muted,
            ),
          ),
        ],
      );
    }
    final used = usedOfText(included.usedBytes, amount);
    final share = amount > 0 ? min(1.0, included.usedBytes / amount) : 1.0;
    final relay = traffic?.hostedRelayBytes ?? 0;
    final edge = traffic?.hostedEdgeBytes ?? 0;
    final split = [
      (label: 'Relay', color: cs.pathRelay, bytes: relay),
      (label: 'Edge', color: cs.pathEdge, bytes: edge),
    ];
    return _Section(
      title: 'Included traffic',
      trailing: included.throttled || until == null
          ? null
          : 'Resets ${dayText(until)}',
      children: [
        _inset(
          included.throttled
              ? Text(
                  'Slowed to ${speedText(included.throttleMbit)}'
                  '${until == null ? '' : ' until ${dayText(until)}'}',
                  style: theme.textTheme.titleLarge?.copyWith(
                    fontWeight: FontWeight.w600,
                  ),
                )
              : Wrap(
                  alignment: WrapAlignment.spaceBetween,
                  crossAxisAlignment: WrapCrossAlignment.end,
                  spacing: Space.x3,
                  children: [
                    Text.rich(
                      TextSpan(
                        text: amountText(max(0, amount - included.usedBytes)),
                        style: figure,
                        children: [TextSpan(text: ' left', style: muted)],
                      ),
                    ),
                    Text(used, style: muted),
                  ],
                ),
        ),
        const SizedBox(height: Space.x2),
        _inset(
          Semantics(
            label: 'Included traffic used',
            value: used,
            child: _Meter(
              share: share,
              split: split,
              fallback: included.throttled ? cs.usedUp : cs.primary,
            ),
          ),
        ),
        const SizedBox(height: Space.x2),
        if (included.throttled)
          _inset(Text('$used used. Nothing is cut off.', style: muted)),
        if (traffic != null) _inset(_Legend(split)),
      ],
    );
  }
}

/// The used part of the included traffic; by relay and edge when that is known.
class _Meter extends StatelessWidget {
  const _Meter({
    required this.share,
    required this.split,
    required this.fallback,
  });

  final double share;
  final List<_Path> split;
  final Color fallback;

  @override
  Widget build(BuildContext context) {
    final hosted = split.fold(0, (sum, p) => sum + p.bytes);
    return ClipRRect(
      borderRadius: BorderRadius.circular(4),
      child: ColoredBox(
        color: Theme.of(context).colorScheme.onSurface.withValues(alpha: 0.1),
        child: SizedBox(
          height: 8,
          child: LayoutBuilder(
            builder: (context, box) => Row(
              crossAxisAlignment: CrossAxisAlignment.stretch,
              children: [
                if (hosted > 0)
                  for (final p in split)
                    Container(
                      width: box.maxWidth * share * p.bytes / hosted,
                      color: p.color,
                    )
                else
                  Container(width: box.maxWidth * share, color: fallback),
              ],
            ),
          ),
        ),
      ),
    );
  }
}

/// A path's colour square, name and amount.
class _PathLabel extends StatelessWidget {
  const _PathLabel(this.path, {this.spread = false});

  final _Path path;

  /// The amount at the far end, for names one under the other.
  final bool spread;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final small = theme.textTheme.bodySmall?.copyWith(
      color: theme.colorScheme.onSurfaceVariant,
    );
    final amount = Text(
      trafficBytes(path.bytes),
      style: small?.copyWith(color: theme.colorScheme.onSurface),
    );
    return MergeSemantics(
      child: Row(
        mainAxisSize: spread ? MainAxisSize.max : MainAxisSize.min,
        children: [
          Container(
            width: 8,
            height: 8,
            decoration: BoxDecoration(
              color: path.color,
              borderRadius: BorderRadius.circular(2),
            ),
          ),
          const SizedBox(width: 6),
          Text(path.label, style: small),
          if (spread) const Spacer() else const SizedBox(width: 6),
          amount,
        ],
      ),
    );
  }
}

class _Legend extends StatelessWidget {
  const _Legend(this.paths);

  final List<_Path> paths;

  @override
  Widget build(BuildContext context) => Wrap(
    spacing: Space.x4,
    runSpacing: Space.x1,
    children: [for (final p in paths) _PathLabel(p)],
  );
}

/// The period's total by path, and when it flowed.
class _TrafficCard extends StatelessWidget {
  const _TrafficCard(this.traffic);

  final Traffic traffic;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final muted = theme.textTheme.bodyMedium?.copyWith(
      color: theme.colorScheme.onSurfaceVariant,
    );
    final title = switch (traffic.period) {
      'month' => 'This month',
      '30d' => 'Last 30 days',
      _ => 'This billing period',
    };
    if (traffic.totalBytes == 0) {
      return _Section(
        title: title,
        children: [_inset(Text('No traffic in this period.', style: muted))],
      );
    }
    final total = Text(
      trafficBytes(traffic.totalBytes),
      style: theme.textTheme.headlineSmall?.copyWith(
        fontWeight: FontWeight.w600,
      ),
    );
    final paths = _paths(traffic.paths, theme.colorScheme);
    final chart = _Chart(traffic);
    // Large text does not fit a column beside the chart.
    final stacked =
        MediaQuery.textScalerOf(context).scale(14) > 14 * 1.3 ||
        MediaQuery.sizeOf(context).width < 340;
    return _Section(
      title: title,
      children: [
        _inset(
          stacked
              ? Column(
                  crossAxisAlignment: CrossAxisAlignment.stretch,
                  children: [
                    total,
                    _Legend(paths),
                    const SizedBox(height: Space.x2),
                    chart,
                  ],
                )
              : Row(
                  crossAxisAlignment: CrossAxisAlignment.end,
                  children: [
                    SizedBox(
                      width: 128,
                      child: Column(
                        crossAxisAlignment: CrossAxisAlignment.start,
                        children: [
                          total,
                          for (final p in paths) _PathLabel(p, spread: true),
                        ],
                      ),
                    ),
                    const SizedBox(width: Space.x4),
                    Expanded(child: chart),
                  ],
                ),
        ),
      ],
    );
  }
}

/// Traffic per day (or hour) as bars stacked by path, and the first and last date.
class _Chart extends StatelessWidget {
  const _Chart(this.traffic);

  final Traffic traffic;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final cs = theme.colorScheme;
    final small = theme.textTheme.labelSmall?.copyWith(
      color: cs.onSurfaceVariant,
    );
    final series = traffic.series;
    if (series.isEmpty) return const SizedBox.shrink();
    final hourly = traffic.hourly;
    String at(TrafficBucket b) => _bucketText(b.start, hourly);
    final most = series.reduce((a, b) => b.paths.total > a.paths.total ? b : a);
    return Semantics(
      container: true,
      label:
          'Traffic per ${hourly ? 'hour' : 'day'}, ${at(series.first)} to '
          '${at(series.last)}. Most on ${at(most)}: '
          '${trafficBytes(most.paths.total)}.',
      excludeSemantics: true,
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          SizedBox(
            height: 64,
            child: CustomPaint(
              painter: _Bars(
                [
                  for (final b in series)
                    [for (final p in _paths(b.paths, cs)) (p.color, p.bytes)],
                ],
                most.paths.total,
                cs.outlineVariant,
              ),
            ),
          ),
          const SizedBox(height: Space.x1),
          Row(
            mainAxisAlignment: MainAxisAlignment.spaceBetween,
            children: [
              Text(at(series.first), style: small),
              if (series.length > 1) Text(at(series.last), style: small),
            ],
          ),
        ],
      ),
    );
  }
}

class _Bars extends CustomPainter {
  _Bars(this.bars, this.peak, this.baseline);

  /// Per bucket, its parts from the bottom up.
  final List<List<(Color, int)>> bars;
  final int peak;
  final Color baseline;

  @override
  void paint(Canvas canvas, Size size) {
    final slot = size.width / bars.length;
    final width = min(24.0, slot - 2 * min(1.5, slot * 0.1));
    final paint = Paint();
    for (var i = 0; i < bars.length; i++) {
      final total = bars[i].fold(0, (sum, p) => sum + p.$2);
      if (total == 0 || peak == 0) continue;
      final height = max(2.0, size.height * total / peak);
      final left = i * slot + (slot - width) / 2;
      canvas.save();
      canvas.clipRRect(
        RRect.fromRectAndCorners(
          Rect.fromLTWH(left, size.height - height, width, height),
          topLeft: const Radius.circular(3),
          topRight: const Radius.circular(3),
        ),
      );
      var bottom = size.height;
      for (final (color, bytes) in bars[i]) {
        if (bytes == 0) continue;
        final part = height * bytes / total;
        // A hairline between paths, as the console's.
        canvas.drawRect(
          Rect.fromLTWH(left, bottom - part, width, max(0.5, part - 1)),
          paint..color = color,
        );
        bottom -= part;
      }
      canvas.restore();
    }
    canvas.drawRect(
      Rect.fromLTWH(0, size.height, size.width, 1),
      paint..color = baseline,
    );
  }

  @override
  bool shouldRepaint(_Bars old) => old.bars != bars || old.baseline != baseline;
}

/// The machines that used most; one in the machine list shows its state there and opens its page.
class _MachinesCard extends StatelessWidget {
  const _MachinesCard(this.machines);

  final List<MachineTraffic> machines;

  @override
  Widget build(BuildContext context) {
    final models = AppScope.read(context);
    final theme = Theme.of(context);
    final cs = theme.colorScheme;
    return ListenableBuilder(
      listenable: models.machines,
      builder: (context, _) => _Section(
        title: 'Top machines',
        children: [
          for (final used in machines)
            _row(context, used, models.machines.byId(used.id), theme, cs),
        ],
      ),
    );
  }

  Widget _row(
    BuildContext context,
    MachineTraffic used,
    Machine? machine,
    ThemeData theme,
    ColorScheme cs,
  ) => MergeSemantics(
    child: InkWell(
      onTap: machine == null ? null : () => openMachine(context, machine),
      child: ConstrainedBox(
        constraints: const BoxConstraints(minHeight: 48),
        child: Padding(
          padding: const EdgeInsets.symmetric(
            horizontal: Space.x4,
            vertical: Space.x1,
          ),
          child: Row(
            children: [
              Expanded(
                child: machine != null
                    ? MachineName(machine)
                    : Text(
                        used.name,
                        maxLines: 1,
                        overflow: TextOverflow.ellipsis,
                        style: theme.textTheme.titleMedium,
                      ),
              ),
              const SizedBox(width: Space.x3),
              Text(
                trafficBytes(used.bytes),
                style: theme.textTheme.bodyMedium?.copyWith(
                  color: cs.onSurfaceVariant,
                ),
              ),
            ],
          ),
        ),
      ),
    ),
  );
}
