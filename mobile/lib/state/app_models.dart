import 'dart:async';

import 'package:flutter/widgets.dart';

import '../core/core.dart';
import '../core/events.dart';
import '../core/models.dart';
import '../theme/motion.dart';
import '../ui/terminal/terminal_opener.dart';
import '../ui/terminal/terminal_prefs.dart';
import '../ui/terminal/terminal_themes.dart';
import '../ui/terminal/terminal_view.dart';
import 'cert_model.dart';
import 'errors.dart';
import 'files_model.dart';
import 'machines_model.dart';
import 'list_refresh.dart';
import 'page_cache.dart';
import 'route_stack.dart';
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
    files = FilesModel(core, haptics, settings);
    machines = MachinesModel(
      core,
      () => workspace.current?.id,
      () => session.account?.id,
    );
    cert = CertModel(core);
    machines.addListener(_domainChanged);
    terminals = TerminalHub(core);
    workspace = WorkspaceModel(core)
      ..beforeSwitch = files.finishDeletes
      ..onSwitched = _switched;
    _events = core.events.listen(_onEvent);
    _errorReports = settings.errorReports;
    settings.addListener(_settingsChanged);
    _notices = this.terminalPrefs.notices;
    this.terminalPrefs.addListener(_noticesChanged);
  }

  final Core core;
  final Settings settings;
  final String serverUrl;
  final TerminalViewBuilder terminalView;

  /// The terminal's bell, volume keys and extra-keys rows.
  final TerminalPrefs terminalPrefs;

  /// The app's navigator, for what comes from outside the widget tree (a tapped bell notification).
  final navigatorKey = GlobalKey<NavigatorState>();
  final routes = RouteStack();
  late final terminalOpener = TerminalOpener(this, navigatorKey);
  final Haptics haptics;
  final SessionModel session = SessionModel();
  late final VpnModel vpn;
  late final FilesModel files;
  late final MachinesModel machines;
  late final CertModel cert;
  late final TerminalHub terminals;

  /// The lists seen so far, shown again at once while they refresh.
  final PageCache pages = PageCache();

  /// Asks the opened lists to read again, quietly.
  final ListRefresh lists = ListRefresh();

  /// A tapped file notification asks for the Files page; Home shows it and sets this back.
  final filesWanted = ValueNotifier(false);

  /// So does a tapped "Claude needs you" for its terminal.
  final terminalWanted = ValueNotifier<OpenTerminalEvent?>(null);

  /// The server a link asks for, until a screen has shown it to the person.
  final serverLink = ValueNotifier<String?>(null);
  late final WorkspaceModel workspace;
  late final StreamSubscription<CoreEvent> _events;
  late bool _errorReports;
  late bool _notices;

  /// Where the core decided that reports go; nobody until it has answered.
  final reportsTo = ValueNotifier(ReportsTo.nobody);

  /// Where the app sends its error reports: where the core decided, and nowhere while the person has them off.
  ReportsTo get sendsReports =>
      settings.errorReports ? reportsTo.value : ReportsTo.nobody;

  Future<void> start() async {
    session.starting();
    try {
      _open(await core.init(serverUrl));
      // The core keeps the last choice for a start without the app (the VPN); this one is the person's.
      unawaited(
        core.setErrorReports(settings.errorReports).catchError((Object _) {}),
      );
      unawaited(core.setTerminalNotices(_notices).catchError((Object _) {}));
    } catch (e) {
      session.failed(errorText(e));
    }
  }

  /// Shows what the core is in: an account, or sign-in. [notice] is said once there.
  void _open(CoreState state, {String? notice}) {
    notice ??= state.notice;
    vpn.set(state.vpn);
    workspace.set(state.workspace);
    _setServer(state);
    session.setUpdateRequired(state.updateRequired);
    final account = state.account;
    if (state.signedIn && account != null) {
      enter(account);
      if (notice != null) workspace.addNotice(notice);
    } else {
      session.signedOut(notice: notice);
    }
  }

  void _setServer(CoreState state) {
    session.setServer(state);
    reportsTo.value = state.reportsTo;
  }

  /// The Settings switch for error reports also governs the core's.
  void _settingsChanged() {
    if (settings.errorReports == _errorReports) return;
    _errorReports = settings.errorReports;
    unawaited(core.setErrorReports(_errorReports).catchError((Object _) {}));
  }

  /// The server follows the switch, so a phone that wants no such notices is not woken for them.
  void _noticesChanged() {
    if (terminalPrefs.notices == _notices) return;
    _notices = terminalPrefs.notices;
    unawaited(core.setTerminalNotices(_notices).catchError((Object _) {}));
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
    unawaited(loadFeatures());
  }

  /// Reads what the server has; what is shown stays when it cannot be read.
  Future<void> loadFeatures() async {
    final starts = session.starts;
    try {
      final (:names, :notice) = await core.serverFeatures();
      if (starts != session.starts) return;
      session.setFeatures(names);
      if (notice.isNotEmpty) workspace.addNotice(notice);
    } catch (_) {}
  }

  /// Each domain has its own certificate: another one's state says nothing about the names shown now.
  String? _certDomain;
  void _domainChanged() {
    final domain = machines.localDomain;
    if (domain == null || domain == _certDomain) return;
    _certDomain = domain;
    cert.savedAs = null;
    unawaited(cert.refresh());
  }

  /// Reads the account's default terminal theme, which the console can change too.
  Future<void> loadTerminalTheme() async {
    final starts = session.starts;
    try {
      final id = await core.terminalTheme();
      if (starts == session.starts) terminalPrefs.setAccountTheme(id);
    } catch (_) {}
  }

  /// Reads whether the account's email is hidden, which the console can change too. A failed read keeps what was
  /// read last.
  Future<void> loadHideEmail() async {
    final starts = session.starts;
    final id = session.account?.id ?? '';
    try {
      final on = await core.hideEmail();
      if (starts == session.starts) settings.setHideEmail(id, on);
    } catch (_) {}
  }

  /// Hides or shows the account's email, here and in the console.
  Future<void> setHideEmail(bool on) async {
    final id = session.account?.id ?? '';
    await core.setHideEmail(on);
    settings.setHideEmail(id, on);
  }

  /// Makes [id] the account's default terminal theme.
  Future<void> setAccountTheme(String id) async {
    await core.setTerminalTheme(id);
    terminalPrefs.setAccountTheme(id);
  }

  /// Everything a workspace holds: loaded on sign-in and again after a switch.
  void _loadLists() {
    unawaited(machines.load());
    unawaited(files.loadInbox());
    unawaited(files.loadShared());
    unawaited(files.loadTransferMode());
    unawaited(loadTerminalTheme());
    unawaited(loadHideEmail());
    unawaited(cert.refresh());
  }

  /// The account is signed in to the team in use again: what was refused meanwhile is read again.
  void companySignedIn() {
    _loadLists();
    lists.refresh();
  }

  /// Another workspace is in use: drop its predecessor's lists and fetch these. The VPN keeps running; the core has
  /// already pointed its names at the new workspace, so only the state shown is read again.
  void _switched() {
    _noteClosedTerminals();
    _invalidate(switching: true);
    _loadLists();
    unawaited(core.vpnState().then(vpn.set).catchError((Object _) {}));
  }

  /// Signs this account out of the device. The app starts over in the account used last, or at sign-in.
  Future<void> signOut() async {
    await files.finishDeletes();
    final notice = await core.signOut();
    await _startOver(core.init(serverUrl), notice: notice);
  }

  /// Uses the saved account [id] without signing in again; '' signs in one more. Throws what `account.switch` throws:
  /// the app keeps its account and screens, except that the VPN, which the core stops first, is shown as it is. One
  /// switch runs at a time; a second call while one runs does nothing (a dismissed and reopened sheet can ask twice).
  Future<void> switchAccount(String id) async {
    if (_switchingAccount) return;
    _switchingAccount = true;
    try {
      await files.finishDeletes();
      final CoreState state;
      try {
        state = await core.switchAccount(id);
      } catch (_) {
        unawaited(core.vpnState().then(vpn.set).catchError((Object _) {}));
        rethrow;
      }
      await _startOver(Future.value(state));
    } finally {
      _switchingAccount = false;
    }
  }

  bool _switchingAccount = false;

  /// Drops everything shown of the account that ended and shows [next] from the start, as at launch: the open
  /// screens close and the lists load again.
  Future<void> _startOver(Future<CoreState> next, {String? notice}) async {
    _reset();
    session.starting();
    try {
      _open(await next, notice: notice);
    } catch (e) {
      session.failed(errorText(e));
    }
  }

  /// Uses another server (self-hosted, or a test server) for the next sign-in; '' goes back to Paperboat's.
  Future<void> chooseServer(String url) async {
    _setServer(await core.setServer(url));
  }

  /// The app left the screen: the core stops asking the server what changed.
  void backgrounded() =>
      unawaited(core.setForeground(false).catchError((Object _) {}));

  /// The app came back to the foreground.
  void resumed() {
    unawaited(core.setForeground(true).catchError((Object _) {}));
    if (session.phase != SessionPhase.signedIn) return;
    unawaited(workspace.load());
    unawaited(machines.load(silent: true));
    unawaited(loadFeatures());
    unawaited(files.loadInbox());
    unawaited(files.loadShared());
    unawaited(loadTerminalTheme());
    unawaited(cert.refresh());
    terminals.reconnectLost();
    lists.refresh();
    unawaited(core.vpnState().then(vpn.set).catchError((Object _) {}));
  }

  void _onEvent(CoreEvent event) {
    switch (event) {
      case final VpnEvent e:
        vpn.set(e.state);
      case final TerminalEvent e:
        terminals.onEvent(e);
      case final TerminalDetailsEvent e:
        terminals.onDetails(e);
      case final TransferEvent e:
        files.onTransfer(e.transfer);
      case InboxEvent():
        unawaited(files.loadInbox());
      case final ShareEvent e:
        files.addIncoming(e.files);
      case OpenFilesEvent():
        filesWanted.value = true;
      case final OpenTerminalEvent e:
        terminalWanted.value = e;
      case final ServerLinkEvent e:
        // Trimmed here, so what is shown is what is used; a blank one would mean "back to Paperboat's server".
        final address = e.address.trim();
        if (address.isNotEmpty) serverLink.value = address;
      case final SessionEvent e:
        _reset();
        session.signedOut(notice: e.message);
      case UpdateEvent():
        session.setUpdateRequired(true);
      case final ReportsEvent e:
        reportsTo.value = e.to;
      case final NetworkEvent e:
        session.setOnline(e.online);
      case final MaintenanceEvent e:
        session.setMaintenance(e);
      case final DataChangedEvent e:
        if (e.kinds.contains('machines')) {
          unawaited(machines.load(silent: true));
        }
        if (e.kinds.contains('workspaces')) unawaited(workspace.load());
        if (e.kinds.contains('files')) unawaited(files.loadShared());
        if (e.kinds.contains('preferences')) {
          unawaited(loadTerminalTheme());
          unawaited(loadHideEmail());
          unawaited(files.loadTransferMode());
        }
        if (e.kinds.any(const {'terminals', 'tunnels'}.contains)) {
          lists.refresh(e.kinds);
        }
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
    unawaited(core.forgetCached().catchError((Object _) {}));
    terminals.clear();
    machines.clear();
    files.clear(keepDevice: switching);
    cert.clear();
    pages.clear();
  }

  void _reset() {
    _invalidate();
    terminalPrefs.setAccountTheme(
      automaticTheme,
    ); // the next account has its own
    workspace.clear();
    terminalWanted.value = null;
    vpn.set(VpnState.off);
  }

  void dispose() {
    settings.removeListener(_settingsChanged);
    unawaited(_events.cancel());
  }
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
