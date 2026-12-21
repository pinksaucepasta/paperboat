import 'dart:async';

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

  /// The machines on screen are the ones the device kept, not yet read again.
  bool _fromKept = false;

  Machine? byId(String id) {
    for (final m in machines) {
      if (m.id == id) return m;
    }
    return null;
  }

  /// Counts [clear]s: an answer, or a failure, of a load that began before one belongs to a workspace no longer shown.
  int _epoch = 0;

  Future<void> load({bool silent = false}) {
    final running = _inFlight;
    if (running != null) return running;
    late final Future<void> started;
    started = _load(silent).whenComplete(() {
      if (identical(_inFlight, started)) _inFlight = null;
    });
    return _inFlight = started;
  }

  Future<void> _load(bool silent) async {
    final epoch = _epoch;
    if (!silent && state != LoadState.ready) {
      state = LoadState.loading;
      notifyListeners();
      unawaited(_showKept(epoch));
    }
    try {
      final list = await _core.machines();
      // A reply that left before a switch of workspace and came after it: its machines are not the ones shown.
      final shown = _workspace();
      if (epoch != _epoch ||
          (shown != null &&
              list.workspace != null &&
              list.workspace != shown)) {
        return;
      }
      machines = list.machines;
      localDomain = list.localDomain;
      state = LoadState.ready;
      _fromKept = false;
      error = null;
    } catch (e) {
      // The same for a failure; `conflict` is the core saying the workspace changed meanwhile: the load that the
      // switch starts covers it.
      if (epoch != _epoch || errorCode(e) == 'conflict') return;
      // Offline at start: the machines the device kept stay (the offline banner says why they may be old).
      if (_fromKept && state == LoadState.ready) return;
      if (!silent || state != LoadState.ready) {
        state = LoadState.failed;
        error = errorText(e);
      }
    }
    notifyListeners();
  }

  /// Shows the list the device kept while the first read is on its way, so the app opens on its machines. The read
  /// replaces it; a failure leaves it.
  Future<void> _showKept(int epoch) async {
    final MachineList? kept;
    try {
      kept = await _core.cachedMachines();
    } catch (_) {
      return;
    }
    if (kept == null || epoch != _epoch || state != LoadState.loading) return;
    machines = kept.machines;
    localDomain = kept.localDomain;
    state = LoadState.ready;
    _fromKept = true;
    notifyListeners();
  }

  void clear() {
    _epoch++;
    _inFlight = null; // a load still on its way is the old workspace's: the next one starts fresh
    _fromKept = false;
    machines = const [];
    localDomain = null;
    error = null;
    state = LoadState.loading;
    notifyListeners();
  }
}
