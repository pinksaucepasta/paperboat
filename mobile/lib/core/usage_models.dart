import 'package:flutter/foundation.dart';

import 'models.dart';

/// `usage.get` (CONTRACT.md §1): the console's Usage page for one period, in bytes. Either part is absent when this
/// account may not see it (no error) or it could not be read (its error says why).
@immutable
class UsageSummary {
  const UsageSummary({
    this.workspace,
    this.at,
    this.period = '30d',
    this.periods = const [],
    this.included,
    this.includedError,
    this.split,
    this.splitFailed = false,
    this.traffic,
    this.trafficError,
    this.noBilling = false,
  });

  factory UsageSummary.fromJson(Json j) => UsageSummary(
    workspace: asText(j['workspace']),
    at: DateTime.tryParse(asText(j['at']) ?? ''),
    period: asText(j['period']) ?? '30d',
    periods: [
      if (j['periods'] case final List<Object?> names)
        ...names.whereType<String>(),
    ],
    included: j['included'] is Map
        ? IncludedTraffic.fromJson(asJson(j['included']))
        : null,
    includedError: asText(j['includedError']),
    split: j['split'] is Map ? PathBytes.fromJson(asJson(j['split'])) : null,
    splitFailed: j['splitFailed'] == true,
    traffic: j['traffic'] is Map
        ? Traffic.fromJson(asJson(j['traffic']))
        : null,
    trafficError: asText(j['trafficError']),
    noBilling: j['noBilling'] == true,
  );

  final String? workspace;
  final DateTime? at;

  /// The period these numbers are of, and the ones to choose from: `billing`, `month`, `24h`, `7d`, `30d`.
  final String period;
  final List<String> periods;
  final IncludedTraffic? included;
  final String? includedError;

  /// The included traffic by relay and edge ([splitFailed]: it could not be read).
  final PathBytes? split;
  final bool splitFailed;
  final Traffic? traffic;
  final String? trafficError;

  /// The server says it has no billing: a server of the owner's own, with no included traffic and no billing period.
  final bool noBilling;

  String? get error => includedError ?? trafficError;

  /// This reply after [before]: a part that could not be read now keeps the numbers it had, and its error says so.
  UsageSummary over(UsageSummary? before) {
    // A billing read that failed does not undo that the server said it has none.
    final none =
        noBilling || includedError != null && (before?.noBilling ?? false);
    final billingError = none ? null : includedError;
    // Another period's traffic is not this one's.
    final kept = trafficError != null && before?.period == period;
    return UsageSummary(
      workspace: workspace,
      at: billingError == null && trafficError == null
          ? at
          : (before?.at ?? at),
      period: period,
      periods: periods,
      included: included ?? (billingError == null ? null : before?.included),
      includedError: billingError,
      split: split ?? (splitFailed ? before?.split : null),
      splitFailed: splitFailed,
      traffic: traffic ?? (kept ? before!.traffic : null),
      trafficError: trafficError,
      noBilling: none,
    );
  }
}

/// The included traffic (through Paperboat's own relays and edges), as the console's card says it.
@immutable
class IncludedTraffic {
  const IncludedTraffic({
    required this.usedBytes,
    this.amountBytes,
    this.ownEdges = false,
    this.throttled = false,
    this.throttleMbit = 0,
    this.relayMbit = 0,
    this.resetsAt,
    this.seats = 0,
    this.perSeatBytes = 0,
    this.nearly = false,
    this.canBuy = false,
    this.granted = false,
  });

  factory IncludedTraffic.fromJson(Json j) => IncludedTraffic(
    usedBytes: asInt(j['usedBytes']),
    amountBytes: j['amountBytes'] is num ? asInt(j['amountBytes']) : null,
    ownEdges: j['ownEdges'] == true,
    throttled: j['throttled'] == true,
    throttleMbit: _mbit(j['throttleMbit']),
    relayMbit: _mbit(j['relayMbit']),
    resetsAt: DateTime.tryParse(asText(j['resetsAt']) ?? ''),
    seats: asInt(j['seats']),
    perSeatBytes: asInt(j['perSeatBytes']),
    nearly: j['nearly'] == true,
    canBuy: j['canBuy'] == true,
    granted: j['granted'] == true,
  );

  static double _mbit(Object? v) => v is num ? v.toDouble() : 0;

  final int usedBytes;

  /// The included amount; null on the workspace's own edges, which have no limit.
  final int? amountBytes;
  final bool ownEdges;

  /// The amount is used up: speed is [throttleMbit] until [resetsAt]. Nothing is cut off.
  final bool throttled;
  final double throttleMbit, relayMbit;
  final DateTime? resetsAt;

  /// A paid team's amount is [perSeatBytes] for each of its [seats]; zero otherwise.
  final int seats, perSeatBytes;

  /// Slowed or nearly: more is offered, to who may buy it ([canBuy]); [granted]: the plan was given by an operator.
  final bool nearly, canBuy, granted;
}

/// Traffic by path. [other] is what the paths leave of the total.
@immutable
class PathBytes {
  const PathBytes({
    this.direct = 0,
    this.relay = 0,
    this.edge = 0,
    this.other = 0,
  });

  factory PathBytes.fromJson(Json j) => PathBytes(
    direct: asInt(j['directBytes']),
    relay: asInt(j['relayBytes']),
    edge: asInt(j['edgeBytes']),
    other: asInt(j['otherBytes']),
  );

  final int direct, relay, edge, other;

  int get total => direct + relay + edge + other;
}

@immutable
class TrafficBucket {
  const TrafficBucket(this.start, this.paths);

  final DateTime start;
  final PathBytes paths;
}

/// A row of the ranked table: a machine, or on a machine's page one of its resources ([kind]).
@immutable
class UsageRow {
  const UsageRow(
    this.id,
    this.name, {
    this.kind = '',
    this.up = 0,
    this.down = 0,
    this.paths = const PathBytes(),
  });

  factory UsageRow.fromJson(Json j) => UsageRow(
    asText(j['id']) ?? '',
    asText(j['name']) ?? '',
    kind: asText(j['kind']) ?? '',
    up: asInt(j['upBytes']),
    down: asInt(j['downBytes']),
    paths: PathBytes.fromJson(j),
  );

  /// Empty for traffic on no machine.
  final String id;
  final String name;
  final String kind;
  final int up, down;
  final PathBytes paths;

  int get total => up + down;
}

/// The period's traffic over all relays and edges, or one kind of them.
@immutable
class TrafficView {
  const TrafficView({
    this.totalBytes = 0,
    this.sentBytes = 0,
    this.receivedBytes = 0,
    this.paths = const PathBytes(),
    this.series = const [],
    this.rows = const [],
  });

  factory TrafficView.fromJson(Json j) => TrafficView(
    totalBytes: asInt(j['totalBytes']),
    sentBytes: asInt(j['sentBytes']),
    receivedBytes: asInt(j['receivedBytes']),
    paths: PathBytes.fromJson(j),
    series: [
      for (final p in asJsonList(j['series']))
        if (DateTime.tryParse(asText(p['start']) ?? '') case final start?)
          TrafficBucket(start, PathBytes.fromJson(p)),
    ],
    rows: [for (final r in asJsonList(j['rows'])) UsageRow.fromJson(r)],
  );

  final int totalBytes, sentBytes, receivedBytes;
  final PathBytes paths;
  final List<TrafficBucket> series;

  /// Most first.
  final List<UsageRow> rows;
}

@immutable
class Traffic {
  const Traffic({
    this.approximate = false,
    this.hourly = false,
    this.views = const {'all': TrafficView()},
  });

  factory Traffic.fromJson(Json j) => Traffic(
    approximate: j['approximate'] == true,
    hourly: j['hourly'] == true,
    views: {
      for (final view in asJson(j['views']).entries)
        view.key: TrafficView.fromJson(asJson(view.value)),
    },
  );

  /// Direct traffic is only partly measured.
  final bool approximate;

  /// The chart's buckets are hours, not days (a window of at most 48 hours).
  final bool hourly;

  /// By whose relays and edges carried it: `all`, and `managed` and `self_hosted` when they can be chosen.
  final Map<String, TrafficView> views;
}
