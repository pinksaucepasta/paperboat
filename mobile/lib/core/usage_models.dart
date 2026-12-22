import 'package:flutter/foundation.dart';

import 'models.dart';

/// `usage.get` (CONTRACT.md §1): the selected workspace's included traffic and this period's traffic, in bytes.
/// Either part is absent when this account may not see it (no error) or it could not be read (its error says why).
@immutable
class UsageSummary {
  const UsageSummary({
    this.workspace,
    this.at,
    this.included,
    this.includedError,
    this.traffic,
    this.trafficError,
  });

  factory UsageSummary.fromJson(Json j) => UsageSummary(
    workspace: asText(j['workspace']),
    at: DateTime.tryParse(asText(j['at']) ?? ''),
    included: j['included'] is Map
        ? IncludedTraffic.fromJson(asJson(j['included']))
        : null,
    includedError: asText(j['includedError']),
    traffic: j['traffic'] is Map
        ? Traffic.fromJson(asJson(j['traffic']))
        : null,
    trafficError: asText(j['trafficError']),
  );

  final String? workspace;
  final DateTime? at;
  final IncludedTraffic? included;
  final String? includedError;
  final Traffic? traffic;
  final String? trafficError;

  String? get error => includedError ?? trafficError;

  /// This reply after [before]: a part that could not be read now keeps the numbers it had, and its error says so.
  UsageSummary over(UsageSummary? before) => UsageSummary(
    workspace: workspace,
    at: error == null ? at : (before?.at ?? at),
    included: included ?? (includedError == null ? null : before?.included),
    includedError: includedError,
    traffic: traffic ?? (trafficError == null ? null : before?.traffic),
    trafficError: trafficError,
  );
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
    this.resetsAt,
  });

  factory IncludedTraffic.fromJson(Json j) => IncludedTraffic(
    usedBytes: asInt(j['usedBytes']),
    amountBytes: j['amountBytes'] is num ? asInt(j['amountBytes']) : null,
    ownEdges: j['ownEdges'] == true,
    throttled: j['throttled'] == true,
    throttleMbit: j['throttleMbit'] is num
        ? (j['throttleMbit'] as num).toDouble()
        : 0,
    resetsAt: DateTime.tryParse(asText(j['resetsAt']) ?? ''),
  );

  final int usedBytes;

  /// The included amount; null when the plan names none, and on the workspace's own edges.
  final int? amountBytes;
  final bool ownEdges;

  /// The amount is used up: speed is [throttleMbit] until [resetsAt]. Nothing is cut off.
  final bool throttled;
  final double throttleMbit;
  final DateTime? resetsAt;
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

@immutable
class MachineTraffic {
  const MachineTraffic(this.id, this.name, this.bytes);

  final String id;
  final String name;
  final int bytes;
}

@immutable
class Traffic {
  const Traffic({
    this.period = 'billing',
    this.totalBytes = 0,
    this.paths = const PathBytes(),
    this.hostedRelayBytes = 0,
    this.hostedEdgeBytes = 0,
    this.hourly = false,
    this.series = const [],
    this.machines = const [],
  });

  factory Traffic.fromJson(Json j) => Traffic(
    period: asText(j['period']) ?? 'billing',
    totalBytes: asInt(j['totalBytes']),
    paths: PathBytes.fromJson(j),
    hostedRelayBytes: asInt(j['hostedRelayBytes']),
    hostedEdgeBytes: asInt(j['hostedEdgeBytes']),
    hourly: j['hourly'] == true,
    series: [
      for (final p in asJsonList(j['series']))
        if (DateTime.tryParse(asText(p['start']) ?? '') case final start?)
          TrafficBucket(start, PathBytes.fromJson(p)),
    ],
    machines: [
      for (final m in asJsonList(j['machines']))
        MachineTraffic(
          asText(m['id']) ?? '',
          asText(m['name']) ?? '',
          asInt(m['bytes']),
        ),
    ],
  );

  /// `billing` (the window the included traffic counts), `month` or `30d`.
  final String period;
  final int totalBytes;
  final PathBytes paths;

  /// Through Paperboat's own relays and edges: what counts toward the included traffic.
  final int hostedRelayBytes, hostedEdgeBytes;

  /// The buckets are hours, not days (a window of at most 48 hours).
  final bool hourly;
  final List<TrafficBucket> series;

  /// The machines that used most, most first.
  final List<MachineTraffic> machines;
}
