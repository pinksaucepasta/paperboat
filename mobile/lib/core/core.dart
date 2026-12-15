import 'dart:typed_data';

import 'events.dart';
import 'models.dart';

/// The Dart side of CONTRACT.md §1. Every method either returns or throws a
/// `PlatformException` whose `message` is a sentence to show as it is.
abstract class Core {
  Stream<CoreEvent> get events;

  Future<CoreState> init(String serverUrl);

  /// Chooses the server for the next sign-in while signed out (an https address; '' goes back to the build's).
  Future<CoreState> setServer(String url);

  Future<SignInStart> signInStart();

  /// Completes when approved; throws `access_denied`, `expired`, `cancelled` or `network`.
  Future<Account> signInWait();
  Future<void> signInCancel();
  Future<void> signOut();

  Future<MachineList> machines();

  Future<List<TerminalSession>> terminalSessions(String machineId);

  /// The machine's active previews and tunnels (read only here).
  Future<MachineLinks> machineLinks(String machineId);
  Future<TerminalOpen> terminalOpen(
    String machineId, {
    String? sessionId,
    String? name,
  });
  Future<void> terminalReconnect(String handle);

  /// Detaches; the session keeps running on the machine.
  Future<void> terminalClose(String handle);

  /// Ends the session on the machine.
  Future<void> terminalEnd(String handle);
  Future<void> terminalInput(String handle, Uint8List data);

  Future<List<LocalFile>> filesPick();
  Future<String> filesSend(String machineId, List<LocalFile> files);
  Future<void> filesCancel(String transferId);
  Future<void> filesRetry(String transferId);

  Future<InboxList> inboxList();
  Future<void> inboxOpen(String id);
  Future<void> inboxShare(String id);
  Future<void> inboxDelete(String id);

  Future<VpnState> vpnStart();
  Future<VpnState> vpnStop();
  Future<VpnState> vpnState();

  Future<CaInfo> caInfo();

  /// Writes the certificate to Downloads and returns its file name.
  Future<String> caSave();
  Future<void> openSecuritySettings();
  Future<void> openBrowser(String url);

  /// Files shared into the app from another app; the core clears them.
  Future<List<LocalFile>> sharePending();
  Future<AppInfo> appInfo();
}
