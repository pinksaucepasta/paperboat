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
    this.named = false,
  });

  final String handle;
  final String machineId;
  final String sessionId;

  /// Empty until known: a resumed session is opened without its name, which the hub reads afterwards.
  String name;

  /// A person chose [name].
  bool named;

  /// What its machine says it shows now.
  TerminalDetails? shows;

  /// What the tab says.
  String get label {
    final text = terminalLabel(name, named: named, shows: shows);
    return text.isEmpty ? 'Terminal' : text;
  }

  TerminalPhase phase = TerminalPhase.connecting;
  String? message;

  /// While a silent link is kept: when the machine was last heard. [message] then ends with a count up from it.
  DateTime? lastContact;
  String? _reason;
  int _events = 0;

  /// The carrier while attached, as the core reports it; null when it did not say.
  ConnectionPath? path;
}

/// Every terminal the person has open, kept across navigation.
class TerminalHub extends ChangeNotifier {
  TerminalHub(this._core);

  final Core _core;
  final List<TerminalTab> _tabs = [];
  final Map<String, String> _selected = {};
  Timer? _contactTicker;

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
  Future<TerminalSession?> resumable(String machineId) async {
    try {
      final sessions = await _core.terminalSessions(machineId);
      if (sessions.isEmpty) return null;
      var newest = sessions.last;
      for (final s in sessions) {
        final at = s.createdAt;
        final best = newest.createdAt;
        if (at != null && (best == null || at.isAfter(best))) newest = s;
      }
      return newest;
    } catch (_) {
      return null;
    }
  }

  /// Opens a session, or selects it when it is already open on this device.
  /// [name] is the session's, when the caller knows it.
  Future<TerminalTab> open(
    Machine machine, {
    String? sessionId,
    String name = '',
    bool named = false,
  }) async {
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
      name: opened.sessionName.isEmpty ? name : opened.sessionName,
      named: opened.sessionName.isEmpty ? named : opened.named,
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
          tab.named = s.named;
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
      t._events++;
      t.phase = event.phase;
      t.lastContact = event.lastContact;
      t._reason = event.message;
      t.message = _withContact(t);
      t.path = event.path;
      _count(t);
      notifyListeners();
      return;
    }
  }

  void onDetails(TerminalDetailsEvent event) {
    for (final t in _tabs) {
      if (t.handle != event.handle) continue;
      t.shows = event.details;
      notifyListeners();
      return;
    }
  }

  void _count(TerminalTab t) {
    if (t.lastContact != null) {
      _contactTicker ??= Timer.periodic(const Duration(seconds: 1), _tick);
    }
  }

  static String? _withContact(TerminalTab t) {
    final since = t.lastContact;
    if (since == null) return t._reason;
    final seconds = DateTime.now().difference(since).inSeconds;
    final ago = 'Last contact ${seconds < 0 ? 0 : seconds} s ago.';
    return t._reason == null ? ago : '${t._reason} $ago';
  }

  // Like mosh's "Last contact Ns ago", the count goes up each second while a silent link is kept.
  void _tick(Timer timer) {
    final counting = [
      for (final t in _tabs)
        if (t.lastContact != null) t,
    ];
    if (counting.isEmpty) {
      timer.cancel();
      _contactTicker = null;
      return;
    }
    for (final t in counting) {
      t.message = _withContact(t);
    }
    notifyListeners();
  }

  @override
  void dispose() {
    _contactTicker?.cancel();
    super.dispose();
  }

  /// Asks the core to try now. The tab shows reconnecting, without the reason of an earlier state, until the core
  /// reports the attempt; when the core cannot try (the terminal is gone), the tab shows what it did before and the
  /// error goes to the caller. A session that ended has nothing to reconnect to.
  Future<void> reconnect(String handle) async {
    TerminalTab? tab;
    for (final t in _tabs) {
      if (t.handle == handle) tab = t;
    }
    if (tab == null) return _core.terminalReconnect(handle);
    if (tab.phase == TerminalPhase.ended) return;
    final (phase, message, reason, lastContact, events) = (
      tab.phase,
      tab.message,
      tab._reason,
      tab.lastContact,
      tab._events,
    );
    tab.phase = TerminalPhase.reconnecting;
    tab.message = tab._reason = tab.lastContact = null;
    notifyListeners();
    try {
      await _core.terminalReconnect(handle);
    } catch (_) {
      if (tab._events == events) {
        // No state came from the core since: show what it said last.
        tab.phase = phase;
        tab.message = message;
        tab._reason = reason;
        tab.lastContact = lastContact;
        _count(tab);
        notifyListeners();
      }
      rethrow;
    }
  }

  /// Asks every terminal that lost its connection to reconnect, when the app returns to the foreground. A session
  /// that ended or a terminal the core closed has nothing to reconnect to.
  void reconnectLost() {
    for (final t in List.of(_tabs)) {
      if (t.phase == TerminalPhase.reconnecting ||
          t.phase == TerminalPhase.failed ||
          t.phase == TerminalPhase.connecting) {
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

  void clear() {
    _tabs.clear();
    _selected.clear();
    notifyListeners();
  }
}
