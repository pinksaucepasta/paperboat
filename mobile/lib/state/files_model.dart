import 'dart:async';

import 'package:flutter/foundation.dart';

import '../core/core.dart';
import '../core/files_models.dart';
import '../core/models.dart';
import '../theme/motion.dart';
import 'errors.dart';
import 'machines_model.dart';
import 'remote_inbox_model.dart';
import 'settings.dart';

/// Transfers to machines and phones, the inbox, and files shared into the app that wait for a machine.
class FilesModel extends ChangeNotifier {
  FilesModel(this._core, this._haptics, this._settings);

  final Core _core;
  final Haptics _haptics;
  final Settings _settings;

  /// What the Files entry counts: requests that wait for an answer and files received since the page was last open.
  int get waiting {
    final seen = _settings.filesSeen;
    return requests.length +
        configRequests.length +
        inbox.where((f) {
          final at = f.receivedAt;
          return at != null && (seen == null || at.isAfter(seen));
        }).length;
  }

  /// The person is looking at the Files page: nothing on it is new any more.
  void markSeen() {
    var newest = _settings.filesSeen;
    for (final f in _inbox) {
      final at = f.receivedAt;
      if (at != null && (newest == null || at.isAfter(newest))) newest = at;
    }
    if (newest != null && newest != _settings.filesSeen) {
      _settings.setFilesSeen(newest);
      notifyListeners();
    }
  }

  /// Newest first.
  List<Transfer> transfers = const [];
  LoadState inboxState = LoadState.loading;
  List<InboxFile> _inbox = const [];
  bool receiving = false;
  String? inboxError;

  /// Why receiving files failed, as the core says it; null when it did not.
  String? receiveError;

  /// Received files that are still only in the app, and why.
  Unsaved? unsaved;
  List<LocalFile> incoming = const [];
  final Set<String> _hidden = {};

  /// The inbox without the files whose delete can still be undone.
  List<InboxFile> get inbox => [
    for (final f in _inbox)
      if (!_hidden.contains(f.id)) f,
  ];

  /// What the Inbox search box holds; [inboxMatches] is [inbox] narrowed by it (name or sending machine).
  String inboxQuery = '';

  List<InboxFile> get inboxMatches {
    final q = inboxQuery.trim().toLowerCase();
    if (q.isEmpty) return inbox;
    return [
      for (final f in inbox)
        if ('${f.name} ${f.fromMachine ?? ''}'.toLowerCase().contains(q)) f,
    ];
  }

  void searchInbox(String query) {
    inboxQuery = query;
    notifyListeners();
  }

  /// Counts reads of the Inbox: an answer overtaken by a later one says how things were, not how they are.
  int _inboxReads = 0;

  Future<void> loadInbox() async {
    final read = ++_inboxReads;
    try {
      final list = await _core.inboxList();
      if (read != _inboxReads) return;
      _inbox = list.files;
      picked.retainAll({for (final f in list.files) f.id});
      receiving = list.receiving;
      receiveError = list.error;
      unsaved = list.unsaved;
      inboxState = LoadState.ready;
      inboxError = null;
    } catch (e) {
      if (read != _inboxReads) return;
      if (inboxState != LoadState.ready) {
        inboxState = LoadState.failed;
        inboxError = errorText(e);
      }
    }
    notifyListeners();
  }

  /// Files shared into the app before it was ready to show them.
  Future<void> loadPending() async {
    try {
      addIncoming(await _core.sharePending());
    } catch (_) {
      // Nothing was shared; the share event covers later files.
    }
  }

  void addIncoming(List<LocalFile> files) {
    if (files.isEmpty) return;
    incoming = [...incoming, ...files];
    notifyListeners();
  }

  /// Hands the waiting files to the caller and clears them.
  List<LocalFile> takeIncoming() {
    final files = incoming;
    incoming = const [];
    return files;
  }

  Future<List<LocalFile>> pick([String source = 'files']) =>
      _core.filesPick(source);

  /// The id of the transfer it started.
  Future<String> send(Machine machine, List<LocalFile> files) async {
    final id = await _core.filesSend(machine.id, files);
    _started(id, files, machineId: machine.id);
    return id;
  }

  /// [send] that ends in one link to the files, on the transfer.
  Future<String> sendToShare(
    String machineId,
    List<LocalFile> files, {
    required String accessMode,
    String? people,
    required int lifetimeHours,
  }) async {
    final id = await _core.filesSend(
      machineId,
      files,
      accessMode: accessMode,
      people: people,
      lifetimeHours: lifetimeHours,
    );
    _started(id, files, machineId: machineId);
    return id;
  }

  Future<ShareRules> shareRules() => _core.shareRules();

  Future<void> sendToPhone(Phone phone, List<LocalFile> files) async =>
      _started(
        await _core.filesSendToPhone(phone.id, files),
        files,
        phoneId: phone.id,
      );

  /// [send] to computers that are offline.
  Future<void> sendLater(List<Machine> machines, List<LocalFile> files) async {
    final ids = await _core.filesSendLater([
      for (final m in machines) m.id,
    ], files);
    for (final (i, id) in ids.indexed) {
      _started(id, files, machineId: machines[i].id);
    }
  }

  Future<List<Keeper>> keepers(
    List<String> machineIds, {
    String carrierId = '',
  }) => _core.filesKeepers(machineIds, carrierId: carrierId);

  void _started(
    String id,
    List<LocalFile> files, {
    String machineId = '',
    String? phoneId,
  }) {
    if (transfers.any((t) => t.id == id)) return;
    final sizes = [for (final f in files) f.size];
    onTransfer(
      Transfer(
        id: id,
        machineId: machineId,
        phoneId: phoneId,
        name: files.length == 1 ? files.first.name : countPicked(files),
        size: sizes.any((s) => s < 0) ? -1 : sizes.fold(0, (a, b) => a + b),
      ),
    );
  }

  /// The account's other phones, as last read; [phonesError] says why that read failed.
  List<Phone> phones = const [];
  String? phonesError;

  Future<void> loadPhones() async {
    final epoch = _epoch;
    try {
      final list = await _core.phones();
      if (epoch != _epoch) return;
      phones = list;
      phonesError = null;
    } catch (e) {
      if (epoch != _epoch) return;
      phonesError = errorText(e);
    }
    notifyListeners();
  }

  String phoneName(String id) =>
      phones.where((p) => p.id == id).firstOrNull?.name ?? 'an app machine';

  void onTransfer(Transfer next) {
    final saved = _whenSaved[next.id];
    if (saved != null) {
      if (next.phase == TransferPhase.done && next.inboxId != null) {
        _whenSaved.remove(next.id);
        saved(next.inboxId!);
      } else if (next.phase == TransferPhase.cancelled) {
        _whenSaved.remove(next.id);
      }
    }
    if (next.received) {
      // Received files land in the Inbox (an inbox event reloads it); they have no Cancel or Retry.
      receiving = next.active;
      if (next.phase == TransferPhase.done) _haptics.light();
      notifyListeners();
      return;
    }
    final index = transfers.indexWhere((t) => t.id == next.id);
    final wasDone = index >= 0 && transfers[index].phase == TransferPhase.done;
    if (index < 0) {
      transfers = [next, ...transfers];
    } else {
      transfers = [...transfers]..[index] = next;
    }
    if (next.phase == TransferPhase.done && !wasDone) _haptics.light();
    notifyListeners();
  }

  // Waiting for you, and the transfers between machines the server tracks.
  LoadState requestsState = LoadState.loading;
  List<FileRequest> requests = const [];
  List<ConfigTeamSyncRequest> configRequests = const [];
  List<ServerTransfer> serverTransfers = const [];

  Future<void>? _sharedLoad;

  /// Requests and transfers, together; one failing keeps what the other shows. A call while one runs is that one.
  Future<void> loadShared() {
    final running = _sharedLoad;
    if (running != null) return running;
    late final Future<void> started;
    started = _loadShared().whenComplete(() {
      if (identical(_sharedLoad, started)) _sharedLoad = null;
    });
    return _sharedLoad = started;
  }

  /// [loadShared] for something that has just changed: a load already on its way may have read before the change.
  Future<void> _reloadShared() {
    _sharedLoad = null;
    return loadShared();
  }

  /// Counts reads of them, as [_inboxReads]: one that began before a change must not undo it.
  int _sharedReads = 0;

  Future<void> _loadShared() async {
    final epoch = _epoch;
    final latest = ++_sharedReads;
    bool current() => epoch == _epoch && latest == _sharedReads;
    Future<void> read<T>(
      Future<T> Function() call,
      void Function(T) set,
      void Function() failed,
    ) async {
      try {
        final value = await call();
        if (current()) set(value);
      } catch (_) {
        if (current()) failed();
      }
    }

    await Future.wait([
      read(
        _core.teamRequests,
        (list) {
          requests = [for (final r in list) r.withFiles(_names[r.id])];
          requestsState = LoadState.ready;
        },
        () {
          if (requestsState == LoadState.loading) {
            requestsState = LoadState.failed;
          }
        },
      ),
      // The next refresh tries again; the requests are what needs an answer.
      read(
        _core.teamTransfers,
        (list) =>
            serverTransfers = [for (final t in list) t.withFiles(_names[t.id])],
        () {},
      ),
      // A failed load here keeps what is shown and never hides file requests.
      read(_core.configTeamRequests, (list) => configRequests = list, () {}),
    ]);
    if (!current()) return;
    notifyListeners();
    unawaited(_nameFiles(epoch));
  }

  /// The names the user's machines gave, by request: the rows show first, and a refresh keeps what is known.
  final _names = <String, FileNames>{};

  Future<void> _nameFiles(int epoch) async {
    final unnamed = {
      for (final r in requests)
        if (r.files.isEmpty && !r.stored) r.id,
      for (final t in serverTransfers)
        if (t.files.isEmpty) t.id,
    };
    if (unnamed.isEmpty) return;
    final Map<String, FileNames> named;
    try {
      named = await _core.teamFiles(unnamed.take(200).toList());
    } catch (_) {
      return; // the rows keep their number of files; the next refresh asks again
    }
    if (epoch != _epoch || named.isEmpty) return;
    _names.addAll(named);
    requests = [for (final r in requests) r.withFiles(_names[r.id])];
    serverTransfers = [
      for (final t in serverTransfers) t.withFiles(_names[t.id]),
    ];
    notifyListeners();
  }

  /// Counts [clear]s: an answer that left before one belongs to an account or workspace no longer shown.
  int _epoch = 0;

  /// Takes back a send that waits; the list is read again also when that failed: it may have arrived meanwhile.
  Future<void> cancelSend(ServerTransfer transfer) async {
    try {
      await _core.teamCancel(transfer.id, phoneId: transfer.phoneId);
    } finally {
      await _reloadShared();
    }
  }

  /// Approves or declines; a request that changed meanwhile is re-read so the next tap uses its new state.
  Future<void> decide(FileRequest request, {required bool approve}) async {
    try {
      await _core.teamDecide(request.id, approve, request.generation);
    } catch (_) {
      await _reloadShared();
      rethrow;
    }
    requests = [
      for (final r in requests)
        if (r.id != request.id) r,
    ];
    notifyListeners();
    unawaited(_reloadShared());
  }

  /// Accepts or declines a team's config sync request; a request that changed meanwhile is re-read.
  Future<void> answerConfigRequest(
    ConfigTeamSyncRequest request, {
    required bool accept,
  }) async {
    try {
      await _core.answerConfigTeamRequest(
        request.machineId,
        request.repositoryId,
        accept: accept,
      );
    } catch (_) {
      await _reloadShared();
      rethrow;
    }
    configRequests = [
      for (final r in configRequests)
        if (r.machineId != request.machineId ||
            r.repositoryId != request.repositoryId)
          r,
    ];
    notifyListeners();
    unawaited(_reloadShared());
  }

  // A machine's Inbox: [scope] is the one the Files page shows, null for this device's own.
  String? scope;
  final _remotes = <String, ListingModel>{};

  ListingModel remoteFor(String machineId) =>
      _remotes.putIfAbsent(machineId, () => ListingModel(_core, machineId));

  /// A folder's listing for one screen (this phone's when [machineId] is null): what is ticked there belongs to it.
  ListingModel folderOf(String? machineId, String folderId) =>
      ListingModel(_core, machineId, folderId: folderId);

  /// Ticked in this phone's Inbox.
  final picked = <String>{};

  void togglePicked(String id) {
    if (!picked.remove(id)) picked.add(id);
    notifyListeners();
  }

  void clearPicked() {
    picked.clear();
    notifyListeners();
  }

  /// Files are ticked in the shown Inbox.
  bool get selecting => scope == null
      ? picked.isNotEmpty
      : _remotes[scope]?.selected.isNotEmpty ?? false;

  void chooseScope(String? machineId) {
    picked.clear();
    _remotes[scope]?.selected.clear();
    scope = machineId;
    notifyListeners();
  }

  /// Reads the shown machine's Inbox again.
  Future<void> refreshRemote() async {
    final id = scope;
    if (id != null) await remoteFor(id).load();
  }

  final Set<String> _downloads = {};

  /// What to do with a download once it is saved (open it), by transfer id; dropped when it is cancelled.
  final Map<String, void Function(String inboxId)> _whenSaved = {};

  bool isDownload(String transferId) => _downloads.contains(transferId);

  /// Copies a machine's Inbox file to this device; it shows under Transfers, then in This device's Inbox. [whenSaved]
  /// gets the name it was saved under once it is there. A folder comes whole, as a zip.
  Future<void> download(
    String machineId,
    RemoteFile file, {
    void Function(String inboxId)? whenSaved,
  }) async {
    final id = await _core.machineInboxDownload(
      machineId,
      file.id,
      file.name,
      folder: file.folder,
    );
    _downloads.add(id);
    if (whenSaved != null) _whenSaved[id] = whenSaved;
    // Its events may have come before its id did: what they said is acted on now.
    final early = transfers.where((t) => t.id == id).firstOrNull;
    if (early != null) {
      onTransfer(early);
      return;
    }
    onTransfer(
      Transfer(
        id: id,
        machineId: machineId,
        name: file.folder ? '${file.name}.zip' : file.name,
        size: file.folder ? -1 : file.size,
        incoming: true,
      ),
    );
  }

  /// Has [machineId] send its files and folders to [destinationId], and waits for the end of it (the machine goes on
  /// when the app does not). Answers why some did not arrive, by file id: pb send's error code, `not_signed_in`, or
  /// `lost` when the machine stopped answering. [holderId] and [phone] as in [Core.machineInboxSend].
  Future<Map<String, String>> sendOn(
    String machineId,
    List<RemoteFile> files,
    String destinationId, {
    String holderId = '',
    bool phone = false,
  }) async {
    final open = {for (final f in files) f.id};
    final failed = <String, String>{};
    var answer = await _core.machineInboxSend(
      machineId,
      open.toList(),
      destinationId,
      holderId: holderId,
      phone: phone,
    );
    final sendId = answer.sendId;
    for (var silent = 0, wait = 1; ;) {
      for (final s in answer.sends) {
        switch (s.state) {
          case 'sent':
            open.remove(s.id);
          case 'failed' || 'not_signed_in':
            open.remove(s.id);
            failed[s.id] = s.state == 'failed' ? s.error : s.state;
        }
      }
      if (open.isEmpty) return failed;
      silent = answer.sends.every((s) => s.state == 'unknown') ? silent + 1 : 0;
      if (silent > 10) {
        return failed..addAll({for (final id in open) id: 'lost'});
      }
      await Future<void>.delayed(Duration(seconds: wait));
      if (wait < 5) wait++;
      try {
        answer = await _core.machineInboxSend(
          machineId,
          open.toList(),
          destinationId,
          sendId: sendId,
          holderId: holderId,
          phone: phone,
        );
      } catch (_) {
        answer = InboxSends(sendId, const []); // no answer: asked again
      }
    }
  }

  Future<ShareLink> shareLink(
    String machineId,
    List<RemoteFile> files, {
    required String accessMode,
    String? people,
    required int lifetimeHours,
  }) => _core.machineInboxShare(
    machineId,
    [for (final f in files) f.id],
    bytes: files.fold(0, (sum, f) => f.size > 0 ? sum + f.size : sum),
    accessMode: accessMode,
    people: people,
    lifetimeHours: lifetimeHours,
  );

  TransferMode? transferMode;

  Future<void> loadTransferMode() async {
    try {
      transferMode = await _core.transferMode();
      notifyListeners();
    } catch (_) {
      // Settings shows the choice as unavailable until it is read.
    }
  }

  Future<void> setTransferMode(TransferMode mode) async {
    transferMode = await _core.setTransferMode(mode);
    notifyListeners();
  }

  /// True when a transfer has ended and [clearEnded] would take it off the list.
  bool get hasEnded => transfers.any((t) => !t.active);

  void clearEnded() {
    transfers = [
      for (final t in transfers)
        if (t.active) t,
    ];
    notifyListeners();
  }

  Future<void> cancel(String id) => _core.filesCancel(id);
  Future<void> retry(
    String id, {
    String? accessMode,
    String? people,
    int? lifetimeHours,
  }) => _core.filesRetry(
    id,
    accessMode: accessMode,
    people: people,
    lifetimeHours: lifetimeHours,
  );
  Future<void> open(String id) => _core.inboxOpen(id);
  Future<void> share(List<String> ids) => _core.inboxShare(ids);
  Future<List<LocalFile>> localFiles(List<String> ids) =>
      _core.inboxLocalFiles(ids);

  /// Does what [unsaved] asks for; the Inbox reloads once the files are saved.
  Future<void> saveWaiting(Unsaved unsaved) => unsaved.fix == 'folder'
      ? _core.chooseSaveFolder()
      : _core.inboxSaveAgain();

  /// Hides a file while its delete can still be undone.
  void hide(String id) {
    _hidden.add(id);
    picked.remove(id);
    notifyListeners();
  }

  void unhide(String id) {
    _hidden.remove(id);
    notifyListeners();
  }

  /// Deletes a hidden file for good.
  Future<void> commitDelete(String id) async {
    try {
      await _core.inboxDelete(id);
      _inbox = [
        for (final f in _inbox)
          if (f.id != id) f,
      ];
    } finally {
      _hidden.remove(id);
      notifyListeners();
    }
  }

  /// Drops everything this model holds. A switch of workspace keeps what is the device's, not the workspace's: files
  /// shared into the app that wait for a machine, and the transfers (the core has cancelled those with its reason).
  void clear({bool keepDevice = false}) {
    _epoch++;
    _inboxReads++;
    _sharedLoad = null;
    if (!keepDevice) {
      transfers = const [];
      incoming = const [];
      receiveError = null;
      phones = const []; // the account's, whatever the workspace
    }
    phonesError = null;
    inboxError = null;
    _inbox = const [];
    inboxQuery = '';
    _hidden.clear();
    picked.clear();
    _downloads.clear();
    _whenSaved.clear();
    requests = const [];
    configRequests = const [];
    serverTransfers = const [];
    _names.clear();
    requestsState = LoadState.loading;
    scope = null;
    _remotes.clear();
    transferMode = null;
    inboxState = LoadState.loading;
    receiving = false;
    notifyListeners();
  }
}
