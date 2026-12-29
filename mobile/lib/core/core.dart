import 'dart:typed_data';

import 'events.dart';
import 'files_models.dart';
import 'models.dart';
import 'usage_models.dart';

/// The Dart side of CONTRACT.md §1. Every method either returns or throws a
/// `PlatformException` whose `message` is a sentence to show as it is.
abstract class Core {
  Stream<CoreEvent> get events;

  Future<CoreState> init(String serverUrl);

  /// Chooses the server for the next sign-in while signed out (an https address; '' goes back to the build's).
  Future<CoreState> setServer(String url);

  /// [deviceName] is the name the person gave this device (the console lists it); null or blank keeps the model name.
  Future<SignInStart> signInStart({String? deviceName});

  /// Renames this device on the server; returns the name it kept.
  Future<String> renameDevice(String name);

  /// Completes when approved; throws `access_denied`, `expired`, `cancelled` or `network`.
  Future<Account> signInWait();
  Future<void> signInCancel();

  /// Signs this account out and removes it from the device. Afterwards the core is in the account used last, or
  /// signed out; read it again with [init]. Returns why the server could not be told, or null.
  Future<String?> signOut();

  /// Every account signed in on this device, most recently used first.
  Future<List<SavedAccount>> accounts();

  /// Makes the saved account [id] current without signing in again; '' starts signing in one more. Returns the core's
  /// state in that account.
  Future<CoreState> switchAccount(String id);

  /// Turns the core's error reports on or off (the app's Settings switch).
  Future<void> setErrorReports(bool on);

  /// Hands an error of the app's own code to the core, which sends it to the account's own server: its type, where it
  /// was thrown and the [reference] the person was shown, if any.
  Future<void> reportError({
    required String type,
    String? file,
    String? function,
    int? line,
    String? reference,
  });

  Future<MachineList> machines();

  /// Sets the icon the person chose for a machine (a `device_types.dart` id); '' returns it to Automatic.
  Future<void> setDeviceType(String machineId, String deviceType);

  /// Names a machine and returns the name as saved ("Zoë's Mac" is saved as zoes-mac; a [phone]'s stays as typed).
  Future<String> renameMachine(
    String machineId,
    String name, {
    bool phone = false,
  });

  /// Asks the publishing machine to send a published host a Wake-on-LAN packet.
  Future<void> wakeService(String serviceId);

  /// The console's Services list of a machine, in its order.
  Future<List<PublishedService>> servicesList(String machineId);

  Future<ExitNodes> exitNodes();

  /// Sends every app's internet traffic through [machineId], or '' for none.
  Future<VpnState> setExitNode(String machineId);

  /// Whether the app is on screen: the core's account long poll (the `data.changed` events) runs only then.
  Future<void> setForeground(bool foreground);

  /// The machine list as it was when last read, kept on the device so the app opens on it before the network answers;
  /// null when nothing is kept.
  Future<MachineList?> cachedMachines();

  /// Forgets what [cachedMachines] keeps: it belongs to the account and workspace that were in use.
  Future<void> forgetCached();

  Future<List<TerminalSession>> terminalSessions(String machineId);

  /// One page of the console's Terminals list; [offset] is the previous page's `next`. [closed] lists closed ones.
  Future<Paged<TerminalRow>> terminalsList({
    String? machineId,
    bool closed = false,
    String q = '',
    int limit = 50,
    int offset = 0,
  });

  /// [rows] with what their machines say now (title, folder, program, in use or idle). A list shows its rows first and
  /// then this; [terminalsList] and [keptTerminals] carry what was last said, so a refresh changes nothing back.
  /// [machineId] is the list's.
  Future<List<TerminalRow>> describeTerminals(
    List<TerminalRow> rows, {
    String? machineId,
  });

  /// One page of tunnels, those there are or the [ended] ones; [cursor] is the previous page's `next`.
  Future<Paged<TunnelLink>> tunnelsList({
    String? machineId,
    bool ended = false,
    String q = '',
    int limit = 50,
    String? cursor,
  });

  /// The first page of each list as it was when last read (no search), kept on the device like [cachedMachines]; null
  /// when nothing is kept.
  Future<Paged<TerminalRow>?> keptTerminals({
    String? machineId,
    bool closed = false,
  });
  Future<Paged<TunnelLink>?> keptTunnels({
    String? machineId,
    bool ended = false,
  });

  /// The personal workspace and every team the account is in.
  Future<WorkspaceList> workspaces();

  /// Switches to [id]; a `workspace` event follows when it is done. Throws `not_found`, `forbidden` (the team needs an
  /// SSO sign-in on the web console) or `invalid_request`.
  Future<Workspace> setWorkspace(String id);

  /// The selected workspace's Usage page (`usage.get`) for [period] (none: the console's default), or a [machine]'s
  /// alone; [keptUsage] is the default page as last read, kept on the device like [cachedMachines].
  Future<UsageSummary> usage({String? period, String? machine});
  Future<UsageSummary?> keptUsage();

  /// The web console's https address, for the pages the app does not show itself.
  Future<String> consoleUrl();

  /// What the server has beyond what every server has; an entry that needs a name not here is not shown.
  Future<Set<String>> serverFeatures();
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

  /// [source] is "files" or "folder" (one).
  Future<List<LocalFile>> filesPick([String source = 'files']);

  /// With [accessMode], [people] and [lifetimeHours] ([machineInboxShare]) it ends in one link to them ([Transfer.link]), with or
  /// without a screen; more than one link takes is refused before it is sent.
  Future<String> filesSend(
    String machineId,
    List<LocalFile> files, {
    String? accessMode,
    String? people,
    int? lifetimeHours,
  });

  /// The account's other phones signed in with the app.
  Future<List<Phone>> phones();

  /// [filesSend] to one of [phones]: the files wait on one of the account's machines until it collects them.
  Future<String> filesSendToPhone(String phoneId, List<LocalFile> files);

  /// [filesSend] to computers that are offline, one transfer each: one of the account's machines gets the files once and
  /// sends them on, to storage or to a machine that keeps them.
  Future<List<String>> filesSendLater(
    List<String> machineIds,
    List<LocalFile> files,
  );

  /// What would keep files for these computers while they are offline; [carrierId] is the machine that sends them,
  /// '' for files of this device.
  Future<List<Keeper>> filesKeepers(
    List<String> machineIds, {
    String carrierId = '',
  });
  Future<void> filesCancel(String transferId);

  /// [accessMode], [people] and [lifetimeHours] are a share's new choices; once its link is made, it keeps its own.
  Future<void> filesRetry(
    String transferId, {
    String? accessMode,
    String? people,
    int? lifetimeHours,
  });

  Future<InboxList> inboxList();
  Future<void> inboxOpen(String id);

  /// Android's share sheet with these files; a folder among them gives the files in it.
  Future<void> inboxShare(List<String> ids);

  /// One level of a received folder, folders first.
  Future<List<InboxFile>> inboxFolder(String id);

  /// Received files and folders as ones picked on this phone, to send them on.
  Future<List<LocalFile>> inboxLocalFiles(List<String> ids);

  /// Offers [text] (a share link) to another app, in Android's share sheet.
  Future<void> shareLink(String text);
  Future<void> inboxDelete(String id);

  /// Tries again to save the received files that are still only in the app; Android 8-9 first ask for storage.
  Future<void> inboxSaveAgain();

  /// The newest files in a machine's Inbox; [q] narrows by name. Throws `machine_offline`, `machine_unavailable` (connected, no route) or `machine_update_required`.
  Future<RemoteInbox> machineInbox(String machineId, {String q = ''});

  /// Starts copying one Inbox file to this device; progress comes as `transfer` events (`incoming`).
  /// [folder]: [fileId] is a folder, copied whole and saved as `<name>.zip`. A [fileId] here and below names a file or
  /// folder at any depth of the Inbox.
  Future<String> machineInboxDownload(
    String machineId,
    String fileId,
    String name, {
    bool folder = false,
  });

  /// One level of the folder [fileId] in a machine's Inbox.
  Future<RemoteInbox> machineInboxFolder(String machineId, String fileId);
  Future<DeleteResult> machineInboxDelete(
    String machineId,
    List<String> fileIds,
  );

  /// Has the machine send files and folders to [destinationId] itself; with [sendId], says how far they are.
  /// [holderId] is the machine that keeps them for an offline computer, [phone] says [destinationId] is another phone
  /// of the account; both on every ask.
  Future<InboxSends> machineInboxSend(
    String machineId,
    List<String> fileIds,
    String destinationId, {
    String sendId = '',
    String holderId = '',
    bool phone = false,
  });

  Future<ShareRules> shareRules();

  /// One link that anyone (`public`), only the signed-in owner (`private`) or the `team` can open, for [lifetimeHours] hours.
  /// [people], emails and *@domain, can open a private one too, after signing in.
  /// [bytes] is how large the files are together, as far as the list says.
  Future<ShareLink> machineInboxShare(
    String machineId,
    List<String> fileIds, {
    required int bytes,
    required String accessMode,
    String? people,
    required int lifetimeHours,
  });

  Future<List<FileRequest>> teamRequests();

  /// [approve] false declines. Throws `conflict` when the request changed meanwhile.
  Future<void> teamDecide(String requestId, bool approve, int generation);

  /// Teams asking to sync their config to the person's own machines, whichever workspace is selected.
  Future<List<ConfigTeamSyncRequest>> configTeamRequests();

  /// Answers a team's config sync request. Throws `conflict` when the request changed meanwhile.
  Future<void> answerConfigTeamRequest(
    String machineId,
    String repositoryId, {
    required bool accept,
  });

  /// Whether config sync is on for the person's own machine and its assignment version.
  Future<({bool syncing, int version})> configSyncStatus(String machineId);

  /// Stops config sync on the person's own machine using its assignment [expectedVersion].
  Future<void> stopConfigSync(String machineId, int expectedVersion);

  /// Takes back a send that waits, for a phone with [phoneId].
  Future<void> teamCancel(String requestId, {String? phoneId});
  Future<List<ServerTransfer>> teamTransfers();

  /// The file names of listed requests and transfers, by id, from the user's own machines. One whose machine did not
  /// answer is absent.
  Future<Map<String, FileNames>> teamFiles(List<String> ids);
  Future<TransferMode> transferMode();
  Future<TransferMode> setTransferMode(TransferMode mode);

  /// The account's default terminal theme: a theme's id or 'automatic'.
  Future<String> terminalTheme();
  Future<void> setTerminalTheme(String id);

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

  /// The core's revision and the server's privacy policy address (`about.info`).
  Future<AboutInfo> aboutInfo();

  /// Sends the redacted diagnostic bundle to support and returns its support reference (`report.send`). Throws
  /// `signed_out`, `network` or `internal` with a sentence to show.
  Future<String> sendReport();

  /// Notification and battery state from Android (`permissions.status`).
  Future<SystemPermissions> permissions();

  /// Opens one of Android's own settings pages for this app (`settings.open`).
  Future<void> openSystemSettings(SystemSettingsPage page);

  /// The folder received files are saved to: its name, or null for
  /// Downloads/Paperboat.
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

enum ScreenProtection {
  off,

  /// Out of screenshots, screen recordings and recents (a sign-in code).
  secure,

  /// Out of the recents list; screenshots stay the user's choice (Android
  /// 13+; earlier versions have only [secure]). For the terminal.
  recents,
}
