import 'dart:async';

import 'package:flutter/services.dart';
import 'package:paperboat/core/core.dart';
import 'package:paperboat/core/events.dart';
import 'package:paperboat/core/files_models.dart';
import 'package:paperboat/core/models.dart';
import 'package:paperboat/core/usage_models.dart';

PlatformException failure(String code, String message) =>
    PlatformException(code: code, message: message);

const ada = Account(id: 'a1', email: 'ada@example.test', displayName: 'Ada');

final nas = Machine(
  id: 'm1',
  alias: 'nas',
  online: true,
  platform: 'linux',
  deviceType: 'server',
  deviceTypeDetected: 'server',
  canManage: true,
  address: '100.127.0.5',
  localAddress: '127.100.0.5',
  dnsName: 'nas.example.test',
  canTerminal: true,
  canReceiveFiles: true,
  canShare: true,
  tags: const ['tag:home', 'tag:prod'],
);

final laptop = Machine(
  id: 'm2',
  alias: 'laptop',
  platform: 'darwin',
  deviceType: 'macos',
  deviceTypeDetected: 'laptop',
  deviceTypeOverride: 'macos',
  canManage: true,
  address: '100.127.0.6',
  dnsName: 'laptop.example.test',
  lastSeenAt: DateTime.now().subtract(const Duration(hours: 3)),
  canTerminal: true,
  canReceiveFiles: true,
  canReceiveLater: true,
  tags: const ['tag:home'],
);

/// Every detail filled in with values as long as the server's own.
final studio = Machine(
  id: 'machine_01234567-89ab-4def-8123-456789abcdef',
  alias: 'studio-workstation',
  online: true,
  platform: 'linux',
  deviceType: 'desktop',
  deviceTypeDetected: 'desktop',
  canManage: true,
  address: '100.127.0.8',
  localAddress: '127.100.0.8',
  dnsName: 'studio-workstation.machines.example.test',
  canTerminal: true,
  canReceiveFiles: true,
  canShare: true,
  architecture: 'arm64',
  version: '2026.12.21-4f9c2a1b7d3e6f8091a2b3c4d5e6f708192a3b4c',
  workspaceRoot: '/home/ada/projects/clients/northwind/website-redesign',
  enrolledAt: DateTime.now().subtract(const Duration(days: 40)),
);

const longCommit = '4f9c2a1b7d3e6f8091a2b3c4d5e6f708192a3b4c';

/// Online, but the access rules keep this device out of its terminal and files.
const desk = Machine(
  id: 'm3',
  alias: 'desk',
  online: true,
  platform: 'windows',
  deviceType: 'desktop',
  deviceTypeDetected: 'desktop',
  canManage: true,
  address: '100.127.0.7',
  dnsName: 'desk.example.test',
  terminalBlocked: Blocked.notAllowed,
  filesBlocked: Blocked.notAllowed,
  tags: ['tag:office'],
);

/// Online, with a Paperboat that is starting: files can wait for it.
const pi = Machine(
  id: 'm4',
  alias: 'pi',
  online: true,
  platform: 'linux',
  deviceType: 'raspberry-pi',
  deviceTypeDetected: 'raspberry-pi',
  canManage: true,
  address: '100.127.0.8',
  dnsName: 'pi.example.test',
  canTerminal: true,
  canReceiveLater: true,
  filesBlocked: Blocked.starting,
  tags: ['tag:home'],
);

const _mb = 1000000;

/// `usage.get` with the console's demo numbers: 6.7 of 8 GB left, 2.8 GB from Dec 4 to Dec 22. [selfHosted]: a server
/// without billing; [ownNodes]: the workspace's own relays carried some of it; [sparse]: one day and two machines;
/// [machine]: that machine's page.
UsageSummary usageFixture({
  bool usedUp = false,
  bool ownEdges = false,
  bool selfHosted = false,
  bool ownNodes = false,
  bool sparse = false,
  bool empty = false,
  bool canBuy = true,
  String? period,
  String? machine,
}) {
  const days = [3, 9, 5, 7, 4, 7, 10, 13, 20, 9, 11, 2, 7, 2, 10, 6, 8, 5, 5];
  // A row: what went direct, relayed and through an edge, in MB.
  UsageRow row(
    String id,
    String name,
    int direct, [
    int relay = 0,
    int edge = 0,
    String kind = '',
  ]) {
    final bytes = (direct + relay + edge) * _mb;
    return UsageRow(
      id,
      name,
      kind: kind,
      up: bytes * 2 ~/ 5,
      down: bytes - bytes * 2 ~/ 5,
      paths: PathBytes(
        direct: direct * _mb,
        relay: relay * _mb,
        edge: edge * _mb,
      ),
    );
  }

  // The rows add up to the page's totals.
  final rows = empty
      ? const <UsageRow>[]
      : machine != null && sparse
      ? [
          row('s1', 'work', 28, 3, 0, 'terminal'),
          row('x1', 'homelab-nightly-backups', 8, 1, 0, 'file'),
        ]
      : machine != null
      ? [
          row('t1', 'api', 0, 0, 819, 'tunnel'),
          row('s1', 'work', 297, 264, 0, 'terminal'),
          row('x1', 'homelab-nightly-backups', 120, 200, 0, 'file'),
        ]
      : sparse
      ? [row('m1', 'nas', 36, 4), row('m2', 'laptop', 2)]
      : [
          usedUp
              ? row('m1', 'nas', 417, 2900, 5200)
              : row('m1', 'nas', 417, 464, 819),
          row('m2', 'laptop', 660, 172),
          row('m3', 'desk', 177),
          row('m4', 'pi', 49, 14),
          row('gone', 'old-thinkpad', 14, 14),
        ];
  final paths = machine != null
      ? PathBytes(
          direct: rows.fold(0, (sum, r) => sum + r.paths.direct),
          relay: rows.fold(0, (sum, r) => sum + r.paths.relay),
          edge: rows.fold(0, (sum, r) => sum + r.paths.edge),
        )
      : empty
      ? const PathBytes()
      : sparse
      ? const PathBytes(direct: 38 * _mb, relay: 4 * _mb)
      : usedUp
      ? const PathBytes(direct: 1317 * _mb, relay: 3100 * _mb, edge: 5200 * _mb)
      : const PathBytes(direct: 1317 * _mb, relay: 664 * _mb, edge: 819 * _mb);
  final own = ownNodes ? (sparse ? 4 * _mb : 155 * _mb) : 0;
  final managed = PathBytes(relay: paths.relay - own, edge: paths.edge);
  final series = [
    if (sparse || empty)
      for (var i = 0; i < 31; i++)
        TrafficBucket(
          DateTime.utc(2026, 11, 27 + i, 12),
          i == 30 ? paths : const PathBytes(),
        )
    else
      // The days add up to the period's total, roughly.
      for (final (i, d) in days.indexed)
        TrafficBucket(
          DateTime.utc(2026, 12, 4 + i, 12),
          PathBytes(
            direct: paths.direct * d ~/ 143,
            relay: paths.relay * (i % 5) ~/ 36,
            edge: paths.edge * (d % 7) ~/ 59,
          ),
        ),
  ];
  TrafficView view(PathBytes p) => TrafficView(
    totalBytes: p.total,
    sentBytes: p.total * 3 ~/ 5,
    receivedBytes: p.total - p.total * 3 ~/ 5,
    paths: p,
    series: series,
    rows: rows,
  );
  final billed = !selfHosted;
  return UsageSummary(
    at: DateTime.now().subtract(const Duration(minutes: 5)),
    period: period ?? (billed ? 'billing' : '30d'),
    periods: [if (billed) 'billing', '24h', '7d', '30d'],
    noBilling: selfHosted,
    included: !billed || machine != null
        ? null
        : IncludedTraffic(
            // Own nodes' relays do not count toward the included traffic.
            usedBytes: empty
                ? 0
                : usedUp
                ? 8300 * _mb
                : 1328 * _mb,
            amountBytes: ownEdges ? null : 8000 * _mb,
            ownEdges: ownEdges,
            throttled: usedUp,
            throttleMbit: 1,
            relayMbit: 20,
            resetsAt: DateTime.utc(2027, 1, 3, 12),
            nearly: usedUp,
            canBuy: canBuy,
          ),
    split: !billed || machine != null || ownEdges
        ? null
        : PathBytes(relay: managed.relay, edge: managed.edge),
    traffic: Traffic(
      approximate: false,
      views: {
        'all': view(paths),
        if (billed || ownNodes) 'managed': view(managed),
        if (billed || ownNodes) 'self_hosted': view(PathBytes(relay: own)),
      },
    ),
  );
}

const personal = Workspace(
  id: 'w0',
  name: 'Personal',
  kind: 'personal',
  role: 'owner',
);
const acme = Workspace(id: 'w1', name: 'Acme', kind: 'team', role: 'admin');

/// A team that demands an SSO sign-in this device has not done.
const globex = Workspace(
  id: 'w2',
  name: 'Globex',
  kind: 'team',
  role: 'member',
  ssoRequired: true,
);

/// A [Core] for tests: every call is recorded in [calls] and answers from a field you can replace.
class FakeCore implements Core {
  final _events = StreamController<CoreEvent>.broadcast();
  final calls = <String>[];
  final inputs = <Uint8List>[];
  var _opened = 0;

  CoreState state = const CoreState(
    signedIn: true,
    account: ada,
    vpn: VpnState.off,
    reportsAllowed: true,
  );
  Future<MachineList> Function() onMachines = () async =>
      MachineList([nas, laptop]);
  Future<SignInStart> Function() onSignInStart = () async => const SignInStart(
    userCode: 'ABCD-EFGH',
    verificationUri: 'https://sign-in.example.test/device',
    verificationUriComplete: 'https://sign-in.example.test/device?code=ABCD',
    expiresIn: 600,
  );
  Future<Account> Function() onSignInWait = () async => ada;
  Future<List<TerminalSession>> Function(String machineId) onSessions = (
    _,
  ) async => const [];

  /// What the console's lists hold; the list calls filter and page them like the server does.
  var terminals = <TerminalRow>[];
  var tunnels = <TunnelLink>[];

  /// Overrides the workspace the lists name in their replies (a reply that crossed a switch).
  String? listStamp;

  /// Thrown by `terminal.open` and `files.send` while set.
  Object? openError;
  Object? sendError;

  /// Thrown by every list call while set.
  Object? listError;

  /// While set, terminal lists wait for it: a test holds a refresh open to see what shows meanwhile.
  Completer<void>? listGate;
  String consoleAddress = 'https://console.example.test';
  Future<List<LocalFile>> Function() onPick = () async => const [
    LocalFile(uri: 'content://a', name: 'photo.jpg', size: 2048),
  ];
  Future<InboxList> Function() onInbox = () async => const InboxList([]);
  Future<VpnState> Function() onVpnStart = () async =>
      const VpnState(VpnPhase.starting);

  /// What `signOut` answers (the message when the server could not be told); throw to fail it.
  Future<String?> Function() onSignOut = () async => null;

  /// The core's state after a sign-out (Kotlin reopens it): signed out, unless another account is saved.
  CoreState afterSignOut = const CoreState(signedIn: false, vpn: VpnState.off);

  /// The accounts signed in on this device, and the state each opens in when switched to ('' = a new sign-in).
  var savedAccounts = <SavedAccount>[];
  var accountStates = <String, CoreState>{};

  /// The last error reports choice the app gave the core.
  bool? errorReports;

  /// While set, `core.init` waits for it.
  Completer<void>? initGate;

  /// When set, `core.init` throws it once.
  Object? initError;

  void emit(CoreEvent event) {
    // The core is in the workspace its event names from then on, and stamps its replies with it.
    if (event is WorkspaceEvent) workspaceCurrent = event.id;
    _events.add(event);
  }

  @override
  Stream<CoreEvent> get events => _events.stream;

  @override
  Future<CoreState> init(String serverUrl) async {
    calls.add('init');
    await initGate?.future;
    final error = initError;
    if (error != null) {
      initError = null;
      throw error;
    }
    return state;
  }

  /// What server.set answers; throw to refuse the address.
  Future<CoreState> Function(String url) onSetServer = (url) async => CoreState(
    signedIn: false,
    vpn: VpnState.off,
    serverUrl: url,
    customServer: url.isNotEmpty,
  );

  @override
  Future<CoreState> setServer(String url) {
    calls.add('server.set $url');
    return onSetServer(url);
  }

  /// The phone in hand, which the server lists with the account's machines.
  Machine ownPhone = const Machine(
    id: 'machine_own',
    alias: 'Pixel 9',
    online: true,
    platform: 'android',
    deviceType: 'phone',
    deviceTypeDetected: 'phone',
    canManage: true,
    version: '1.0.0',
    phone: PhoneInfo(own: true, model: 'Google Pixel 9', osVersion: '16'),
  );

  @override
  Future<String> renameDevice(String name) async {
    calls.add('device.rename $name');
    final error = renameError;
    if (error != null) throw error;
    ownPhone = Machine(
      id: ownPhone.id,
      alias: name.trim(),
      online: true,
      platform: 'android',
      deviceType: 'phone',
      deviceTypeDetected: 'phone',
      canManage: true,
      phone: ownPhone.phone,
    );
    return name.trim();
  }

  /// The name given to the last sign-in (null: none typed).
  String? signInDeviceName;

  @override
  Future<SignInStart> signInStart({String? deviceName}) {
    calls.add('signIn.start');
    signInDeviceName = deviceName;
    return onSignInStart();
  }

  @override
  Future<Account> signInWait() {
    calls.add('signIn.wait');
    return onSignInWait();
  }

  @override
  Future<void> signInCancel() async => calls.add('signIn.cancel');

  @override
  Future<String?> signOut() async {
    calls.add('signOut');
    final message = await onSignOut();
    state = afterSignOut;
    return message;
  }

  @override
  Future<List<SavedAccount>> accounts() async {
    calls.add('accounts.list');
    return savedAccounts;
  }

  @override
  Future<CoreState> switchAccount(String id) async {
    calls.add('account.switch $id');
    final next = accountStates[id];
    if (next == null) {
      savedAccounts = [
        for (final a in savedAccounts)
          if (a.id != id) a,
      ];
      throw failure(
        'not_found',
        'This account is no longer signed in on this phone.',
      );
    }
    return state = next;
  }

  @override
  Future<void> setErrorReports(bool on) async {
    calls.add('reporting.set $on');
    errorReports = on;
  }

  @override
  Future<void> reportError({
    required String type,
    String? file,
    String? function,
    int? line,
    String? reference,
  }) async =>
      calls.add('reporting.event $type $file $function $line $reference');

  @override
  Future<void> setForeground(bool foreground) async =>
      calls.add('app.foreground $foreground');

  /// What the device kept of each list's first page from an earlier run.
  Paged<TerminalRow>? keptTerminalPage;
  Paged<TunnelLink>? keptTunnelPage;

  @override
  Future<Paged<TerminalRow>?> keptTerminals({
    String? machineId,
    bool closed = false,
  }) async => keptTerminalPage;

  @override
  Future<Paged<TunnelLink>?> keptTunnels({
    String? machineId,
    bool ended = false,
  }) async => keptTunnelPage;

  /// What the device kept of the machine list from an earlier run.
  MachineList? kept;

  /// Makes `machine.setDeviceType` fail, as the core does when the server refuses.
  Object? deviceTypeError;

  @override
  Future<void> wakeService(String serviceId) async =>
      calls.add('service.wake $serviceId');

  /// What the console's Services list holds, for every machine.
  List<PublishedService> services = const [];

  /// Thrown by `services.list` while set.
  Object? servicesError;

  @override
  Future<List<PublishedService>> servicesList(String machineId) async {
    calls.add('services.list $machineId');
    final error = servicesError;
    if (error != null) throw error;
    return services;
  }

  ExitNodes exits = const ExitNodes([]);

  @override
  Future<ExitNodes> exitNodes() async => exits;

  @override
  Future<VpnState> setExitNode(String machineId) async {
    calls.add('exit.set $machineId');
    final chosen = exits.machines.where((m) => m.id == machineId).firstOrNull;
    return VpnState(
      VpnPhase.on,
      exit: chosen == null
          ? null
          : ExitNode(id: chosen.id, alias: chosen.alias, state: 'active'),
    );
  }

  @override
  Future<void> setDeviceType(String machineId, String deviceType) async {
    calls.add('machine.setDeviceType $machineId $deviceType');
    final error = deviceTypeError;
    if (error != null) throw error;
  }

  /// Makes a rename (of a machine, or of this device) fail.
  Object? renameError;

  @override
  Future<String> renameMachine(
    String machineId,
    String name, {
    bool phone = false,
  }) async {
    calls.add('machine.rename $machineId $name${phone ? ' (phone)' : ''}');
    final error = renameError;
    if (error != null) throw error;
    return name;
  }

  /// What `usage.get` answers, and what the device kept of it from an earlier run.
  UsageSummary usageSummary = const UsageSummary();

  /// Answers by the period and machine asked for, in place of [usageSummary].
  UsageSummary Function(String? period, String? machine)? onUsage;
  Object? usageError;
  UsageSummary? keptUsageSummary;

  @override
  Future<UsageSummary> usage({String? period, String? machine}) async {
    calls.add(['usage.get', ?period, ?machine].join(' '));
    final error = usageError;
    if (error != null) throw error;
    return onUsage?.call(period, machine) ?? usageSummary;
  }

  @override
  Future<UsageSummary?> keptUsage() async => keptUsageSummary;

  @override
  Future<MachineList?> cachedMachines() async => kept;

  @override
  Future<void> forgetCached() async {
    calls.add('cached.forget');
    kept = null;
  }

  @override
  Future<MachineList> machines() async {
    calls.add('machines.list');
    // Like the core, the reply names the workspace it was asked in, even when it arrives after a switch.
    final workspace = workspaceCurrent;
    final list = await onMachines();
    // As the server: the phone is in the personal list, online machines come first, then by name.
    final rows = [...list.machines, if (workspace == personal.id) ownPhone];
    rows.sort((a, b) {
      if (a.online != b.online) return a.online ? -1 : 1;
      return a.alias.toLowerCase().compareTo(b.alias.toLowerCase());
    });
    return MachineList(
      rows,
      localDomain: list.localDomain,
      refusedDomain: list.refusedDomain,
      workspace: list.workspace ?? workspace,
    );
  }

  @override
  Future<List<TerminalSession>> terminalSessions(String machineId) {
    calls.add('terminal.sessions');
    return onSessions(machineId);
  }

  Paged<T> _page<T>(List<T> all, int limit, int from) {
    final error = listError;
    if (error != null) throw error;
    final end = from + limit < all.length ? from + limit : all.length;
    return Paged(
      all.sublist(from, end),
      all.length,
      end < all.length ? '$end' : null,
      workspace: listStamp ?? workspaceCurrent,
    );
  }

  bool _matches(String q, List<String?> fields) =>
      q.isEmpty ||
      fields.any((f) => (f ?? '').toLowerCase().contains(q.toLowerCase()));

  /// What the machines say about their terminals, by terminal.
  Map<String, TerminalDetails> terminalDetails = {};
  Completer<void>? detailsGate;

  @override
  Future<List<TerminalRow>> describeTerminals(
    List<TerminalRow> rows, {
    String? machineId,
  }) async {
    await detailsGate?.future;
    return [
      for (final t in rows)
        if (terminalDetails[t.id] case final d?) t.describe(d) else t,
    ];
  }

  @override
  Future<Paged<TerminalRow>> terminalsList({
    String? machineId,
    bool closed = false,
    String q = '',
    int limit = 50,
    int offset = 0,
  }) async {
    calls.add(
      'terminals.list ${machineId ?? '*'} ${closed ? 'closed' : 'open'} "$q" $offset',
    );
    await listGate?.future;
    return _page(
      [
        for (final t in terminals)
          if ((machineId == null || t.machineId == machineId) &&
              (t.state == 'closed') == closed &&
              _matches(q, [t.name, t.title, t.machine, t.folder]))
            t,
      ],
      limit,
      offset,
    );
  }

  @override
  Future<Paged<TunnelLink>> tunnelsList({
    String? machineId,
    bool ended = false,
    String q = '',
    int limit = 50,
    String? cursor,
  }) async {
    calls.add(
      'tunnels.list ${machineId ?? '*'}${ended ? ' ended' : ''} "$q" ${cursor ?? ''}',
    );
    return _page(
      [
        for (final t in tunnels)
          if ((t.state == 'ended') == ended &&
              (machineId == null ||
                  t.machineId.isEmpty ||
                  t.machineId == machineId) &&
              _matches(q, [t.name, t.url, t.target]))
            t,
      ],
      limit,
      int.tryParse(cursor ?? '') ?? 0,
    );
  }

  /// The workspaces `workspaces.list` answers, and the one in use.
  var workspaceItems = <Workspace>[personal, acme, globex];
  var workspaceCurrent = personal.id;

  /// What `workspace.set` does: by default it switches and then sends the `workspace` event, like the core.
  late Future<Workspace> Function(String id) onSetWorkspace = (id) async {
    final w = workspaceItems.where((x) => x.id == id).firstOrNull;
    if (w == null) throw failure('not_found', 'That workspace is gone.');
    if (w.needsSso) throw failure('forbidden', 'This team needs SSO.');
    workspaceCurrent = id;
    scheduleMicrotask(() => emit(WorkspaceEvent(id: id, name: w.name)));
    return w;
  };

  /// Thrown by `workspaces.list` while set.
  Object? workspacesError;

  @override
  Future<WorkspaceList> workspaces() async {
    calls.add('workspaces.list');
    final error = workspacesError;
    if (error != null) throw error;
    return WorkspaceList(workspaceItems, workspaceCurrent);
  }

  @override
  Future<Workspace> setWorkspace(String id) {
    calls.add('workspace.set $id');
    return onSetWorkspace(id);
  }

  @override
  Future<String> consoleUrl() async => consoleAddress;

  Set<String> features = {'billing'};

  @override
  Future<Set<String>> serverFeatures() async => features;

  @override
  Future<TerminalOpen> terminalOpen(
    String machineId, {
    String? sessionId,
    String? name,
  }) async {
    _opened++;
    calls.add('terminal.open ${sessionId ?? 'new'}');
    final error = openError;
    if (error != null) throw error;
    return TerminalOpen(
      handle: 'h$_opened',
      sessionId: sessionId ?? 's$_opened',
      sessionName: unnamedOpen ? '' : name ?? 'shell $_opened',
    );
  }

  /// Thrown by terminalReconnect when set, as when the core no longer has the terminal; after [reconnectGate]
  /// completes, when that is set too.
  Object? reconnectError;
  Completer<void>? reconnectGate;

  @override
  Future<void> terminalReconnect(String handle) async {
    calls.add('terminal.reconnect $handle');
    await reconnectGate?.future;
    if (reconnectError != null) throw reconnectError!;
  }

  @override
  Future<void> terminalClose(String handle) async =>
      calls.add('terminal.close $handle');

  @override
  Future<void> terminalEnd(String handle) async =>
      calls.add('terminal.end $handle');

  @override
  Future<void> terminalInput(String handle, Uint8List data) async =>
      inputs.add(data);

  @override
  Future<List<LocalFile>> filesPick([String source = 'files']) {
    calls.add(source == 'files' ? 'files.pick' : 'files.pick $source');
    return onPick();
  }

  @override
  Future<String> filesSend(
    String machineId,
    List<LocalFile> files, {
    String? accessMode,
    String? people,
    int? lifetimeHours,
  }) async {
    calls.add(
      ['files.send $machineId', ?accessMode, ?people, ?lifetimeHours].join(' '),
    );
    final error = sendError;
    if (error != null) throw error;
    return 't1';
  }

  String fingerprint = 'AB:CD:EF';

  /// The account's other phones.
  var otherPhones = <Phone>[];

  @override
  Future<List<Phone>> phones() async => otherPhones;

  @override
  Future<String> filesSendToPhone(String phoneId, List<LocalFile> files) async {
    calls.add('files.sendToPhone $phoneId');
    final error = sendError;
    if (error != null) throw error;
    return 't1';
  }

  /// What `files.keepers` answers for each computer: nas keeps the files.
  Keeper Function(String id) keeper = (id) =>
      Keeper(id, holder: 'nas', holderId: 'm1');

  @override
  Future<List<Keeper>> filesKeepers(
    List<String> machineIds, {
    String carrierId = '',
  }) async {
    if (carrierId.isNotEmpty) {
      calls.add('files.keepers ${machineIds.join(' ')} from $carrierId');
    }
    return [for (final id in machineIds) keeper(id)];
  }

  @override
  Future<List<String>> filesSendLater(
    List<String> machineIds,
    List<LocalFile> files,
  ) async {
    calls.add('files.sendLater ${machineIds.join(' ')}');
    final error = sendError;
    if (error != null) throw error;
    return [for (final id in machineIds) 'later-$id'];
  }

  @override
  Future<void> filesCancel(String transferId) async =>
      calls.add('files.cancel $transferId');

  @override
  Future<void> filesRetry(
    String transferId, {
    String? accessMode,
    String? people,
    int? lifetimeHours,
  }) async => calls.add(
    ['files.retry $transferId', ?accessMode, ?people, ?lifetimeHours].join(' '),
  );

  /// The workspace's answer to who can open a new link.
  var rules = const ShareRules(defaultAccess: 'public');

  @override
  Future<ShareRules> shareRules() async => rules;

  @override
  Future<InboxList> inboxList() {
    calls.add('inbox.list');
    return onInbox();
  }

  @override
  Future<void> inboxOpen(String id) async => calls.add('inbox.open $id');

  @override
  Future<void> shareLink(String text) async => calls.add('link.share $text');

  @override
  Future<void> inboxShare(List<String> ids) async =>
      calls.add('inbox.share ${ids.join(',')}');

  /// What `inbox.folder` answers, by the folder's id.
  var receivedFolders = <String, List<InboxFile>>{};

  @override
  Future<List<InboxFile>> inboxFolder(String id) async {
    calls.add('inbox.folder $id');
    final items = receivedFolders[id];
    if (items == null) throw failure('not_found', 'It was removed.');
    return items;
  }

  @override
  Future<List<LocalFile>> inboxLocalFiles(List<String> ids) async {
    calls.add('inbox.localFiles ${ids.join(',')}');
    return [
      for (final id in ids)
        LocalFile(
          uri: 'content://inbox/$id',
          name: id,
          folder: receivedFolders.containsKey(id),
        ),
    ];
  }

  @override
  Future<void> inboxDelete(String id) async {
    calls.add('inbox.delete $id');
    receivedFolders = {
      for (final MapEntry(:key, :value) in receivedFolders.entries)
        key: [
          for (final f in value)
            if (f.id != id) f,
        ],
    };
  }

  @override
  Future<void> inboxSaveAgain() async => calls.add('inbox.saveAgain');

  /// What `machines.inbox` answers for any machine; [machineInboxError] makes it throw instead.
  var remoteFiles = <RemoteFile>[];
  Object? machineInboxError;

  /// `machines.inbox` never answers, as a call stuck below the core.
  bool machineInboxHangs = false;
  Object? decideError;

  /// Like the core resuming a session: `terminal.open` answers without the session's name.
  var unnamedOpen = false;
  var requests = <FileRequest>[];
  var serverTransfers = <ServerTransfer>[];
  var mode = TransferMode.automatic;

  @override
  Future<RemoteInbox> machineInbox(String machineId, {String q = ''}) async {
    calls.add('machines.inbox $machineId $q');
    if (machineInboxHangs) return Completer<RemoteInbox>().future;
    final error = machineInboxError;
    if (error != null) throw error;
    final needle = q.toLowerCase();
    final items = [
      for (final f in remoteFiles)
        if (f.name.toLowerCase().contains(needle)) f,
    ];
    return RemoteInbox(
      items,
      total: items.length,
      truncated: items.length > 200,
    );
  }

  @override
  Future<String> machineInboxDownload(
    String machineId,
    String fileId,
    String name, {
    bool folder = false,
  }) async {
    calls.add(
      'machines.inboxDownload $machineId $fileId${folder ? ' folder $name' : ''}',
    );
    return 'd1';
  }

  /// What `machines.inboxFolder` answers, by the folder's id.
  var remoteFolders = <String, List<RemoteFile>>{};

  /// Every folder's answer says links were left out.
  var folderLeftOut = false;

  @override
  Future<RemoteInbox> machineInboxFolder(
    String machineId,
    String fileId,
  ) async {
    calls.add('machines.inboxFolder $machineId $fileId');
    final items = remoteFolders[fileId];
    if (items == null) throw failure('not_found', 'It was removed.');
    return RemoteInbox(items, total: items.length, leftOut: folderLeftOut);
  }

  @override
  Future<DeleteResult> machineInboxDelete(
    String machineId,
    List<String> fileIds,
  ) async {
    calls.add('machines.inboxDelete $machineId ${fileIds.join(',')}');
    remoteFolders = {
      for (final MapEntry(:key, :value) in remoteFolders.entries)
        key: [
          for (final f in value)
            if (!fileIds.contains(f.id)) f,
        ],
    };
    return DeleteResult(fileIds, const []);
  }

  @override
  Future<InboxSends> machineInboxSend(
    String machineId,
    List<String> fileIds,
    String destinationId, {
    String sendId = '',
    String holderId = '',
    bool phone = false,
  }) async {
    calls.add(
      '${'machines.inboxSend $machineId ${fileIds.join(',')} $destinationId $sendId'.trim()}'
      '${holderId.isEmpty ? '' : ' holder $holderId'}${phone ? ' phone' : ''}',
    );
    return InboxSends('s1', [
      for (final id in fileIds)
        (id: id, state: sendStates.removeAt(0), error: ''),
    ]);
  }

  /// The states the next asks of `machines.inboxSend` answer, one per file.
  var sendStates = <String>[];

  @override
  Future<ShareLink> machineInboxShare(
    String machineId,
    List<String> fileIds, {
    required int bytes,
    required String accessMode,
    String? people,
    required int lifetimeHours,
  }) async {
    calls.add(
      'machines.inboxShare $machineId ${fileIds.join(',')} $bytes ${[accessMode, ?people].join(' ')} $lifetimeHours',
    );
    return ShareLink(
      url: 'https://share.example.test/f/${fileIds.first}',
      expiresAt: DateTime.utc(2030),
      access: switch (accessMode) {
        'public' => 'anyone',
        'team' => 'team',
        _ => 'me',
      },
    );
  }

  @override
  Future<List<FileRequest>> teamRequests() async {
    calls.add('teamInbox.requests');
    final answer = requests; // as read now, however late it is given
    await requestsGate?.future;
    return answer;
  }

  /// While set, request lists wait for it.
  Completer<void>? requestsGate;

  @override
  Future<void> teamDecide(
    String requestId,
    bool approve,
    int generation,
  ) async {
    calls.add(
      'teamInbox.decide $requestId ${approve ? 'approve' : 'decline'} $generation',
    );
    final error = decideError;
    if (error != null) {
      decideError = null;
      throw error;
    }
    requests = [
      for (final r in requests)
        if (r.id != requestId) r,
    ];
  }

  List<ConfigTeamSyncRequest> configRequests = const [];
  Object? configRequestsError;
  Object? configAnswerError;
  Map<String, ({bool syncing, int version})> configStatuses = {};
  Object? configStatusError;
  Object? configStopError;

  @override
  Future<List<ConfigTeamSyncRequest>> configTeamRequests() async {
    calls.add('configSync.teamRequests');
    final error = configRequestsError;
    if (error != null) throw error;
    return configRequests;
  }

  @override
  Future<void> answerConfigTeamRequest(
    String machineId,
    String repositoryId, {
    required bool accept,
  }) async {
    calls.add(
      'configSync.answerTeamRequest $machineId $repositoryId ${accept ? 'accept' : 'decline'}',
    );
    final error = configAnswerError;
    if (error != null) {
      configAnswerError = null;
      throw error;
    }
    configRequests = [
      for (final r in configRequests)
        if (r.machineId != machineId || r.repositoryId != repositoryId) r,
    ];
  }

  @override
  Future<({bool syncing, int version})> configSyncStatus(
    String machineId,
  ) async {
    calls.add('configSync.status $machineId');
    final error = configStatusError;
    if (error != null) throw error;
    return configStatuses[machineId] ?? (syncing: false, version: 0);
  }

  @override
  Future<void> stopConfigSync(String machineId, int expectedVersion) async {
    calls.add('configSync.stop $machineId $expectedVersion');
    final error = configStopError;
    if (error != null) throw error;
    configStatuses[machineId] = (syncing: false, version: expectedVersion);
  }

  @override
  Future<void> teamCancel(String requestId, {String? phoneId}) async {
    calls.add('teamInbox.cancel $requestId $phoneId');
    serverTransfers = [
      for (final t in serverTransfers)
        if (t.id != requestId) t,
    ];
  }

  @override
  Future<List<ServerTransfer>> teamTransfers() async {
    calls.add('teamInbox.transfers');
    return serverTransfers;
  }

  Map<String, FileNames> fileNames = {};

  @override
  Future<Map<String, FileNames>> teamFiles(List<String> ids) async {
    calls.add('teamInbox.files ${ids.join(',')}');
    return {for (final id in ids) id: ?fileNames[id]};
  }

  @override
  Future<TransferMode> transferMode() async => mode;

  @override
  Future<TransferMode> setTransferMode(TransferMode next) async {
    calls.add('files.setTransferMode ${next.name}');
    return mode = next;
  }

  String accountTheme = 'automatic';

  @override
  Future<String> terminalTheme() async => accountTheme;

  @override
  Future<void> setTerminalTheme(String id) async {
    calls.add('terminal.setTheme $id');
    accountTheme = id;
  }

  @override
  Future<VpnState> vpnStart() {
    calls.add('vpn.start');
    return onVpnStart();
  }

  @override
  Future<VpnState> vpnStop() async {
    calls.add('vpn.stop');
    return VpnState.off;
  }

  @override
  Future<VpnState> vpnState() async {
    calls.add('vpn.state');
    return VpnState.off;
  }

  bool? caInstalled = false;

  @override
  Future<CaInfo> caInfo() async =>
      CaInfo(fingerprint: fingerprint, installed: caInstalled);

  @override
  Future<String> caSave() async {
    calls.add('ca.save');
    return 'Paperboat-local-CA.crt';
  }

  @override
  Future<void> openSecuritySettings() async =>
      calls.add('settings.openSecurity');

  /// Thrown by `browser.open` while set (a TV has no browser).
  Object? browserError;

  @override
  Future<void> openBrowser(String url) async {
    calls.add('browser.open $url');
    if (browserError case final Object e) throw e;
  }

  @override
  Future<List<LocalFile>> sharePending() async => const [];

  /// The About page's discovery answer and what Report a problem does.
  Future<AboutInfo> Function() onAboutInfo = () async => const AboutInfo(
    commit: '4f9c2a1b7d',
    privacyUrl: 'https://site.example.test/legal/privacy/',
  );
  Future<String> Function() onSendReport = () async =>
      'support_01234567-89ab-4def-8123-456789abcdef';
  SystemPermissions systemPermissions = const SystemPermissions(
    notifications: true,
    batteryUnrestricted: false,
  );
  Object? permissionsError;

  @override
  Future<AboutInfo> aboutInfo() {
    calls.add('about.info');
    return onAboutInfo();
  }

  @override
  Future<String> sendReport() {
    calls.add('report.send');
    return onSendReport();
  }

  @override
  Future<SystemPermissions> permissions() async {
    calls.add('permissions.status');
    if (permissionsError != null) throw permissionsError!;
    return systemPermissions;
  }

  @override
  Future<void> openSystemSettings(SystemSettingsPage page) async =>
      calls.add('settings.open ${page.name}');

  @override
  Future<AppInfo> appInfo() async => const AppInfo(
    version: '0.1.0',
    build: 1,
    serverUrl: 'https://server.example.test',
    deviceName: 'Pixel 9',
  );

  /// The folder saved files go to; null is Downloads/Paperboat.
  String? folder;

  @override
  Future<String?> saveFolder() async => folder;

  @override
  Future<String?> chooseSaveFolder() async {
    calls.add('files.chooseSaveFolder');
    return folder = 'Paperboat files';
  }

  @override
  Future<void> resetSaveFolder() async {
    calls.add('files.resetSaveFolder');
    folder = null;
  }

  /// Each screen's protection by key, as `screen.protect` leaves it.
  final protection = <String, ScreenProtection>{};

  @override
  Future<void> protectScreen(String key, ScreenProtection level) async {
    if (level == ScreenProtection.off) {
      protection.remove(key);
    } else {
      protection[key] = level;
    }
  }
}
