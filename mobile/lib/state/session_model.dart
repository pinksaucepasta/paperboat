import 'package:flutter/foundation.dart';

import '../core/models.dart';

enum SessionPhase { starting, signedOut, signedIn, failed }

/// Who is signed in on this device, and whether the network is up.
class SessionModel extends ChangeNotifier {
  SessionPhase phase = SessionPhase.starting;
  Account? account;
  AppInfo? appInfo;

  /// A sentence for the sign-in screen: why the device was signed out, or why the app could not start.
  String? notice;
  bool online = true;

  void starting() => _set(SessionPhase.starting);

  void signedIn(Account who) {
    account = who;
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
