import 'dart:async';

import 'package:flutter/foundation.dart';

import '../core/core.dart';
import '../core/events.dart';
import '../core/models.dart';

/// One open terminal session on a machine. The native model for [handle] outlives the screen.
class TerminalTab {
  TerminalTab({
    required this.handle,
    required this.machineId,
    required this.sessionId,
    required this.name,
  });

  final String handle;
  final String machineId;
  final String sessionId;

  /// Empty until known: a resumed session is opened without its name, which the hub reads afterwards.
  String name;
  TerminalPhase phase = TerminalPhase.connecting;
  String? message;

  /// The carrier while attached, as the core reports it; null when it did not say.
  ConnectionPath? path;
}

/// Every terminal the person has open, kept across navigation.
class TerminalHub extends ChangeNotifier {
  TerminalHub(this._core);

  final Core _core;
  final List<TerminalTab> _tabs = [];
  final Map<String, String> _selected = {};

  List<TerminalTab> get tabs => List.unmodifiable(_tabs);

  List<TerminalTab> tabsFor(String machineId) => [
    for (final t in _tabs)
      if (t.machineId == machineId) t,
  ];

  TerminalTab? selectedFor(String machineId) {
    final tabs = tabsFor(machineId);
    for (final t in tabs) {
      if (t.handle == _selected[machineId]) return t;
    }
    return tabs.isEmpty ? null : tabs.last;
  }

  bool isOpen(String machineId, String sessionId) =>
      _tabs.any((t) => t.machineId == machineId && t.sessionId == sessionId);

  void select(String machineId, String handle) {
    _selected[machineId] = handle;
    notifyListeners();
  }

  /// The session to resume when a machine is opened without choosing one: the newest running there, or null when
  /// none runs (or the list cannot be read), which starts a new one.
  Future<String?> resumable(String machineId) async {
    try {
      final sessions = await _core.terminalSessions(machineId);
      if (sessions.isEmpty) return null;
      var newest = sessions.last;
      for (final s in sessions) {
        final at = s.createdAt;
        final best = newest.createdAt;
        if (at != null && (best == null || at.isAfter(best))) newest = s;
      }
      return newest.id;
    } catch (_) {
      return null;
    }
  }

  /// Opens a session, or selects it when it is already open on this device.
  Future<TerminalTab> open(Machine machine, {String? sessionId}) async {
    if (sessionId != null) {
      for (final t in _tabs) {
        if (t.machineId == machine.id && t.sessionId == sessionId) {
          select(machine.id, t.handle);
          return t;
        }
      }
    }
    final opened = await _core.terminalOpen(machine.id, sessionId: sessionId);
    final tab = TerminalTab(
      handle: opened.handle,
      machineId: machine.id,
      sessionId: opened.sessionId,
      name: opened.sessionName,
    );
    _tabs.add(tab);
    select(machine.id, tab.handle);
    // Any tab on this machine still unnamed gets its name now; it is never left at its first, empty width.
    for (final t in tabsFor(machine.id)) {
      if (t.name.isEmpty) unawaited(_resolveName(t));
    }
    return tab;
  }

  Future<void> _resolveName(TerminalTab tab) async {
    try {
      for (final s in await _core.terminalSessions(tab.machineId)) {
        if (s.id == tab.sessionId && s.name.isNotEmpty) {
          tab.name = s.name;
          notifyListeners();
          return;
        }
      }
    } catch (_) {
      // The tab shows "Terminal" until the next open asks again.
    }
  }

  void onEvent(TerminalEvent event) {
    for (final t in _tabs) {
      if (t.handle != event.handle) continue;
      t.phase = event.phase;
      t.message = event.message;
      t.path = event.path;
      notifyListeners();
      return;
    }
  }

  Future<void> reconnect(String handle) {
    _setPhase(handle, TerminalPhase.reconnecting);
    return _core.terminalReconnect(handle);
  }

  /// Asks every terminal that is not attached to reconnect, when the app returns to the foreground.
  void reconnectLost() {
    for (final t in List.of(_tabs)) {
      if (t.phase != TerminalPhase.attached) {
        reconnect(t.handle).catchError((Object _) {});
      }
    }
  }

  /// Detaches the tab; the session keeps running on the machine.
  Future<void> close(String handle) => _drop(handle, _core.terminalClose);

  /// Ends the session on the machine.
  Future<void> end(String handle) => _drop(handle, _core.terminalEnd);

  Future<void> input(String handle, Uint8List data) =>
      _core.terminalInput(handle, data);

  Future<void> _drop(String handle, Future<void> Function(String) call) async {
    _tabs.removeWhere((t) => t.handle == handle);
    notifyListeners();
    await call(handle);
  }

  void _setPhase(String handle, TerminalPhase phase) {
    for (final t in _tabs) {
      if (t.handle == handle) t.phase = phase;
    }
    notifyListeners();
  }

  void clear() {
    _tabs.clear();
    _selected.clear();
    notifyListeners();
  }
}
