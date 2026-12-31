import 'dart:async';

import 'package:flutter/foundation.dart';

import '../core/core.dart';
import '../core/models.dart';
import 'errors.dart';

enum LoadState { loading, ready, failed }

/// The machine list. Silent refreshes keep what is on screen.
class MachinesModel extends ChangeNotifier {
  MachinesModel(this._core, this._workspace, this._account);

  final Core _core;

  /// The id of the workspace the app shows, null when it is not known.
  final String? Function() _workspace;

  /// The signed-in account's id, null when it is not known: who owns a machine is judged against it.
  final String? Function() _account;
  LoadState state = LoadState.loading;

  /// Every machine, phones included, in the server's order: online first, then by name.
  List<Machine> all = const [];

  /// The computers among them: what can host a terminal, a port or an Inbox.
  List<Machine> machines = const [];
  String? localDomain;
  String? refusedDomain;
  String? error;
  Future<void>? _inFlight;

  /// The machines on screen are the ones the device kept, not yet read again.
  bool _fromKept = false;

  void _show(MachineList list) {
    all = list.machines;
    machines = [
      for (final m in all)
        if (m.phone == null) m,
    ];
    localDomain = list.localDomain;
    refusedDomain = list.refusedDomain;
    state = LoadState.ready;
  }

  /// One of the person's own machines is online and takes files: it can take what is for a phone.
  /// Own is not shared with you and not a team's: the person's own machine shared into a team still holds.
  bool get canHold => machines.any(
    (m) => m.filesReady && !m.sharedWithYou(_account()) && !m.teamOwned,
  );

  /// A machine can take what is for the offline computer [to]: one of the person's own, or a team's they manage. The
  /// server lets a team's machine keep nothing for the person's own computer.
  bool canCarry(Machine to) =>
      canHold ||
      (to.teamOwned || to.sharedWithYou(_account())) &&
          machines.any((m) => m.filesReady && m.teamOwned && m.canManage);

  /// The list is the server's: a machine it lacks is not in this workspace.
  bool get read => state == LoadState.ready && !_fromKept;

  Machine? byId(String id) {
    for (final m in all) {
      if (m.id == id) return m;
    }
    return null;
  }

  /// Counts [clear]s: an answer, or a failure, of a load that began before one belongs to a workspace no longer shown.
  int _epoch = 0;

  /// A load was asked for while one ran: it may have read before the change that asked.
  bool _again = false;

  Future<void> load({bool silent = false}) {
    final running = _inFlight;
    if (running != null) {
      _again = true;
      return running;
    }
    late final Future<void> started;
    started = _loadUpToDate(silent).whenComplete(() {
      if (identical(_inFlight, started)) _inFlight = null;
    });
    return _inFlight = started;
  }

  Future<void> _loadUpToDate(bool silent) async {
    final epoch = _epoch;
    do {
      _again = false;
      await _load(silent);
      silent = true;
    } while (_again && epoch == _epoch);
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
      _show(list);
      _fromKept = false;
      error = null;
    } catch (e) {
      // The same for a failure; `conflict` is the core saying the workspace changed meanwhile: the load that the
      // switch starts covers it.
      if (epoch != _epoch || errorCode(e) == 'conflict') return;
      // Offline at start: the machines the device kept stay (the offline banner says why they may be old).
      if (_fromKept && state == LoadState.ready) return;
      // Maintenance is said across the top; the list stays, also after a pull to refresh.
      if (errorCode(e) == 'maintenance' && state == LoadState.ready) return;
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
    _show(kept);
    _fromKept = true;
    notifyListeners();
  }

  void clear() {
    _epoch++;
    _inFlight = null; // a load still on its way is the old workspace's: the next one starts fresh
    _fromKept = false;
    all = machines = const [];
    localDomain = refusedDomain = null;
    error = null;
    state = LoadState.loading;
    notifyListeners();
  }
}
