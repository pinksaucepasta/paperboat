import 'package:flutter/foundation.dart';

import '../core/events.dart';
import '../core/models.dart';

enum SessionPhase { starting, signedOut, signedIn, failed }

/// Who is signed in on this device, and whether the network is up.
class SessionModel extends ChangeNotifier {
  SessionPhase phase = SessionPhase.starting;
  Account? account;
  AppInfo? appInfo;

  /// What this account's server has beyond what every server has; empty until it answered.
  Set<String> features = const {};

  void setFeatures(Set<String> names) {
    if (setEquals(names, features)) return;
    features = names;
    notifyListeners();
  }

  String _deviceName = '';

  /// This device's name as the server has it; its model name until the server answers.
  String get deviceName =>
      _deviceName.isNotEmpty ? _deviceName : (appInfo?.deviceName ?? '');

  void setDeviceName(String name) {
    if (name == _deviceName) return;
    _deviceName = name;
    notifyListeners();
  }

  /// A sentence for the sign-in screen: why the device was signed out, or why the app could not start.
  String? notice;
  bool online = true;

  /// The server no longer accepts this app version: the app says so until it is updated.
  bool updateRequired = false;

  /// Set while the server is under maintenance: the app says so and keeps what it shows.
  MaintenanceEvent? maintenance;

  /// How many times the app started (over): at launch, and after a sign-out or an account switch. Home is built anew
  /// for each, so nothing of the previous account stays on screen.
  int starts = 0;
  bool _startedOver = false;

  void starting() {
    starts++;
    _startedOver = true;
    _set(SessionPhase.starting);
  }

  /// True once after [starting]: the screens opened above Home belong to what came before and close.
  bool takeStartOver() {
    final startedOver = _startedOver;
    _startedOver = false;
    return startedOver;
  }

  void signedIn(Account who) {
    account = who;
    features = const {}; // each account's server is judged alone
    _deviceName = ''; // each account has its own name for this device
    _set(SessionPhase.signedIn);
  }

  void signedOut({String? notice}) {
    account = null;
    this.notice = notice;
    _set(SessionPhase.signedOut);
  }

  void failed(String message) {
    notice = message;
    _set(SessionPhase.failed);
  }

  /// The server a signed-out device will sign in to, when the user chose one (empty: the build's).
  String customServer = '';

  void setServer(CoreState state) {
    customServer = state.customServer ? state.serverUrl : '';
    notifyListeners();
  }

  void setAppInfo(AppInfo info) {
    appInfo = info;
    notifyListeners();
  }

  void setUpdateRequired(bool value) {
    if (updateRequired == value) return;
    updateRequired = value;
    notifyListeners();
  }

  void setMaintenance(MaintenanceEvent event) {
    final next = event.on ? event : null;
    final now = maintenance;
    if (next?.text == now?.text &&
        next?.expectedEnd == now?.expectedEnd &&
        (next == null) == (now == null)) {
      return;
    }
    maintenance = next;
    notifyListeners();
  }

  void setOnline(bool value) {
    if (online == value) return;
    online = value;
    notifyListeners();
  }

  void _set(SessionPhase next) {
    phase = next;
    notifyListeners();
  }
}
