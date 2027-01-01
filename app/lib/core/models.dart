import 'package:flutter/foundation.dart';

import 'files_models.dart';

/// The types of CONTRACT.md §1. Values arrive from the platform channel as loosely typed maps.
typedef Json = Map<String, Object?>;

Json asJson(Object? value) =>
    value is Map ? Json.from(value) : <String, Object?>{};

List<Json> asJsonList(Object? value) =>
    value is List ? [for (final e in value) asJson(e)] : const <Json>[];

int asInt(Object? value, [int fallback = 0]) =>
    value is num ? value.toInt() : fallback;

String? asText(Object? value) =>
    value is String && value.isNotEmpty ? value : null;

List<String> asTags(Object? value) => [
  for (final t in value is List ? value : const [])
    if (t is String && t.isNotEmpty) t,
];

T _named<T extends Enum>(List<T> values, Object? name, T fallback) {
  for (final v in values) {
    if (v.name == name) return v;
  }
  return fallback;
}

@immutable
class Account {
  const Account({required this.id, required this.email, this.displayName = ''});

  factory Account.fromJson(Json j) => Account(
    id: asText(j['id']) ?? '',
    email: asText(j['email']) ?? '',
    displayName: asText(j['displayName']) ?? '',
  );

  final String id;
  final String email;
  final String displayName;
}

/// Why a machine cannot do something, from `terminalBlocked` / `filesBlocked` (CONTRACT.md).
enum Blocked {
  none,

  /// The machine is not connected.
  offline,

  /// The access rules do not allow it; an owner or admin changes them in the console.
  notAllowed,

  /// Paperboat on the machine does not offer it: install or update Paperboat there.
  starting;

  static Blocked parse(Object? value) => switch (value) {
    'offline' => offline,
    'not_allowed' => notAllowed,
    'starting' => starting,
    _ => none,
  };
}

/// One row of a machine's Services tab, as the console lists it (`services.list`), or one device of a published network.
@immutable
class PublishedService {
  const PublishedService({
    this.id = '',
    this.name = '',
    this.kind = 'host',
    this.host = '',
    this.target = '',
    this.ports = '',
    this.portsChecking = false,
    this.address,
    this.localAddress,
    this.noAccess = false,
    this.everyMachine = false,
    this.hostCount = 0,
    this.devices = const [],
    this.mac = '',
    this.wakeState = '',
    this.wakeError = '',
    this.command = '',
  });

  factory PublishedService.fromJson(Json j) => PublishedService(
    id: asText(j['id']) ?? '',
    name: asText(j['name']) ?? '',
    kind: asText(j['kind']) ?? 'host',
    host: asText(j['host']) ?? '',
    target: asText(j['target']) ?? '',
    ports: asText(j['ports']) ?? '',
    portsChecking: j['portsChecking'] == true,
    address: asText(j['address']),
    localAddress: asText(j['localAddress']),
    noAccess: j['noAccess'] == true,
    everyMachine: j['everyMachine'] == true,
    hostCount: asInt(j['hostCount']),
    devices: [
      for (final d in asJsonList(j['devices'])) PublishedService.fromJson(d),
    ],
    mac: asText(j['mac']) ?? '',
    wakeState: asText(j['wakeState']) ?? '',
    wakeError: asText(j['wakeError']) ?? '',
    command: asText(j['command']) ?? '',
  );

  /// '' for a device of a published network.
  final String id;
  final String name;

  /// `port` (an app), `host_port` (an app on another device), `host` (a device), `subnet` (a network) or `exit` (the machine as an exit node).
  final String kind;

  /// Its name under the domain shown, `<service>.<machine>.<domain>`.
  final String host;

  /// Its own address on the machine's network, a DNS name or a range: information only.
  final String target;

  /// "22,80,8000-8100", '' until known.
  final String ports;
  final bool portsChecking;

  /// The app IP, 100.127.x.y (an app's with its port): works in every app while the VPN is on.
  final String? address;

  /// The computer IP, 127.100.x.y: the same on a computer running pb.
  final String? localAddress;
  final bool noAccess, everyMachine;

  /// A network's devices that have an address.
  final int hostCount;
  final List<PublishedService> devices;

  /// A device's network card, '' until the publishing machine has seen it on, and what became of the last Wake-on-LAN:
  /// `waiting`, `on`, `no_answer`, `not_sent`, or '' when nothing was asked lately.
  final String mac, wakeState, wakeError;

  /// What a computer runs to browse through the machine (`exit`).
  final String command;

  String get label => name.isEmpty ? target : name;

  /// Tells a row from the others across reads.
  String get key => id.isEmpty ? 'device:$target' : id;

  /// The console's Type (service-types.tsx).
  String get type => switch (kind) {
    'port' || 'host_port' => 'App',
    'host' => 'Device',
    'subnet' => 'Network',
    _ => 'Exit node',
  };

  bool get wakeable => kind == 'host' && id.isNotEmpty;

  /// A tunnel can share it: an app or a device this account reaches, on one machine.
  bool get canTunnel =>
      id.isNotEmpty &&
      (kind == 'port' || kind == 'host_port' || kind == 'host') &&
      !everyMachine &&
      !noAccess;

  /// Its name opens in a browser: an app or a device, not one of a network's (their names are for ssh).
  bool get opensInBrowser =>
      id.isNotEmpty &&
      (kind == 'port' || kind == 'host_port' || kind == 'host') &&
      !everyMachine &&
      host.isNotEmpty;
}

/// What only a phone has: a signed-in Paperboat app, which receives files and hosts nothing.
@immutable
class PhoneInfo {
  const PhoneInfo({this.own = false, this.model = '', this.osVersion = ''});

  factory PhoneInfo.fromJson(Json j) => PhoneInfo(
    own: j['own'] == true,
    model: asText(j['model']) ?? '',
    osVersion: asText(j['osVersion']) ?? '',
  );

  /// The phone in hand.
  final bool own;
  final String model;
  final String osVersion;
}

@immutable
class Machine {
  const Machine({
    required this.id,
    required this.alias,
    this.online = false,
    this.state = 'online',
    this.platform = '',
    this.deviceType = '',
    this.deviceTypeDetected = '',
    this.deviceTypeOverride,
    this.canManage = false,
    bool canMaintain = false,
    this.address,
    this.localAddress,
    this.dnsName,
    this.lastSeenAt,
    this.canTerminal = false,
    this.canReceiveFiles = false,
    this.canReceiveLater = false,
    this.canShare = false,
    this.terminalBlocked = Blocked.none,
    this.filesBlocked = Blocked.none,
    this.ownerAccount = '',
    this.teamOwned = false,
    this.architecture,
    this.version,
    this.workspaceRoot,
    this.enrolledAt,
    this.tags = const [],
    this.phone,
  }) : canMaintain = canMaintain || canManage;

  factory Machine.fromJson(Json j) => Machine(
    id: asText(j['id']) ?? '',
    alias: asText(j['alias']) ?? '',
    online: j['online'] == true,
    state: asText(j['state']) ?? 'online',
    platform: asText(j['platform']) ?? '',
    deviceType: asText(j['deviceType']) ?? '',
    deviceTypeDetected: asText(j['deviceTypeDetected']) ?? '',
    deviceTypeOverride: asText(j['deviceTypeOverride']),
    canManage: j['canManage'] == true,
    canMaintain: j['canMaintain'] == true,
    address: asText(j['address']),
    localAddress: asText(j['localAddress']),
    dnsName: asText(j['dnsName']),
    lastSeenAt: DateTime.tryParse(asText(j['lastSeenAt']) ?? ''),
    canTerminal: j['canTerminal'] == true,
    canReceiveFiles: j['canReceiveFiles'] == true,
    canReceiveLater: j['canReceiveLater'] == true,
    canShare: j['canShare'] == true,
    terminalBlocked: Blocked.parse(j['terminalBlocked']),
    filesBlocked: Blocked.parse(j['filesBlocked']),
    ownerAccount: asText(j['ownerAccount']) ?? '',
    teamOwned: j['teamOwned'] == true,
    architecture: asText(j['architecture']),
    version: asText(j['version']),
    workspaceRoot: asText(j['workspaceRoot']),
    enrolledAt: DateTime.tryParse(asText(j['enrolledAt']) ?? ''),
    tags: asTags(j['tags']),
    phone: j['phone'] is Map ? PhoneInfo.fromJson(asJson(j['phone'])) : null,
  );

  /// Set on a phone, and only there.
  final PhoneInfo? phone;

  final String id;
  final String alias;
  final bool online;

  /// "online", "offline", "pending", "disconnected", "revoked"
  final String state;
  final String platform;

  /// The machine's icon id (`device_types.dart`): the person's choice when there is one, else what the machine
  /// reported; '' when neither is known.
  final String deviceType;

  /// What the machine reported, '' when unknown.
  final String deviceTypeDetected;

  /// The person's choice; null is Automatic (the detected type).
  final String? deviceTypeOverride;

  /// The person manages the machine: the server decides.
  final bool canManage;

  /// The person may change its name and icon: who manages it, or looks after it for their team.
  final bool canMaintain;

  /// 100.127.x.y
  final String? address;

  /// 127.100.x.y
  final String? localAddress;
  final String? dnsName;
  final DateTime? lastSeenAt;
  final bool canTerminal;
  final bool canReceiveFiles;

  /// It takes files now and can serve them under a link.
  final bool canShare;

  /// It is offline, and files can wait for it.
  final bool canReceiveLater;
  final Blocked terminalBlocked;
  final Blocked filesBlocked;

  /// The account that owns it, '' when the core did not say (a team-owned machine has none).
  final String ownerAccount;

  /// A team owns it: the workspace's team.
  final bool teamOwned;

  // What the console's machine page also shows; null until the core sends it.
  final String? architecture;

  /// The Paperboat version running on the machine.
  final String? version;
  final String? workspaceRoot;
  final DateTime? enrolledAt;
  final List<String> tags;

  /// "Shared with you", as the console decides (console/lib/api.ts machineOwner): not owned by a team and
  /// owned by another account than the signed-in one ([accountId]). The person's own machine shared into a
  /// team is their own, in Personal and in the team alike.
  bool sharedWithYou(String? accountId) =>
      !teamOwned &&
      ownerAccount.isNotEmpty &&
      accountId != null &&
      accountId.isNotEmpty &&
      ownerAccount != accountId;

  /// A terminal can be opened now.
  bool get terminalReady => online && canTerminal;

  /// Files can be sent now.
  bool get filesReady => online && canReceiveFiles;

  /// What stops a terminal, or [Blocked.none] when it can open.
  Blocked get terminalWhy => _why(canTerminal, terminalBlocked);

  /// What stops files, or [Blocked.none] when they can be sent.
  Blocked get filesWhy => _why(canReceiveFiles, filesBlocked);

  // An offline machine is first of all offline, whatever else the core says about it.
  Blocked _why(bool can, Blocked reason) {
    if (!online) return Blocked.offline;
    if (can) return Blocked.none;
    return reason == Blocked.none ? Blocked.starting : reason;
  }
}

@immutable
class MachineList {
  const MachineList(
    this.machines, {
    this.localDomain,
    this.refusedDomain,
    this.workspace,
  });

  factory MachineList.fromJson(Json j) => MachineList(
    [for (final m in asJsonList(j['machines'])) Machine.fromJson(m)],
    localDomain: asText(j['localDomain']),
    refusedDomain: asText(j['refusedDomain']),
    workspace: asText(j['workspace']),
  );

  final List<Machine> machines;
  final String? localDomain;

  /// A domain the chosen server uses that this phone does not take from it.
  final String? refusedDomain;

  /// The id of the workspace these machines belong to; a reply for another one than the app shows is stale.
  final String? workspace;
}

@immutable
class TerminalSession {
  const TerminalSession({
    required this.id,
    required this.name,
    this.named = false,
    this.createdAt,
  });

  factory TerminalSession.fromJson(Json j) => TerminalSession(
    id: asText(j['id']) ?? '',
    name: asText(j['name']) ?? '',
    named: j['named'] == true,
    createdAt: DateTime.tryParse(asText(j['createdAt']) ?? ''),
  );

  final String id;
  final String name;

  /// A person chose [name].
  final bool named;
  final DateTime? createdAt;
}

/// One terminal in the console's Terminals list (`terminals.list`): open or closed, on any machine.
@immutable
class TerminalRow {
  const TerminalRow({
    required this.id,
    required this.name,
    this.named = false,
    required this.machineId,
    this.machine = '',
    this.state = '',
    this.folder = '',
    this.title,
    this.running,
    this.status,
    this.lastActiveAt,
    this.shared = false,
  });

  factory TerminalRow.fromJson(Json j) => TerminalRow(
    id: asText(j['id']) ?? '',
    name: asText(j['name']) ?? '',
    named: j['named'] == true,
    machineId: asText(j['machineId']) ?? '',
    machine: asText(j['machine']) ?? '',
    state: asText(j['state']) ?? '',
    folder: asText(j['folder']) ?? '',
    title: asText(j['title']),
    running: asText(j['running']),
    status: ProgramStatus.fromJson(j['status']),
    lastActiveAt: DateTime.tryParse(asText(j['lastActiveAt']) ?? ''),
    shared: j['shared'] == true,
  );

  /// The row with what its machine says about it: the server knows only that it runs.
  TerminalRow describe(TerminalDetails d) => TerminalRow(
    id: id,
    name: name,
    named: named,
    machineId: machineId,
    machine: machine,
    state: switch (d.attached) {
      null => state,
      0 => 'detached',
      _ => 'attached',
    },
    folder: d.folder.isEmpty ? folder : d.folder,
    title: d.title.isEmpty ? null : d.title,
    running: d.running.isEmpty ? null : d.running,
    status: d.status,
    lastActiveAt: lastActiveAt,
    shared: shared,
  );

  final String id;
  final String name;

  /// A person chose [name].
  final bool named;
  final String machineId;

  /// The machine's name.
  final String machine;
  final String state;
  final String folder;
  final String? title;

  /// The program in the foreground, when the machine says.
  final String? running;

  /// What its program says about its work; null when it says nothing.
  final ProgramStatus? status;
  final DateTime? lastActiveAt;

  /// Someone else's terminal, shared with this account.
  final bool shared;

  /// What it is called on screen (terminalLabel).
  String get label => terminalLabel(
    name,
    named: named,
    shows: TerminalDetails(
      title: title ?? '',
      folder: folder,
      running: running ?? '',
    ),
  );

  /// What is running, when [label] does not say it already: the program's own title, or the program.
  String? get activity => [title, running].nonNulls
      .where((said) => said.isNotEmpty && !label.startsWith(said))
      .firstOrNull;
}

/// What a terminal is called on screen, as in the console (console/lib/terminal/details.ts terminalLabel): the name a
/// person gave it, else the title its program set, else the program and its folder, else the name it was given.
String terminalLabel(
  String name, {
  required bool named,
  TerminalDetails? shows,
}) {
  if (named || shows == null) return name;
  if (shows.title.isNotEmpty) return shows.title;
  if (shows.running.isEmpty) return name;
  final folder = shows.folder
      .split(RegExp(r'[/\\]'))
      .lastWhere((part) => part.isNotEmpty, orElse: () => shows.folder);
  return folder.isEmpty ? shows.running : '${shows.running} · $folder';
}

/// What a terminal's program says about its own work, in the console's words (console/lib/terminal/details.ts).
enum ProgramState {
  working('Working'),
  needsYou('Needs you'),
  done('Done'),
  failed('Failed');

  const ProgramState(this.word);
  final String word;
}

@immutable
class ProgramStatus {
  const ProgramStatus(this.state, [this.message = '']);

  static ProgramStatus? fromJson(Object? j) {
    if (j is! Map) return null;
    final state = switch (j['state']) {
      'working' => ProgramState.working,
      'needs_you' => ProgramState.needsYou,
      'done' => ProgramState.done,
      'failed' => ProgramState.failed,
      _ => null,
    };
    return state == null
        ? null
        : ProgramStatus(state, asText(j['message']) ?? '');
  }

  final ProgramState state;

  /// The program's own words, or ''.
  final String message;
}

/// What a terminal shows, as its machine says over the encrypted stream (`terminals.details`).
@immutable
class TerminalDetails {
  const TerminalDetails({
    this.title = '',
    this.folder = '',
    this.running = '',
    this.status,
    this.attached,
  });

  factory TerminalDetails.fromJson(Json j) => TerminalDetails(
    title: asText(j['title']) ?? '',
    folder: asText(j['folder']) ?? '',
    running: asText(j['running']) ?? '',
    status: ProgramStatus.fromJson(j['status']),
    attached: j['attached'] is num ? asInt(j['attached']) : null,
  );

  final String title;
  final String folder;
  final String running;
  final ProgramStatus? status;

  /// How many are attached; null when this account may not know.
  final int? attached;
}

/// A tunnel to a machine; [url] is https, the host:port of a TCP or UDP one, or empty when there is nothing to open.
@immutable
class TunnelLink {
  const TunnelLink({
    required this.id,
    required this.name,
    required this.url,
    this.target = '',
    this.files = false,
    this.state = '',
    this.status = '',
    this.machineId = '',
    this.access = '',
    this.endsAt,
    this.pausedByPlan = false,
  });

  factory TunnelLink.fromJson(Json j) => TunnelLink(
    id: asText(j['id']) ?? '',
    name: asText(j['name']) ?? '',
    url: asText(j['url']) ?? '',
    target: asText(j['target']) ?? '',
    files: j['files'] == true,
    state: asText(j['state']) ?? '',
    status: asText(j['status']) ?? '',
    machineId: asText(j['machineId']) ?? '',
    access: asText(j['access']) ?? '',
    endsAt: DateTime.tryParse(asText(j['endsAt']) ?? ''),
    pausedByPlan: j['pausedByPlan'] == true,
  );

  final String id;

  /// Empty for one that never got a name: its address stands for it.
  final String name;
  final String url;

  /// What it leads to on the machine, e.g. "localhost:3000".
  final String target;

  /// It shares files or folders of the machine, instead of leading to an app.
  final bool files;

  /// active, paused, ended or deleted.
  final String state;

  /// The server's summary code (e.g. healthy, connecting).
  final String status;
  final String machineId;

  /// Who can open it: me, people, anyone, anyoneAddress or team.
  final String access;

  /// When it ends by itself; null when it lasts until it is deleted or stopped.
  final DateTime? endsAt;

  /// The Free plan's limit paused it, not a person.
  final bool pausedByPlan;
}

/// One page of a list with the server's total. [next] is where the following page starts (an offset or a cursor, as the
/// list needs it), or null on the last page.
@immutable
class Paged<T> {
  const Paged(this.items, this.total, this.next, {this.workspace});

  final List<T> items;
  final int total;
  final String? next;

  /// The id of the workspace the page was read in; a page of another one than the app shows is stale.
  final String? workspace;
}

@immutable
class TerminalOpen {
  const TerminalOpen({
    required this.handle,
    required this.sessionId,
    required this.sessionName,
    this.named = false,
  });

  factory TerminalOpen.fromJson(Json j) => TerminalOpen(
    handle: asText(j['handle']) ?? '',
    sessionId: asText(j['sessionId']) ?? '',
    sessionName: asText(j['sessionName']) ?? '',
    named: j['named'] == true,
  );

  final String handle;
  final String sessionId;
  final String sessionName;

  /// A person chose [sessionName].
  final bool named;
}

@immutable
class LocalFile {
  const LocalFile({
    required this.uri,
    required this.name,
    this.size = -1,
    this.folder = false,
  });

  factory LocalFile.fromJson(Json j) => LocalFile(
    uri: asText(j['uri']) ?? '',
    name: asText(j['name']) ?? '',
    size: asInt(j['size'], -1),
    folder: j['folder'] == true,
  );

  Json toJson() => {
    'uri': uri,
    'name': name,
    'size': size,
    if (folder) 'folder': true,
  };

  final String uri;
  final String name;

  /// Bytes, or -1 when Android does not say, as for a folder.
  final int size;
  final bool folder;
}

/// "3 files", "1 folder", or "3 items" when there are both.
String countPicked(List<LocalFile> files) {
  final folders = files.where((f) => f.folder).length;
  final noun = folders == 0
      ? 'file'
      : folders == files.length
      ? 'folder'
      : 'item';
  return '${files.length} $noun${files.length == 1 ? '' : 's'}';
}

@immutable
class InboxFile {
  const InboxFile({
    required this.id,
    required this.name,
    this.size = -1,
    this.receivedAt,
    this.fromMachine,
    this.mime,
    this.folder,
    this.isFolder = false,
    this.items = 0,
  });

  factory InboxFile.fromJson(Json j) => InboxFile(
    id: asText(j['id']) ?? '',
    name: asText(j['name']) ?? '',
    size: asInt(j['size'], -1),
    receivedAt: DateTime.tryParse(asText(j['receivedAt']) ?? ''),
    fromMachine: asText(j['fromMachine']),
    mime: asText(j['mime']),
    folder: asText(j['folder']),
    isFolder: j['isFolder'] == true,
    items: asInt(j['items']),
  );

  final String id;
  final String name;
  final int size;
  final DateTime? receivedAt;
  final String? fromMachine;
  final String? mime;

  /// The folder on the phone the file was saved to; null while it is only in the app.
  final String? folder;

  /// A folder that was received, and how many files and folders it holds itself.
  final bool isFolder;
  final int items;
}

/// Received files that are still only in the app, why, and what one tap does about it: `folder` (choose one), `storage`
/// (allow access) or `retry`.
typedef Unsaved = ({int count, String message, String fix});

@immutable
class InboxList {
  const InboxList(
    this.files, {
    this.receiving = false,
    this.error,
    this.unsaved,
  });

  factory InboxList.fromJson(Json j) => InboxList(
    [for (final f in asJsonList(j['files'])) InboxFile.fromJson(f)],
    receiving: j['receiving'] == true,
    error: asText(j['error']),
    unsaved: switch (j['unsaved']) {
      final Map<Object?, Object?> u => (
        count: asInt(u['count'], 1),
        message: asText(u['message']) ?? '',
        fix: asText(u['fix']) ?? 'retry',
      ),
      _ => null,
    },
  );

  final List<InboxFile> files;
  final Unsaved? unsaved;
  final bool receiving;

  /// Why the last collection of files sent to this device failed (the path and a support reference); null when none.
  final String? error;
}

enum VpnPhase { off, starting, on, stopping, error }

@immutable
class VpnState {
  const VpnState(
    this.phase, {
    this.message,
    this.address,
    this.privateDns,
    this.exit,
  });

  factory VpnState.fromJson(Json j) => VpnState(
    _named(VpnPhase.values, j['state'], VpnPhase.off),
    message: asText(j['message']),
    address: asText(j['address']),
    privateDns: asText(j['privateDns']),
    exit: j['exit'] is Map ? ExitNode.fromJson(asJson(j['exit'])) : null,
  );

  static const off = VpnState(VpnPhase.off);

  final VpnPhase phase;
  final String? message;

  /// The VPN's own address, "100.127.0.1".
  final String? address;

  /// Android's Private DNS hostname while it is set to one: machine names cannot resolve then.
  final String? privateDns;

  /// The machine every app's internet traffic leaves through while the VPN is on; null for none.
  final ExitNode? exit;
}

@immutable
class ExitNode {
  const ExitNode({
    required this.id,
    required this.alias,
    this.state = '',
    this.online = false,
  });

  factory ExitNode.fromJson(Json j) => ExitNode(
    id: asText(j['id']) ?? '',
    alias: asText(j['alias']) ?? '',
    state: asText(j['state']) ?? '',
    online: j['online'] == true,
  );

  final String id;
  final String alias;

  /// The chosen one's: "active", "offline" or "not_allowed"; the last two block internet traffic.
  final String state;

  /// An offered one's.
  final bool online;

  bool get active => state == 'active';
}

/// The machines offered to the person as exit nodes, and the chosen one.
@immutable
class ExitNodes {
  const ExitNodes(this.machines, {this.selected});

  factory ExitNodes.fromJson(Json j) => ExitNodes(
    [for (final m in asJsonList(j['machines'])) ExitNode.fromJson(m)],
    selected: j['selected'] is Map
        ? ExitNode.fromJson(asJson(j['selected']))
        : null,
  );

  final List<ExitNode> machines;
  final ExitNode? selected;
}

@immutable
class CaInfo {
  const CaInfo({required this.fingerprint, this.installed});

  factory CaInfo.fromJson(Json j) => CaInfo(
    fingerprint: asText(j['fingerprint']) ?? '',
    installed: j['installed'] is bool ? j['installed'] as bool : null,
  );

  final String fingerprint;

  /// Null when Android cannot tell.
  final bool? installed;
}

@immutable
class AppInfo {
  const AppInfo({
    required this.version,
    this.build = 0,
    this.serverUrl = '',
    this.deviceName = '',
  });

  factory AppInfo.fromJson(Json j) => AppInfo(
    version: asText(j['version']) ?? '',
    build: asInt(j['build']),
    serverUrl: asText(j['serverUrl']) ?? '',
    deviceName: asText(j['deviceName']) ?? '',
  );

  final String version;
  final int build;
  final String serverUrl;
  final String deviceName;
}

/// What the About page shows besides [AppInfo]: the core's source revision and the privacy policy address from the
/// server's discovery answer. [privacyError] is why the address could not be loaded (it is then offered again).
@immutable
class AboutInfo {
  const AboutInfo({this.commit = '', this.privacyUrl = '', this.privacyError});

  factory AboutInfo.fromJson(Json j) => AboutInfo(
    commit: asText(j['commit']) ?? '',
    privacyUrl: asText(j['privacyUrl']) ?? '',
    privacyError: asText(j['privacyError']),
  );

  final String commit;
  final String privacyUrl;
  final String? privacyError;
}

/// What Android says about the permissions Paperboat depends on; null when Android cannot tell.
@immutable
class SystemPermissions {
  const SystemPermissions({this.notifications, this.batteryUnrestricted});

  factory SystemPermissions.fromJson(Json j) => SystemPermissions(
    notifications: j['notifications'] is bool
        ? j['notifications'] as bool
        : null,
    batteryUnrestricted: j['batteryUnrestricted'] is bool
        ? j['batteryUnrestricted'] as bool
        : null,
  );

  /// Notifications are allowed for the app (the VPN's status and file arrivals show).
  final bool? notifications;

  /// The app is exempt from battery optimisation, so Android does not stop its connection in the background.
  final bool? batteryUnrestricted;
}

/// The Android settings pages the app can open (`settings.open`).
enum SystemSettingsPage { app, notifications, battery, vpn, network }

/// The console's role names (console/lib/teams.ts `roleLabels`).
const roleLabels = {
  'owner': 'Owner',
  'admin': 'Admin',
  'billing': 'Billing admin',
  'auditor': 'Auditor',
  'member': 'Member',
};

/// A workspace the account can work in: its personal one or a team (`workspaces.list`).
@immutable
class Workspace {
  const Workspace({
    required this.id,
    required this.name,
    this.kind = 'personal',
    this.role = '',
    this.ssoRequired = false,
    this.ssoSignedIn = false,
  });

  factory Workspace.fromJson(Json j) => Workspace(
    id: asText(j['id']) ?? '',
    name: asText(j['name']) ?? '',
    kind: asText(j['kind']) ?? 'personal',
    role: asText(j['role']) ?? '',
    ssoRequired: j['ssoRequired'] == true,
    ssoSignedIn: j['ssoSignedIn'] == true,
  );

  final String id;
  final String name;

  /// "personal" or "team".
  final String kind;
  final String role;
  final bool ssoRequired;
  final bool ssoSignedIn;

  /// The team wants a company sign-in the account does not have, or whose time has run out.
  bool get needsSso => ssoRequired && !ssoSignedIn;

  /// What a row says under the name: "Needs company sign-in", or the role (a personal workspace says "Personal").
  String get detail => needsSso
      ? 'Needs company sign-in'
      : roleLabels[role] ?? (kind == 'personal' ? 'Personal' : '');
}

/// The result of `workspaces.list`.
@immutable
class WorkspaceList {
  const WorkspaceList(this.items, this.current);

  factory WorkspaceList.fromJson(Json j) => WorkspaceList([
    for (final w in asJsonList(j['items'])) Workspace.fromJson(w),
  ], asText(j['current']) ?? '');

  final List<Workspace> items;

  /// The id of the workspace in use.
  final String current;
}

/// The result of `core.init`.
/// Where this phone's error reports go, as the core decided.
enum ReportsTo { nobody, paperboat, server }

@immutable
class CoreState {
  const CoreState({
    required this.signedIn,
    this.account,
    required this.vpn,
    this.serverUrl = '',
    this.customServer = false,
    this.workspace,
    this.updateRequired = false,
    this.reportsAllowed = false,
    this.reportsToServer = false,
    this.notice,
  });

  factory CoreState.fromJson(Json j) => CoreState(
    signedIn: j['signedIn'] == true,
    account: j['account'] == null
        ? null
        : Account.fromJson(asJson(j['account'])),
    vpn: VpnState.fromJson(asJson(j['vpn'])),
    serverUrl: asText(j['serverUrl']) ?? '',
    customServer: j['customServer'] == true,
    workspace: j['workspace'] == null
        ? null
        : Workspace.fromJson(asJson(j['workspace'])),
    updateRequired: j['updateRequired'] == true,
    reportsAllowed: j['reportsAllowed'] == true,
    reportsToServer: j['reportsToServer'] == true,
    notice: asText(j['notice']),
  );

  final bool signedIn;
  final Account? account;
  final VpnState vpn;

  /// The workspace in use; null while signed out.
  final Workspace? workspace;

  /// The server this device signs in to; [customServer] when the user chose it instead of the build's.
  final String serverUrl;
  final bool customServer;

  /// The server no longer accepts this app version.
  final bool updateRequired;

  /// The core's decision: every account signed in on this device is on the build's own server, and at least one is.
  final bool reportsAllowed;

  /// The core's decision: the account in use is on a server of its own, which takes the error reports itself.
  final bool reportsToServer;

  ReportsTo get reportsTo => reportsAllowed
      ? ReportsTo.paperboat
      : reportsToServer
      ? ReportsTo.server
      : ReportsTo.nobody;

  /// What did not finish because Android stopped the app; said once.
  final String? notice;
}

/// An account signed in on this device (`accounts.list`); [current] is the one in use. Switching to another needs
/// no new sign-in.
@immutable
class SavedAccount {
  const SavedAccount({
    required this.id,
    required this.email,
    this.accountId = '',
    this.displayName = '',
    this.serverUrl = '',
    this.customServer = false,
    this.current = false,
  });

  factory SavedAccount.fromJson(Json j) => SavedAccount(
    id: asText(j['id']) ?? '',
    accountId: asText(j['accountId']) ?? '',
    email: asText(j['email']) ?? '',
    displayName: asText(j['displayName']) ?? '',
    serverUrl: asText(j['serverUrl']) ?? '',
    customServer: j['customServer'] == true,
    current: j['current'] == true,
  );

  /// Names the sign-in on this device; [accountId] is the account's own id.
  final String id;
  final String accountId;
  final String email;
  final String displayName;
  final String serverUrl;
  final bool customServer;
  final bool current;

  String get name => displayName.isEmpty ? email : displayName;
}

/// The result of `signIn.start`.
@immutable
class SignInStart {
  const SignInStart({
    required this.userCode,
    required this.verificationUri,
    required this.verificationUriComplete,
    this.expiresIn = 0,
  });

  factory SignInStart.fromJson(Json j) => SignInStart(
    userCode: asText(j['userCode']) ?? '',
    verificationUri: asText(j['verificationUri']) ?? '',
    verificationUriComplete: asText(j['verificationUriComplete']) ?? '',
    expiresIn: asInt(j['expiresIn']),
  );

  final String userCode;
  final String verificationUri;
  final String verificationUriComplete;
  final int expiresIn;
}

/// The carrier of a terminal or a send; the core says it, and every one is end-to-end encrypted.
enum ConnectionPath {
  direct('Direct'),
  relay('Via relay'),
  wss('Via relay (HTTPS)');

  const ConnectionPath(this.label);

  final String label;

  /// Null when the core did not say (or said something this app does not know), so nothing is shown.
  static ConnectionPath? parse(Object? name) =>
      ConnectionPath.values.where((p) => p.name == name).firstOrNull;
}

enum TerminalPhase { connecting, attached, reconnecting, closed, ended, failed }

enum TransferPhase { preparing, sending, waiting, done, failed, cancelled }

/// One file transfer to a machine or a phone, updated by `transfer` events.
@immutable
class Transfer {
  const Transfer({
    required this.id,
    this.machineId = '',
    this.phoneId,
    required this.name,
    this.sent = 0,
    this.size = -1,
    this.phase = TransferPhase.preparing,
    this.message,
    this.incoming = false,
    this.received = false,
    this.path,
    this.inboxId,
    this.share = false,
    this.link,
    this.linkMade = false,
  });

  factory Transfer.fromJson(Json j) => Transfer(
    id: asText(j['transferId']) ?? '',
    machineId: asText(j['machineId']) ?? '',
    phoneId: asText(j['appId']),
    name: asText(j['name']) ?? '',
    sent: asInt(j['sent']),
    size: asInt(j['size'], -1),
    phase: _named(TransferPhase.values, j['state'], TransferPhase.preparing),
    message: asText(j['message']),
    incoming: j['incoming'] == true,
    received: j['received'] == true,
    path: ConnectionPath.parse(j['path']),
    inboxId: asText(j['inboxId']),
    share: j['share'] == true,
    link: j['link'] == null ? null : ShareLink.fromJson(asJson(j['link'])),
    linkMade: j['linkMade'] == true,
  );

  final String id;
  final String machineId;

  /// The phone a send is for; [machineId] is empty then.
  final String? phoneId;
  final String name;
  final int sent;
  final int size;
  final TransferPhase phase;
  final String? message;

  /// Comes to this device, not from it.
  final bool incoming;

  /// A file collected in the background (shown as the Inbox's "Receiving"), not a download the person started.
  final bool received;

  /// How a send is travelling; set on `sending` and `done`.
  final ConnectionPath? path;

  /// On a finished download: the name the file got in this device's Inbox (not always the name it had on the machine).
  final String? inboxId;

  /// It ends in a link to the files: [link], once it is done.
  final bool share;
  final ShareLink? link;

  /// The link exists, but nobody can open it yet: Retry waits for it, and who can open it stays as it was chosen.
  final bool linkMade;

  /// 0..1 when the size is known, otherwise null (indeterminate).
  double? get progress =>
      size > 0 ? (sent / size).clamp(0.0, 1.0).toDouble() : null;

  bool get active =>
      phase == TransferPhase.preparing ||
      phase == TransferPhase.sending ||
      phase == TransferPhase.waiting;

  bool get canRetry =>
      phase == TransferPhase.failed || phase == TransferPhase.cancelled;
}

TerminalPhase parseTerminalPhase(Object? name) =>
    _named(TerminalPhase.values, name, TerminalPhase.connecting);
