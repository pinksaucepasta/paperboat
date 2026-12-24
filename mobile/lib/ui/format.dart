import '../core/models.dart';

/// "1 terminal", "2 terminals": [noun] is the plural.
String countOf(int n, String noun) =>
    '$n ${n == 1 ? noun.substring(0, noun.length - 1) : noun}';

/// "2 files", or "Showing 3 of 12 files" when only some of them show.
String shownOf(int shown, int total, String noun) => shown == total
    ? countOf(total, noun)
    : 'Showing $shown of ${countOf(total, noun)}';

/// "just now", "5 minutes ago", "yesterday", "last month": the console's words (packages/ui/lib/format.ts).
String relativeTime(DateTime when, DateTime now) {
  final d = now.difference(when);
  return d.inMinutes < 1 ? 'just now' : _relative(-d.inSeconds);
}

const _steps = [
  ('year', 31536000),
  ('month', 2592000),
  ('week', 604800),
  ('day', 86400),
  ('hour', 3600),
  ('minute', 60),
];

/// [seconds] from now, at least a minute either way; negative is past.
String _relative(int seconds) {
  final (unit, size) = _steps.firstWhere((s) => seconds.abs() >= s.$2);
  final n = (seconds.abs() / size).round();
  final past = seconds < 0;
  if (n == 1 && unit == 'day') return past ? 'yesterday' : 'tomorrow';
  if (n == 1 && size > 86400) return '${past ? 'last' : 'next'} $unit';
  final count = '$n $unit${n == 1 ? '' : 's'}';
  return past ? '$count ago' : 'in $count';
}

/// "We expect to be back around 14:30." in the phone's zone, with the date when it is another day; null without an end
/// ahead. The words of shared/maintenance.
String? expectedBack(DateTime? end, DateTime now) {
  if (end == null || !end.isAfter(now)) return null;
  const months = [
    'January', 'February', 'March', 'April', 'May', 'June', //
    'July', 'August', 'September', 'October', 'November', 'December',
  ];
  final at = end.toLocal();
  final today = now.toLocal();
  String two(int n) => n.toString().padLeft(2, '0');
  final sameDay =
      at.year == today.year && at.month == today.month && at.day == today.day;
  final date = sameDay ? '' : ' on ${at.day} ${months[at.month - 1]}';
  return 'We expect to be back around ${two(at.hour)}:${two(at.minute)}$date.';
}

/// "in 5 minutes", "in 3 hours", "tomorrow"; "now" once [when] has passed.
String untilText(DateTime when, DateTime now) {
  final d = when.difference(now);
  return d.inMinutes < 1 ? 'now' : _relative(d.inSeconds);
}

/// "expires in 3 hours" and "expires in 2 days" soon; "expires 21 Dec 2026" from 30 days on, where a day count is unreadable.
String expiryText(DateTime when, DateTime now) {
  final days = when.difference(now).inDays;
  if (days < 1) return 'expires ${untilText(when, now)}';
  if (days < 30) return 'expires in $days ${days == 1 ? 'day' : 'days'}';
  const months = [
    'Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', //
    'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec',
  ];
  final local = when.toLocal();
  return 'expires ${local.day} ${months[local.month - 1]} ${local.year}';
}

/// The console's status words (components/machine-status.tsx).
String machineStatus(Machine m, DateTime now, {bool seen = true}) {
  if (m.state == 'revoked') return 'Revoked';
  if (m.state == 'pending') return 'Pending approval';
  if (m.online) return 'Connected';
  final at = m.lastSeenAt;
  return at == null || !seen ? 'Offline' : 'Last seen ${relativeTime(at, now)}';
}

/// What a person can do about a [Blocked] reason, in console words. [what] is "terminal" or "files". [workspace] is the
/// one in use: a team's machine is opened to members under Machine access, a personal one by its policy under Access.
({String title, String fix}) blockedText(
  Machine m,
  Blocked why, {
  required String what,
  Workspace? workspace,
}) {
  final act = what == 'files'
      ? 'send files to ${m.alias}'
      : 'open a terminal on ${m.alias}';
  if (why == Blocked.notAllowed && workspace?.kind == 'team') {
    return (
      title: '${workspace!.name} has not given you access to $act',
      fix:
          'An owner or admin of ${workspace.name} gives members access under '
          'Machine access on the Team page in the console.',
    );
  }
  if (why == Blocked.notAllowed && workspace?.kind == 'personal') {
    return (
      title: 'Your access rules do not let this phone $act',
      fix: 'You can change them in the console under Access, in the policy file.',
    );
  }
  return switch (why) {
    Blocked.offline => (
      title: '${m.alias} is offline',
      fix: 'Turn it on and connect it to the internet, then try again.',
    ),
    Blocked.notAllowed => (
      title: 'Access rules do not let this phone $act',
      fix: 'An owner or admin can change the access rules in the console.',
    ),
    Blocked.notSetUp || Blocked.none => (
      title:
          'Paperboat on ${m.alias} cannot '
          '${what == 'files' ? 'receive files' : 'open a terminal'} yet',
      fix: 'Install or update Paperboat on ${m.alias}.',
    ),
  };
}

/// The short word under a machine's name when [why] stops [what]; null when nothing does.
String? blockedWord(Blocked why) => switch (why) {
  Blocked.none || Blocked.offline => null,
  Blocked.notAllowed => 'Not allowed by access rules',
  Blocked.notSetUp => 'Paperboat needs an update',
};

/// The full URL for [host]: https once this device's certificate is installed, otherwise http.
/// Chrome sends .dev and .app names to https whatever is typed (HSTS preload); [forcedHttps] says so.
String browserUrl(String host, {required bool? certInstalled}) =>
    '${certInstalled == true ? 'https' : 'http'}://$host';

/// "port 80", "ports 22, 80, 8000-8100": [ports] as the server stores it.
String portsText(String ports) =>
    '${ports.contains(RegExp('[,-]')) ? 'ports' : 'port'} '
    '${ports.split(',').join(', ')}';

bool forcedHttps(String host) {
  final h = host.toLowerCase();
  return h.endsWith('.dev') || h.endsWith('.app');
}

String platformName(String platform) => switch (platform.toLowerCase()) {
  'darwin' || 'macos' => 'macOS',
  'linux' => 'Linux',
  'windows' => 'Windows',
  'freebsd' => 'FreeBSD',
  'android' => 'Android',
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
