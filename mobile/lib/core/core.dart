import 'dart:typed_data';

import 'events.dart';
import 'files_models.dart';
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

  /// The personal workspace and every team the account is in.
  Future<WorkspaceList> workspaces();

  /// Switches to [id]; a `workspace` event follows when it is done. Throws `not_found`, `forbidden` (the team needs an
  /// SSO sign-in on the web console) or `invalid_request`.
  Future<Workspace> setWorkspace(String id);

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

  /// The newest files in a machine's Inbox; [q] narrows by name. Throws `machine_offline`, `machine_unavailable` (connected, no route) or `machine_update_required`.
  Future<RemoteInbox> machineInbox(String machineId, {String q = ''});

  /// Starts copying one Inbox file to this device; progress comes as `transfer` events (`incoming`).
  Future<String> machineInboxDownload(
    String machineId,
    String fileId,
    String name,
  );
  Future<DeleteResult> machineInboxDelete(
    String machineId,
    List<String> fileIds,
  );

  /// A link anyone (`public`) or only the signed-in owner (`private`) can open, for [lifetimeHours] hours.
  Future<ShareLink> machineInboxShare(
    String machineId,
    String fileId, {
    required String accessMode,
    required int lifetimeHours,
  });

  Future<List<FileRequest>> teamRequests();

  /// [approve] false declines. Throws `conflict` when the request changed meanwhile.
  Future<void> teamDecide(String requestId, bool approve, int generation);
  Future<List<ServerTransfer>> teamTransfers();
  Future<TransferMode> transferMode();
  Future<TransferMode> setTransferMode(TransferMode mode);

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

  /// Copies a received file out of the app to the folder chosen for saved
  /// files (Downloads/Paperboat until one is chosen), where the Files app
  /// sees it and it outlives the app. Error `not_found` when the file left the
  /// Inbox, `file` when Android could not write it (the message says why).
  Future<SavedFile> inboxSave(String id);

  /// The chosen folder's name, or null when files go to Downloads/Paperboat.
  Future<String?> saveFolder();

  /// Opens Android's folder picker; returns the folder in use afterwards
  /// (unchanged when the user cancels). Error `unavailable`: no picker.
  Future<String?> chooseSaveFolder();

  /// Back to Downloads/Paperboat.
  Future<void> resetSaveFolder();

  /// Protects the screen while [key]'s view shows something private, until
  /// called again with [ScreenProtection.off]; keys are independent.
  Future<void> protectScreen(String key, ScreenProtection level);
}

/// A file [Core.inboxSave] wrote: the name it got (Android numbers a taken
/// name) and the folder it is in.
typedef SavedFile = ({String fileName, String folder});

enum ScreenProtection {
  off,

  /// Out of screenshots, screen recordings and recents (a sign-in code).
  secure,

  /// Out of the recents list; screenshots stay the user's choice (Android
  /// 13+; earlier versions have only [secure]). For the terminal.
  recents,
}
