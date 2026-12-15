import 'package:flutter/foundation.dart';

import '../core/core.dart';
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
    if (next.incoming) {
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
    inboxState = LoadState.loading;
    receiving = false;
    notifyListeners();
  }
}
