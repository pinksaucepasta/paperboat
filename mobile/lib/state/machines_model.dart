import 'package:flutter/foundation.dart';

import '../core/core.dart';
import '../core/models.dart';
import 'errors.dart';

enum LoadState { loading, ready, failed }

/// The machine list. Silent refreshes keep what is on screen.
class MachinesModel extends ChangeNotifier {
  MachinesModel(this._core, this._workspace);

  final Core _core;

  /// The id of the workspace the app shows, null when it is not known.
  final String? Function() _workspace;
  LoadState state = LoadState.loading;
  List<Machine> machines = const [];
  String? localDomain;
  String? error;
  Future<void>? _inFlight;

  Machine? byId(String id) {
    for (final m in machines) {
      if (m.id == id) return m;
    }
    return null;
  }

  Future<void> load({bool silent = false}) =>
      _inFlight ??= _load(silent).whenComplete(() => _inFlight = null);

  Future<void> _load(bool silent) async {
    if (!silent && state != LoadState.ready) {
      state = LoadState.loading;
      notifyListeners();
    }
    try {
      final list = await _core.machines();
      // A reply that left before a switch of workspace and came after it: its machines are not the ones shown.
      final shown = _workspace();
      if (shown != null && list.workspace != null && list.workspace != shown) {
        return;
      }
      machines = list.machines;
      localDomain = list.localDomain;
      state = LoadState.ready;
      error = null;
    } catch (e) {
      if (!silent || state != LoadState.ready) {
        state = LoadState.failed;
        error = errorText(e);
      }
    }
    notifyListeners();
  }

  void clear() {
    _inFlight = null; // a load still on its way is the old workspace's: the next one starts fresh
    machines = const [];
    localDomain = null;
    error = null;
    state = LoadState.loading;
    notifyListeners();
  }
}
