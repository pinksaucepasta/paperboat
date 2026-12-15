import 'dart:async';

import 'package:flutter/services.dart';
import 'package:paperboat/core/core.dart';
import 'package:paperboat/core/events.dart';
import 'package:paperboat/core/models.dart';

PlatformException failure(String code, String message) =>
    PlatformException(code: code, message: message);

const ada = Account(id: 'a1', email: 'ada@example.test', displayName: 'Ada');

final nas = Machine(
  id: 'm1',
  alias: 'nas',
  online: true,
  platform: 'linux',
  address: '100.127.0.5',
  localAddress: '127.100.0.5',
  dnsName: 'nas.example.test',
  canTerminal: true,
  canReceiveFiles: true,
  services: const [
    MachineService(
      port: 3000,
      host: '3000.nas.example.test',
      names: ['grafana.example.test'],
    ),
    MachineService(port: 8080, host: '8080.nas.example.test'),
  ],
);

final laptop = Machine(
  id: 'm2',
  alias: 'laptop',
  platform: 'darwin',
  address: '100.127.0.6',
  dnsName: 'laptop.example.test',
  lastSeenAt: DateTime.now().subtract(const Duration(hours: 3)),
  canTerminal: true,
  canReceiveFiles: true,
);

/// Online, but the access rules keep this device out of its terminal and files.
const desk = Machine(
  id: 'm3',
  alias: 'desk',
  online: true,
  platform: 'windows',
  address: '100.127.0.7',
  dnsName: 'desk.example.test',
  terminalBlocked: Blocked.notAllowed,
  filesBlocked: Blocked.notAllowed,
);

/// Online, with a Paperboat that does not offer files yet.
const pi = Machine(
  id: 'm4',
  alias: 'pi',
  online: true,
  platform: 'linux',
  address: '100.127.0.8',
  dnsName: 'pi.example.test',
  canTerminal: true,
  filesBlocked: Blocked.notSetUp,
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
  Future<MachineLinks> Function(String machineId) onLinks = (_) async =>
      const MachineLinks();
  Future<List<LocalFile>> Function() onPick = () async => const [
    LocalFile(uri: 'content://a', name: 'photo.jpg', size: 2048),
  ];
  Future<InboxList> Function() onInbox = () async => const InboxList([]);
  Future<VpnState> Function() onVpnStart = () async =>
      const VpnState(VpnPhase.starting);
  Future<void> Function() onSignOut = () async {};

  /// When set, `core.init` throws it once.
  Object? initError;

  void emit(CoreEvent event) => _events.add(event);

  @override
  Stream<CoreEvent> get events => _events.stream;

  @override
  Future<CoreState> init(String serverUrl) async {
    calls.add('init');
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

  @override
  Future<SignInStart> signInStart() {
    calls.add('signIn.start');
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
  Future<void> signOut() {
    calls.add('signOut');
    return onSignOut();
  }

  @override
  Future<MachineList> machines() {
    calls.add('machines.list');
    return onMachines();
  }

  @override
  Future<List<TerminalSession>> terminalSessions(String machineId) {
    calls.add('terminal.sessions');
    return onSessions(machineId);
  }

  @override
  Future<MachineLinks> machineLinks(String machineId) {
    calls.add('machines.links $machineId');
    return onLinks(machineId);
  }

  @override
  Future<TerminalOpen> terminalOpen(
    String machineId, {
    String? sessionId,
    String? name,
  }) async {
    _opened++;
    calls.add('terminal.open ${sessionId ?? 'new'}');
    return TerminalOpen(
      handle: 'h$_opened',
      sessionId: sessionId ?? 's$_opened',
      sessionName: name ?? 'shell $_opened',
    );
  }

  @override
  Future<void> terminalReconnect(String handle) async =>
      calls.add('terminal.reconnect $handle');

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
  Future<List<LocalFile>> filesPick() {
    calls.add('files.pick');
    return onPick();
  }

  @override
  Future<String> filesSend(String machineId, List<LocalFile> files) async {
    calls.add('files.send $machineId');
    return 't1';
  }

  @override
  Future<void> filesCancel(String transferId) async =>
      calls.add('files.cancel $transferId');

  @override
  Future<void> filesRetry(String transferId) async =>
      calls.add('files.retry $transferId');

  @override
  Future<InboxList> inboxList() {
    calls.add('inbox.list');
    return onInbox();
  }

  @override
  Future<void> inboxOpen(String id) async => calls.add('inbox.open $id');

  @override
  Future<void> inboxShare(String id) async => calls.add('inbox.share $id');

  @override
  Future<void> inboxDelete(String id) async => calls.add('inbox.delete $id');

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
  Future<VpnState> vpnState() async => VpnState.off;

  bool? caInstalled = false;

  @override
  Future<CaInfo> caInfo() async =>
      CaInfo(fingerprint: 'AB:CD:EF', installed: caInstalled);

  @override
  Future<String> caSave() async {
    calls.add('ca.save');
    return 'Paperboat-local-CA.crt';
  }

  @override
  Future<void> openSecuritySettings() async =>
      calls.add('settings.openSecurity');

  @override
  Future<void> openBrowser(String url) async => calls.add('browser.open $url');

  @override
  Future<List<LocalFile>> sharePending() async => const [];

  @override
  Future<AppInfo> appInfo() async => const AppInfo(
    version: '0.1.0',
    build: 1,
    serverUrl: 'https://server.example.test',
    deviceName: 'Pixel 9',
  );
}
