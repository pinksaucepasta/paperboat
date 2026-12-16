import 'dart:async';

import 'package:flutter/widgets.dart';

import '../core/core.dart';
import '../core/events.dart';
import '../core/models.dart';
import '../theme/motion.dart';
import '../ui/terminal/terminal_view.dart';
import 'cert_model.dart';
import 'errors.dart';
import 'files_model.dart';
import 'machines_model.dart';
import 'session_model.dart';
import 'settings.dart';
import 'terminal_hub.dart';
import 'vpn_model.dart';
import 'workspace_model.dart';

/// Everything the screens read, wired to one [Core] and its event stream.
class AppModels {
  AppModels({
    required this.core,
    required this.settings,
    required this.serverUrl,
    this.terminalView = androidTerminalView,
  }) : haptics = Haptics(settings) {
    vpn = VpnModel(core, haptics);
    files = FilesModel(core, haptics);
    machines = MachinesModel(core);
    cert = CertModel(core);
    terminals = TerminalHub(core);
    workspace = WorkspaceModel(core)..onSwitched = _switched;
    _events = core.events.listen(_onEvent);
  }

  final Core core;
  final Settings settings;
  final String serverUrl;
  final TerminalViewBuilder terminalView;
  final Haptics haptics;
  final SessionModel session = SessionModel();
  late final VpnModel vpn;
  late final FilesModel files;
  late final MachinesModel machines;
  late final CertModel cert;
  late final TerminalHub terminals;
  late final WorkspaceModel workspace;
  late final StreamSubscription<CoreEvent> _events;

  Future<void> start() async {
    session.starting();
    try {
      final state = await core.init(serverUrl);
      vpn.set(state.vpn);
      workspace.set(state.workspace);
      session.setServer(state);
      final account = state.account;
      if (state.signedIn && account != null) {
        enter(account);
      } else {
        session.signedOut();
      }
    } catch (e) {
      session.failed(errorText(e));
    }
  }

  /// Shows the signed-in app and loads what it shows.
  void enter(Account account) {
    session.signedIn(account);
    _loadLists();
    unawaited(files.loadPending());
    unawaited(
      core.appInfo().then(session.setAppInfo).catchError((Object _) {}),
    );
  }

  /// Everything a workspace holds: loaded on sign-in and again after a switch.
  void _loadLists() {
    unawaited(machines.load());
    unawaited(files.loadInbox());
    unawaited(files.loadShared());
    unawaited(files.loadTransferMode());
    unawaited(cert.refresh());
  }

  /// Another workspace is in use: drop its predecessor's lists and fetch these. The VPN keeps running; the core has
  /// already pointed its names at the new workspace, so only the state shown is read again.
  void _switched() {
    // Files shared into the app are the user's, not the workspace's: they wait for a machine of the new one.
    final waiting = files.incoming;
    _invalidate();
    files.addIncoming(waiting);
    _loadLists();
    unawaited(core.vpnState().then(vpn.set).catchError((Object _) {}));
  }

  Future<void> signOut() async {
    await core.signOut();
    _reset();
    session.setServer(const CoreState(signedIn: false, vpn: VpnState.off));
    session.signedOut();
  }

  /// Uses another server (self-hosted, or a test server) for the next sign-in; '' goes back to Paperboat's.
  Future<void> chooseServer(String url) async {
    session.setServer(await core.setServer(url));
  }

  /// The app came back to the foreground.
  void resumed() {
    if (session.phase != SessionPhase.signedIn) return;
    unawaited(machines.load(silent: true));
    unawaited(files.loadInbox());
    unawaited(files.loadShared());
    unawaited(cert.refresh());
    terminals.reconnectLost();
    unawaited(core.vpnState().then(vpn.set).catchError((Object _) {}));
  }

  void _onEvent(CoreEvent event) {
    switch (event) {
      case final VpnEvent e:
        vpn.set(e.state);
      case final TerminalEvent e:
        terminals.onEvent(e);
      case final TransferEvent e:
        files.onTransfer(e.transfer);
      case InboxEvent():
        unawaited(files.loadInbox());
      case final ShareEvent e:
        files.addIncoming(e.files);
      case final SessionEvent e:
        _reset();
        session.signedOut(notice: e.message);
      case final NetworkEvent e:
        session.setOnline(e.online);
      case final WorkspaceEvent e:
        workspace.onEvent(e);
    }
  }

  void _invalidate() {
    terminals.clear();
    machines.clear();
    files.clear();
    cert.clear();
  }

  void _reset() {
    _invalidate();
    workspace.clear();
    vpn.set(VpnState.off);
  }

  void dispose() => unawaited(_events.cancel());
}

/// Gives the widget tree its [AppModels].
class AppScope extends InheritedWidget {
  const AppScope({super.key, required this.models, required super.child});

  final AppModels models;

  static AppModels of(BuildContext context) =>
      context.dependOnInheritedWidgetOfExactType<AppScope>()!.models;

  /// For `initState` and callbacks, where depending on the scope is not allowed or not wanted.
  static AppModels read(BuildContext context) =>
      context.getInheritedWidgetOfExactType<AppScope>()!.models;

  @override
  bool updateShouldNotify(AppScope oldWidget) => models != oldWidget.models;
}
