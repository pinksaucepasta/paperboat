import 'package:flutter/foundation.dart';

import '../core/core.dart';
import '../core/models.dart';
import 'errors.dart';

enum LoadState { loading, ready, failed }

/// The machine list. Silent refreshes keep what is on screen.
class MachinesModel extends ChangeNotifier {
  MachinesModel(this._core);

  final Core _core;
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
    machines = const [];
    localDomain = null;
    error = null;
    state = LoadState.loading;
    notifyListeners();
  }
}
