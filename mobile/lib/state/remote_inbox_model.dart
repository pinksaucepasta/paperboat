import 'dart:async';

import 'package:flutter/foundation.dart';

import '../core/core.dart';
import '../core/files_models.dart';
import 'errors.dart' as errors;
import 'machines_model.dart';

/// One listing with ticks: a machine's Inbox as the console lists it (the newest files, narrowed by a search), one
/// folder in it ([folderId]), or a folder received on this phone ([machineId] null).
class ListingModel extends ChangeNotifier {
  ListingModel(this._core, this.machineId, {this.folderId});

  final Core _core;
  final String? machineId;
  final String? folderId;

  /// The core ends a listing at 30 s; this is the app's own backstop, so no call that never returns leaves the rows loading.
  static const loadTimeout = Duration(seconds: 45);

  LoadState state = LoadState.loading;
  RemoteInbox _inbox = RemoteInbox.empty;
  final _hidden = <String>{};

  /// The listing without the files whose delete can still be undone.
  RemoteInbox get inbox => _without(_hidden);
  String? error;
  String errorCode = '';
  String query = '';

  /// The files and folders picked to share, send or delete together.
  final selected = <String>{};
  int _load = 0;
  bool _busy = false;

  Future<RemoteInbox> _list() async {
    final machine = machineId, folder = folderId;
    if (machine == null) {
      final files = await _core.inboxFolder(folder!);
      return RemoteInbox([
        for (final f in files) RemoteFile.received(f),
      ], total: files.length);
    }
    return folder == null
        ? _core.machineInbox(machine, q: query)
        : _core.machineInboxFolder(machine, folder);
  }

  Future<void> load({String? query}) async {
    // The screen's poll or a Retry while a load is out would only restart that load's clock, and a call that never
    // returns would then never reach loadTimeout.
    if (query == null && _busy) return;
    if (query != null) this.query = query;
    final mine = ++_load;
    _busy = true;
    try {
      final list = await _list().timeout(loadTimeout);
      if (mine != _load) return;
      _inbox = list;
      selected.retainAll({for (final f in list.items) f.id});
      state = LoadState.ready;
      error = null;
      errorCode = '';
    } catch (e) {
      if (mine != _load) return;
      if (state != LoadState.ready) state = LoadState.failed;
      error = e is TimeoutException
          ? 'Paperboat could not read this machine’s Inbox: it got no answer. Check that the machine is online, then try again.'
          : errors.errorText(e);
      errorCode = errors.errorCode(e);
    }
    _busy = false;
    notifyListeners();
  }

  void toggle(String id) {
    if (!selected.remove(id)) selected.add(id);
    notifyListeners();
  }

  void clearSelection() {
    selected.clear();
    notifyListeners();
  }

  /// The deletes that can still be undone, or are under way; null when there is none.
  Future<void>? pendingDeletes;

  /// Keeps [delete] in [pendingDeletes] until it has ended, undone or done.
  void waitFor(Future<void> delete) {
    final earlier = pendingDeletes;
    late final Future<void> all;
    all = Future.wait([?earlier, delete]).whenComplete(() {
      if (identical(pendingDeletes, all)) pendingDeletes = null;
    });
    pendingDeletes = all;
  }

  /// Hides files while their delete can still be undone.
  void hide(Iterable<String> ids) {
    _hidden.addAll(ids);
    selected.removeAll(ids);
    notifyListeners();
  }

  void unhide(Iterable<String> ids) {
    _hidden.removeAll(ids);
    notifyListeners();
  }

  RemoteInbox _without(Set<String> gone) {
    final items = [
      for (final f in _inbox.items)
        if (!gone.contains(f.id)) f,
    ];
    return RemoteInbox(
      items,
      total: _inbox.total - (_inbox.items.length - items.length),
      truncated: _inbox.truncated,
      leftOut: _inbox.leftOut,
    );
  }

  Future<DeleteResult> _deleteHere(List<String> ids) async {
    final deleted = <String>[];
    final failed = <({String id, String code, String message})>[];
    for (final id in ids) {
      try {
        await _core.inboxDelete(id);
        deleted.add(id);
      } catch (e) {
        failed.add((
          id: id,
          code: errors.errorCode(e),
          message: errors.errorText(e),
        ));
      }
    }
    return DeleteResult(deleted, failed);
  }

  /// Deletes hidden files for good; one that could not be deleted shows again.
  Future<DeleteResult> delete(List<String> ids) async {
    final machine = machineId;
    try {
      final result = machine == null
          ? await _deleteHere(ids)
          : await _core.machineInboxDelete(machine, ids);
      _inbox = _without(result.deleted.toSet());
      return result;
    } finally {
      unhide(ids);
    }
  }
}
