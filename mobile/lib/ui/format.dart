import '../core/models.dart';

/// "just now", "5 min ago", "3 h ago", "2 d ago".
String relativeTime(DateTime when, DateTime now) {
  final d = now.difference(when);
  if (d.inMinutes < 1) return 'just now';
  if (d.inMinutes < 60) return '${d.inMinutes} min ago';
  if (d.inHours < 24) return '${d.inHours} h ago';
  if (d.inDays < 30) return '${d.inDays} d ago';
  return '${d.inDays ~/ 30} mo ago';
}

/// The console's status words (components/machine-status.tsx).
String machineStatus(Machine m, DateTime now) {
  if (m.state == 'revoked') return 'Revoked';
  if (m.state == 'pending') return 'Pending approval';
  if (m.online) return 'Connected';
  final seen = m.lastSeenAt;
  return seen == null ? 'Offline' : 'Last seen ${relativeTime(seen, now)}';
}

String platformName(String platform) => switch (platform.toLowerCase()) {
  'darwin' || 'macos' => 'macOS',
  'linux' => 'Linux',
  'windows' => 'Windows',
  'freebsd' => 'FreeBSD',
  _ => platform,
};

/// "1.2 MB"; empty when the size is unknown.
String formatBytes(int bytes) {
  if (bytes < 0) return '';
  const units = ['B', 'KB', 'MB', 'GB', 'TB'];
  var value = bytes.toDouble();
  var unit = 0;
  while (value >= 1024 && unit < units.length - 1) {
    value /= 1024;
    unit++;
  }
  return unit == 0
      ? '$bytes B'
      : '${value.toStringAsFixed(value < 10 ? 1 : 0)} ${units[unit]}';
}
