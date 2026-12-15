import 'dart:async';

import 'package:flutter/foundation.dart';

import '../core/core.dart';
import '../core/files_models.dart';
import '../core/models.dart';
import '../theme/motion.dart';
import 'errors.dart';
import 'machines_model.dart';

/// Transfers to machines, the inbox, and files shared into the app that wait for a machine.
class FilesModel extends ChangeNotifier {
  FilesModel(this._core, this._haptics);

  final Core _core;
  final Haptics _haptics;

  /// Newest first.
  List<Transfer> transfers = const [];
  LoadState inboxState = LoadState.loading;
  List<InboxFile> _inbox = const [];
  bool receiving = false;
  String? inboxError;

  /// Why receiving files failed, as the core says it; null when it did not.
  String? receiveError;
  List<LocalFile> incoming = const [];
  final Set<String> _hidden = {};

  /// The inbox without the files whose delete can still be undone.
  List<InboxFile> get inbox => [
    for (final f in _inbox)
      if (!_hidden.contains(f.id)) f,
  ];

  Future<void> loadInbox() async {
    try {
      final list = await _core.inboxList();
      _inbox = list.files;
      receiving = list.receiving;
      receiveError = list.error;
      inboxState = LoadState.ready;
      inboxError = null;
    } catch (e) {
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

  Future<List<LocalFile>> pick() => _core.filesPick();

  Future<void> send(Machine machine, List<LocalFile> files) async {
    final id = await _core.filesSend(machine.id, files);
    if (transfers.any((t) => t.id == id)) return;
    final sizes = [for (final f in files) f.size];
    onTransfer(
      Transfer(
        id: id,
        machineId: machine.id,
        name: files.length == 1 ? files.first.name : '${files.length} files',
        size: sizes.any((s) => s < 0) ? -1 : sizes.fold(0, (a, b) => a + b),
      ),
    );
  }

  void onTransfer(Transfer next) {
    if (next.incoming && !_downloads.contains(next.id)) {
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
  List<ServerTransfer> serverTransfers = const [];

  /// Requests, then transfers; one failing keeps what the other shows.
  Future<void> loadShared() async {
    try {
      requests = await _core.teamRequests();
      requestsState = LoadState.ready;
    } catch (e) {
      if (requestsState != LoadState.ready) requestsState = LoadState.failed;
    }
    try {
      serverTransfers = await _core.teamTransfers();
    } catch (_) {
      // The next refresh tries again; the requests above are what needs an answer.
    }
    notifyListeners();
  }

  /// Approves or declines; a request that changed meanwhile is re-read so the next tap uses its new state.
  Future<void> decide(FileRequest request, {required bool approve}) async {
    try {
      await _core.teamDecide(request.id, approve, request.generation);
    } catch (_) {
      await loadShared();
      rethrow;
    }
    requests = [
      for (final r in requests)
        if (r.id != request.id) r,
    ];
    notifyListeners();
    unawaited(loadShared());
  }

  // A machine's Inbox: [scope] is its id, null for this device's own.
  String? scope;
  LoadState remoteState = LoadState.loading;
  RemoteInbox remote = RemoteInbox.empty;
  String? remoteError;
  String remoteErrorCode = '';
  String remoteQuery = '';
  int _remoteLoad = 0;
  final Set<String> _downloads = {};

  void chooseScope(String? machineId) {
    scope = machineId;
    remote = RemoteInbox.empty;
    remoteQuery = '';
    remoteState = LoadState.loading;
    notifyListeners();
    unawaited(loadRemote());
  }

  Future<void> loadRemote({String? query}) async {
    final id = scope;
    if (id == null) return;
    if (query != null) remoteQuery = query;
    final mine = ++_remoteLoad;
    try {
      final list = await _core.machineInbox(id, q: remoteQuery);
      if (mine != _remoteLoad) return;
      remote = list;
      remoteState = LoadState.ready;
      remoteError = null;
      remoteErrorCode = '';
    } catch (e) {
      if (mine != _remoteLoad) return;
      if (remoteState != LoadState.ready) remoteState = LoadState.failed;
      remoteError = errorText(e);
      remoteErrorCode = errorCode(e);
    }
    notifyListeners();
  }

  bool isDownload(String transferId) => _downloads.contains(transferId);

  /// Copies a machine's Inbox file to this device; it shows under Transfers, then in This device's Inbox.
  Future<void> download(String machineId, RemoteFile file) async {
    final id = await _core.machineInboxDownload(machineId, file.id, file.name);
    _downloads.add(id);
    if (transfers.any((t) => t.id == id)) return;
    onTransfer(
      Transfer(
        id: id,
        machineId: machineId,
        name: file.name,
        size: file.size,
        incoming: true,
      ),
    );
  }

  Future<DeleteResult> deleteRemote(List<String> ids) async {
    final result = await _core.machineInboxDelete(scope!, ids);
    final gone = result.deleted.toSet();
    remote = RemoteInbox(
      [
        for (final f in remote.items)
          if (!gone.contains(f.id)) f,
      ],
      total: remote.total - gone.length,
      truncated: remote.truncated,
    );
    notifyListeners();
    return result;
  }

  Future<ShareLink> shareLink(
    RemoteFile file, {
    required String accessMode,
    required int lifetimeHours,
  }) => _core.machineInboxShare(
    scope!,
    file.id,
    accessMode: accessMode,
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

  Future<void> cancel(String id) => _core.filesCancel(id);
  Future<void> retry(String id) => _core.filesRetry(id);
  Future<void> open(String id) => _core.inboxOpen(id);
  Future<void> share(String id) => _core.inboxShare(id);

  /// Hides a file while its delete can still be undone.
  void hide(String id) {
    _hidden.add(id);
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

  void clear() {
    transfers = const [];
    _inbox = const [];
    incoming = const [];
    _hidden.clear();
    _downloads.clear();
    requests = const [];
    serverTransfers = const [];
    requestsState = LoadState.loading;
    scope = null;
    remote = RemoteInbox.empty;
    remoteState = LoadState.loading;
    transferMode = null;
    inboxState = LoadState.loading;
    receiving = false;
    notifyListeners();
  }
}
