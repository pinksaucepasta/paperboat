import 'dart:async';

import 'package:flutter/foundation.dart';

import '../core/core.dart';
import '../core/files_models.dart';
import 'errors.dart' as errors;
import 'machines_model.dart';

/// One machine's Inbox as the console lists it: the newest files, narrowed by a search.
class RemoteInboxModel extends ChangeNotifier {
  RemoteInboxModel(this._core, this.machineId);

  final Core _core;
  final String machineId;

  /// The core ends a listing at 30 s; this is the app's own backstop, so no call that never returns leaves the rows loading.
  static const loadTimeout = Duration(seconds: 45);

  LoadState state = LoadState.loading;
  RemoteInbox inbox = RemoteInbox.empty;
  String? error;
  String errorCode = '';
  String query = '';

  /// The files and folders picked to share, send or delete together.
  final selected = <String>{};
  int _load = 0;
  bool _busy = false;

  Future<void> load({String? query}) async {
    // The screen's poll or a Retry while a load is out would only restart that load's clock, and a call that never
    // returns would then never reach loadTimeout.
    if (query == null && _busy) return;
    if (query != null) this.query = query;
    final mine = ++_load;
    _busy = true;
    try {
      final list = await _core
          .machineInbox(machineId, q: this.query)
          .timeout(loadTimeout);
      if (mine != _load) return;
      inbox = list;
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

  Future<DeleteResult> delete(List<String> ids) async {
    final result = await _core.machineInboxDelete(machineId, ids);
    final gone = result.deleted.toSet();
    selected.removeAll(gone);
    inbox = RemoteInbox(
      [
        for (final f in inbox.items)
          if (!gone.contains(f.id)) f,
      ],
      total: inbox.total - gone.length,
      truncated: inbox.truncated,
    );
    notifyListeners();
    return result;
  }
}
