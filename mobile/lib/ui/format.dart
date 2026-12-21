import 'package:material_ui/material_ui.dart' show IconData, Icons;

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

/// "in 5 min", "in 3 h", "in 2 d"; "now" once [when] has passed.
String untilText(DateTime when, DateTime now) {
  final d = when.difference(now);
  if (d.inMinutes < 1) return 'now';
  if (d.inMinutes < 60) return 'in ${d.inMinutes} min';
  if (d.inHours < 24) return 'in ${d.inHours} h';
  return 'in ${d.inDays} d';
}

/// "expires in 3 h" and "expires in 2 days" soon; "expires 21 Dec 2026" from 30 days on, where a day count is unreadable.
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
String machineStatus(Machine m, DateTime now) {
  if (m.state == 'revoked') return 'Revoked';
  if (m.state == 'pending') return 'Pending approval';
  if (m.online) return 'Connected';
  final seen = m.lastSeenAt;
  return seen == null ? 'Offline' : 'Last seen ${relativeTime(seen, now)}';
}

/// What a person can do about a [Blocked] reason, in console words. [what] is "terminal" or "files". [workspace] is the
/// one in use: a team's machine is opened to members under Machine access, a personal one by its policy under Access.
({String title, String fix}) blockedText(
  Machine m,
  Blocked why, {
  required String what,
  Workspace? workspace,
}) {
  final noun = what == 'files' ? 'receive files' : 'open a terminal';
  if (why == Blocked.notAllowed && workspace?.kind == 'team') {
    return (
      title:
          '${workspace!.name} has not given you access to $noun on ${m.alias}',
      fix:
          'An owner or admin of ${workspace.name} gives members access under '
          'Machine access on the Team page in the console.',
    );
  }
  if (why == Blocked.notAllowed && workspace?.kind == 'personal') {
    return (
      title: 'Your access rules do not let this device $noun on ${m.alias}',
      fix: 'You can change them in the console under Access, in the policy file.',
    );
  }
  return switch (why) {
    Blocked.offline => (
      title: '${m.alias} is offline',
      fix: 'Turn it on and connect it to the internet, then try again.',
    ),
    Blocked.notAllowed => (
      title: 'Access rules do not let this device $noun on ${m.alias}',
      fix: 'An owner or admin can change the access rules in the console.',
    ),
    Blocked.notSetUp || Blocked.none => (
      title: 'Paperboat on ${m.alias} cannot $noun yet',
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

/// The machine's operating system as an icon (Material has no brand marks: a robot for Android, an Apple-style laptop
/// for macOS, a Windows-style desktop, a server for Linux and the BSDs).
IconData platformIcon(String platform) => switch (platform.toLowerCase()) {
  'android' => Icons.android,
  'darwin' || 'macos' => Icons.laptop_mac,
  'windows' => Icons.desktop_windows,
  'linux' || 'freebsd' => Icons.dns_outlined,
  _ => Icons.computer_outlined,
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
