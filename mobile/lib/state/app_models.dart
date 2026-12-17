import 'dart:async';

import 'package:flutter/widgets.dart';

import '../core/core.dart';
import '../core/events.dart';
import '../core/models.dart';
import '../theme/motion.dart';
import '../ui/terminal/terminal_opener.dart';
import '../ui/terminal/terminal_prefs.dart';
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
    TerminalPrefs? terminalPrefs,
  }) : haptics = Haptics(settings),
       terminalPrefs = terminalPrefs ?? TerminalPrefs(MemorySettingsStore()) {
    vpn = VpnModel(core, haptics);
    files = FilesModel(core, haptics);
    machines = MachinesModel(core, () => workspace.current?.id);
    cert = CertModel(core);
    terminals = TerminalHub(core);
    workspace = WorkspaceModel(core)..onSwitched = _switched;
    _events = core.events.listen(_onEvent);
  }

  final Core core;
  final Settings settings;
  final String serverUrl;
  final TerminalViewBuilder terminalView;

  /// The terminal's bell, volume keys and extra-keys rows.
  final TerminalPrefs terminalPrefs;

  /// The app's navigator, for what comes from outside the widget tree (a tapped bell notification).
  final navigatorKey = GlobalKey<NavigatorState>();
  late final terminalOpener = TerminalOpener(this, navigatorKey);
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
    // A `workspace` event sets the workspace itself; only a sign-in has to ask for it.
    unawaited(workspace.load());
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
    _noteClosedTerminals();
    _invalidate(switching: true);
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

  /// The core closed the open terminals when it switched, and its reason is on their tabs. The tabs go with the
  /// switch, so the reason is told once at Home; nothing is said when no terminal was open.
  void _noteClosedTerminals() {
    final tabs = terminals.tabs;
    if (tabs.isEmpty) return;
    final reason = tabs
        .where((t) => t.phase == TerminalPhase.closed)
        .map((t) => t.message)
        .nonNulls
        .firstOrNull;
    final name = workspace.current?.name ?? '';
    workspace.addNotice(
      reason ?? 'Your open terminals were closed. Reopen them in $name.',
    );
  }

  void _invalidate({bool switching = false}) {
    terminals.clear();
    machines.clear();
    files.clear(keepDevice: switching);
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
