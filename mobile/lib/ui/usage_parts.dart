import 'dart:async';
import 'dart:math';

import 'package:material_ui/material_ui.dart';

import '../core/usage_models.dart';
import '../state/app_models.dart';
import '../theme/space.dart';
import '../widgets/section_header.dart';
import '../widgets/tap_row.dart';
import 'machine_row.dart';
import 'usage_screen.dart';

/// The Usage page's numbers as text, and what draws them: bars, rows and the chart.

/// Bytes as the console writes them (packages/ui/lib/format.ts): steps of 1000, one decimal under 100.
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

/// What a resource is (console usage-page.tsx kindLabels).
const _kindNames = {
  'machine': 'Machine',
  'terminal_session': 'Terminal',
  'tunnel': 'Tunnel',
  'file_transfer': 'Files',
  'terminal': 'Terminal',
  'exec': 'Commands',
  'ssh': 'SSH',
  'file': 'Files',
  'private_tcp': 'Private access',
  'private_udp': 'Private access',
  'inspector': 'Request inspector',
  'config_compare': 'Config sync',
};

typedef PathPart = ({String label, Color color, int bytes});

/// The paths to name: "Other" only when there is some.
List<PathPart> _paths(PathBytes p, ColorScheme cs) => [
  (label: 'Direct', color: cs.pathDirect, bytes: p.direct),
  (label: 'Relay', color: cs.pathRelay, bytes: p.relay),
  (label: 'Edge', color: cs.pathEdge, bytes: p.edge),
  if (p.other > 0) (label: 'Other', color: cs.pathOther, bytes: p.other),
];

Widget inset(Widget child) => Padding(
  padding: const EdgeInsets.symmetric(horizontal: Space.x4),
  child: child,
);

TextStyle? figureStyle(ThemeData theme) =>
    theme.textTheme.headlineSmall?.copyWith(fontWeight: FontWeight.w600);

TextStyle? mutedStyle(ThemeData theme) => theme.textTheme.bodyMedium?.copyWith(
  color: theme.colorScheme.onSurfaceVariant,
);

/// A value that never breaks in two: it gets smaller instead, when the line is too short for it.
class OneLine extends StatelessWidget {
  const OneLine(this.text, this.style, {super.key});

  final String text;
  final TextStyle? style;

  @override
  Widget build(BuildContext context) => FittedBox(
    fit: BoxFit.scaleDown,
    alignment: Alignment.centerLeft,
    child: Text(text, maxLines: 1, softWrap: false, style: style),
  );
}

/// A row of choices, one chosen: as the chips of the app's Tunnels list.
class Choices extends StatelessWidget {
  const Choices({
    super.key,
    required this.names,
    required this.selected,
    required this.onSelected,
  });

  final Map<String, String> names;
  final String selected;
  final void Function(String value) onSelected;

  @override
  Widget build(BuildContext context) => Padding(
    padding: const EdgeInsets.symmetric(
      horizontal: Space.x4,
      vertical: Space.x1,
    ),
    child: Wrap(
      spacing: Space.x2,
      children: [
        for (final MapEntry(key: value, value: name) in names.entries)
          ChoiceChip(
            // A name longer than the screen at large text gets smaller, never cut off.
            label: FittedBox(fit: BoxFit.scaleDown, child: Text(name)),
            selected: value == selected,
            onSelected: (_) {
              if (value != selected) onSelected(value);
            },
          ),
      ],
    ),
  );
}

/// A bar filled to [share], in [parts] by their amounts, else in [fallback].
class Meter extends StatelessWidget {
  const Meter({
    super.key,
    required this.share,
    required this.parts,
    required this.fallback,
    this.height = 8,
  });

  final double share;
  final List<PathPart> parts;
  final Color fallback;
  final double height;

  @override
  Widget build(BuildContext context) {
    final sum = parts.fold(0, (sum, p) => sum + p.bytes);
    return ClipRRect(
      borderRadius: BorderRadius.circular(height / 2),
      child: ColoredBox(
        color: Theme.of(context).colorScheme.onSurface.withValues(alpha: 0.1),
        child: SizedBox(
          height: height,
          child: LayoutBuilder(
            builder: (context, box) => Row(
              crossAxisAlignment: CrossAxisAlignment.stretch,
              children: [
                if (sum > 0)
                  for (final p in parts)
                    Container(
                      width: box.maxWidth * share * p.bytes / sum,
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

Widget _dot(Color color) => Container(
  width: 8,
  height: 8,
  decoration: BoxDecoration(
    color: color,
    borderRadius: BorderRadius.circular(2),
  ),
);

/// The included traffic's two kinds with their colours and amounts.
class Legend extends StatelessWidget {
  const Legend(this.parts, {super.key});

  final List<PathPart> parts;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final small = theme.textTheme.bodySmall?.copyWith(
      color: theme.colorScheme.onSurfaceVariant,
    );
    return Wrap(
      spacing: Space.x4,
      runSpacing: Space.x1,
      children: [
        for (final p in parts)
          MergeSemantics(
            child: Row(
              mainAxisSize: MainAxisSize.min,
              children: [
                _dot(p.color),
                const SizedBox(width: 6),
                Text(p.label, style: small),
                const SizedBox(width: Space.x1),
                Text(
                  trafficBytes(p.bytes),
                  style: small?.copyWith(color: theme.colorScheme.onSurface),
                ),
              ],
            ),
          ),
      ],
    );
  }
}

/// One path: name, amount and share. The amount goes under the name when both do not fit.
class _PathRow extends StatelessWidget {
  const _PathRow(this.path, this.total);

  final PathPart path;
  final int total;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final text = theme.textTheme.bodyLarge;
    return Padding(
      padding: const EdgeInsets.symmetric(
        horizontal: Space.x4,
        vertical: Space.x1,
      ),
      child: MergeSemantics(
        child: Wrap(
          alignment: WrapAlignment.spaceBetween,
          crossAxisAlignment: WrapCrossAlignment.center,
          spacing: Space.x3,
          children: [
            Row(
              mainAxisSize: MainAxisSize.min,
              children: [
                _dot(path.color),
                const SizedBox(width: Space.x3),
                Text(path.label, style: text),
              ],
            ),
            FittedBox(
              fit: BoxFit.scaleDown,
              child: Row(
                mainAxisSize: MainAxisSize.min,
                children: [
                  Text(trafficBytes(path.bytes), style: text),
                  if (total > 0)
                    SizedBox(
                      width: MediaQuery.textScalerOf(context).scale(48),
                      child: Text(
                        '${(path.bytes * 100 / total).round()}%',
                        textAlign: TextAlign.end,
                        maxLines: 1,
                        softWrap: false,
                        style: mutedStyle(theme),
                      ),
                    ),
                ],
              ),
            ),
          ],
        ),
      ),
    );
  }
}

/// The chosen period: total, sent and received, the paths, the chart and the ranked table.
class Period extends StatelessWidget {
  const Period(
    this.view,
    this.traffic, {
    super.key,
    required this.source,
    required this.machine,
  });

  final TrafficView view;
  final Traffic traffic;
  final String source;
  final String? machine;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final muted = mutedStyle(theme);
    final total = view.totalBytes;
    // Direct traffic uses no relay or edge, so it counts only for all of them.
    final named = _paths(
      view.paths,
      theme.colorScheme,
    ).where((p) => source == 'all' || p.label != 'Direct');
    return Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: [
        const SizedBox(height: Space.x2),
        inset(
          MergeSemantics(
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Text(
                  'Total',
                  style: theme.textTheme.bodySmall?.copyWith(
                    color: theme.colorScheme.onSurfaceVariant,
                  ),
                ),
                OneLine(trafficBytes(total), figureStyle(theme)),
              ],
            ),
          ),
        ),
        inset(
          Wrap(
            spacing: Space.x4,
            children: [
              Text('Sent ${trafficBytes(view.sentBytes)}', style: muted),
              Text(
                'Received ${trafficBytes(view.receivedBytes)}',
                style: muted,
              ),
            ],
          ),
        ),
        const SizedBox(height: Space.x2),
        for (final p in named) _PathRow(p, total),
        const SizedBox(height: Space.x2),
        inset(
          total == 0
              ? Text('No traffic in this period.', style: muted)
              : _Chart(view.series, traffic.hourly),
        ),
        if (view.rows.isNotEmpty) _Table(view.rows, machine: machine),
        if (traffic.approximate) ...[
          const SizedBox(height: Space.x4),
          inset(Text('Direct totals are approximate.', style: muted)),
        ],
      ],
    );
  }
}

/// Traffic per day (or hour) as bars stacked by path, the peak's amount and the first and last date. A touched bar reads
/// out its own.
class _Chart extends StatefulWidget {
  const _Chart(this.series, this.hourly);

  final List<TrafficBucket> series;
  final bool hourly;

  @override
  State<_Chart> createState() => _ChartState();
}

class _ChartState extends State<_Chart> {
  /// The touched bar's start.
  DateTime? _at;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final cs = theme.colorScheme;
    final small = theme.textTheme.labelSmall?.copyWith(
      color: cs.onSurfaceVariant,
    );
    final series = widget.series;
    if (series.isEmpty) return const SizedBox.shrink();
    String at(TrafficBucket b) => _bucketText(b.start, widget.hourly);
    final most = series.reduce((a, b) => b.paths.total > a.paths.total ? b : a);
    final touched = series.indexWhere((b) => b.start == _at);
    final readout = touched < 0 ? null : series[touched];
    final said = readout == null
        ? null
        : [
            '${at(readout)}: ${trafficBytes(readout.paths.total)}',
            for (final p in _paths(readout.paths, cs))
              '${p.label} ${trafficBytes(p.bytes)}',
          ];
    return Semantics(
      container: true,
      liveRegion: said != null,
      label:
          'Traffic per ${widget.hourly ? 'hour' : 'day'}, ${at(series.first)} to '
          '${at(series.last)}. Most on ${at(most)}: '
          '${trafficBytes(most.paths.total)}.'
          '${said == null ? '' : ' ${said.join(', ')}.'}',
      excludeSemantics: true,
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          Wrap(
            spacing: Space.x3,
            children: [
              if (said == null)
                Text(trafficBytes(most.paths.total), style: small)
              else
                for (final line in said) Text(line, style: small),
            ],
          ),
          const SizedBox(height: Space.x1),
          LayoutBuilder(
            builder: (context, box) {
              DateTime under(Offset p) =>
                  series[(p.dx / box.maxWidth * series.length).floor().clamp(
                        0,
                        series.length - 1,
                      )]
                      .start;
              return GestureDetector(
                behavior: HitTestBehavior.opaque,
                onTapUp: (d) => setState(() {
                  final next = under(d.localPosition);
                  _at = next == _at ? null : next;
                }),
                onHorizontalDragUpdate: (d) =>
                    setState(() => _at = under(d.localPosition)),
                child: SizedBox(
                  height: 120,
                  child: CustomPaint(
                    painter: _Bars(
                      [
                        for (final b in series)
                          [
                            for (final p in _paths(b.paths, cs))
                              (p.color, p.bytes),
                          ],
                      ],
                      most.paths.total,
                      cs.outlineVariant,
                      touched,
                    ),
                  ),
                ),
              );
            },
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
  _Bars(this.bars, this.peak, this.baseline, this.touched);

  /// Per bucket, its parts from the bottom up.
  final List<List<(Color, int)>> bars;
  final int peak;
  final Color baseline;

  /// The bar read out, the others dimmed; -1 for none.
  final int touched;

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
          paint
            ..color = touched < 0 || touched == i
                ? color
                : color.withValues(alpha: color.a * 0.4),
        );
        bottom -= part;
      }
      canvas.restore();
    }
    // The peak's line and the baseline.
    for (final y in [0.0, size.height]) {
      canvas.drawRect(
        Rect.fromLTWH(0, y, size.width, 1),
        paint..color = baseline,
      );
    }
  }

  @override
  bool shouldRepaint(_Bars old) =>
      old.bars != bars || old.baseline != baseline || old.touched != touched;
}

/// The ranked table: machines on the workspace's page, resources on a machine's; the first ten until asked for all.
class _Table extends StatefulWidget {
  const _Table(this.rows, {required this.machine});

  final List<UsageRow> rows;
  final String? machine;

  @override
  State<_Table> createState() => _TableState();
}

class _TableState extends State<_Table> {
  static const _top = 10;
  var _all = false;

  @override
  Widget build(BuildContext context) {
    final models = AppScope.read(context);
    final rows = widget.rows;
    final perMachine = widget.machine == null;
    final noun = perMachine ? 'machines' : 'resources';
    return ListenableBuilder(
      listenable: models.machines,
      builder: (context, _) => Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          SectionHeader(
            rows.length > _top
                ? 'Top $noun'
                : 'By ${perMachine ? 'machine' : 'resource'}',
          ),
          for (final row in _all ? rows : rows.take(_top)) _row(context, row),
          if (rows.length > _top)
            Align(
              alignment: Alignment.centerLeft,
              child: Padding(
                padding: const EdgeInsets.only(left: Space.x1),
                child: TextButton(
                  onPressed: () => setState(() => _all = !_all),
                  child: Text(
                    _all ? 'Show top $_top' : 'Show all ${rows.length}',
                  ),
                ),
              ),
            ),
        ],
      ),
    );
  }

  Widget _row(BuildContext context, UsageRow row) {
    final theme = Theme.of(context);
    final cs = theme.colorScheme;
    final perMachine = widget.machine == null;
    final small = theme.textTheme.bodySmall?.copyWith(
      color: cs.onSurfaceVariant,
    );
    final machine = perMachine
        ? AppScope.read(context).machines.byId(row.id)
        : null;
    final name = row.name.isEmpty ? 'Not on a machine' : row.name;
    final paths = _paths(row.paths, cs);
    return TapRow(
      onTap: perMachine && row.id.isNotEmpty
          ? () => _open(context, row.id, machine?.alias ?? name)
          : null,
      child: Column(
        mainAxisSize: MainAxisSize.min,
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          Row(
            children: [
              Expanded(
                child: machine != null
                    ? MachineName(machine)
                    : Text(
                        name,
                        maxLines: 1,
                        overflow: TextOverflow.ellipsis,
                        style: theme.textTheme.titleMedium,
                      ),
              ),
              const SizedBox(width: Space.x3),
              Text(trafficBytes(row.total), style: theme.textTheme.bodyMedium),
            ],
          ),
          Wrap(
            spacing: Space.x4,
            children: [
              if (!perMachine)
                Text(_kindNames[row.kind] ?? 'Other', style: small),
              // The top's words: what others downloaded from the machine is what it sent.
              Text('Sent ${trafficBytes(row.down)}', style: small),
              Text('Received ${trafficBytes(row.up)}', style: small),
            ],
          ),
          const SizedBox(height: Space.x1),
          Meter(
            share: row.paths.total > 0 ? 1 : 0,
            parts: paths,
            fallback: cs.primary,
            height: 4,
          ),
        ],
      ),
    );
  }

  /// That machine's own usage, as the console's machine page has it.
  void _open(BuildContext context, String id, String name) => unawaited(
    Navigator.of(context).push(
      MaterialPageRoute<void>(
        builder: (_) => Scaffold(
          appBar: AppBar(title: Text(name)),
          body: UsageScreen(machine: id),
        ),
      ),
    ),
  );
}
