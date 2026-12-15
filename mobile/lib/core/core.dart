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

  /// One page of the console's Terminals list; [offset] is the previous page's `next`. [closed] lists closed ones.
  Future<Paged<TerminalRow>> terminalsList({
    String? machineId,
    bool closed = false,
    String q = '',
    int limit = 50,
    int offset = 0,
  });

  /// One page of previews, live (`active`) or `ended`; [cursor] is the previous page's `next`.
  Future<Paged<PreviewLink>> previewsList({
    String? machineId,
    String state = 'active',
    String q = '',
    int limit = 50,
    String? cursor,
  });

  Future<Paged<TunnelLink>> tunnelsList({
    String? machineId,
    String q = '',
    int limit = 50,
    String? cursor,
  });

  /// The web console's https address, for the pages the app does not show itself.
  Future<String> consoleUrl();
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
