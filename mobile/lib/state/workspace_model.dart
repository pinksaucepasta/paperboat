import 'dart:async';

import 'package:flutter/foundation.dart';

import '../core/core.dart';
import '../core/events.dart';
import '../core/models.dart';
import 'errors.dart';
import 'machines_model.dart';

/// The workspace in use and the ones to switch to. A switch changes everything the app shows: [generation] counts the
/// completed ones, and the screens start over when it moves.
class WorkspaceModel extends ChangeNotifier {
  WorkspaceModel(this._core);

  /// How long a switch waits for the core's `workspace` event after `workspace.set` answered.
  static const eventWait = Duration(seconds: 10);

  final Core _core;
  Workspace? current;
  List<Workspace> items = const [];
  LoadState state = LoadState.loading;
  String? error;
  int generation = 0;

  /// The core's reason for the last change the user did not ask for; shown once by [takeNotice].
  String? _notice;
  Completer<void>? _awaiting;

  /// Waited for before a switch asked for here: what still belongs to the workspace in use is finished.
  Future<void> Function()? beforeSwitch;

  /// Called after every change of workspace, before listeners hear of it: the models drop and reload their lists.
  VoidCallback? onSwitched;

  void set(Workspace? w) {
    current = w;
    notifyListeners();
  }

  String? takeNotice() {
    final text = _notice;
    _notice = null;
    return text;
  }

  Future<void> load() async {
    // Only a retry has anything to announce; the first load runs from initState, where notifying would hit a build.
    if (state == LoadState.failed) {
      state = LoadState.loading;
      notifyListeners();
    }
    try {
      final list = await _core.workspaces();
      items = list.items;
      current = byId(list.current) ?? current;
      state = LoadState.ready;
      error = null;
    } catch (e) {
      if (state != LoadState.ready) {
        state = LoadState.failed;
        error = errorText(e);
      }
    }
    notifyListeners();
  }

  /// Switches to [id] and returns when the app shows it. Throws what `workspace.set` throws.
  Future<void> switchTo(String id) async {
    await beforeSwitch?.call();
    final waiting = _awaiting = Completer<void>();
    final before = generation;
    try {
      final chosen = await _core.setWorkspace(id);
      // The core's event completes it; without one in time the answer to set is enough.
      await waiting.future.timeout(
        eventWait,
        onTimeout: () => _apply(chosen.id, chosen.name, null, null),
      );
    } catch (_) {
      // The core switches, sends the event, then fails loading the machines and returns that error too. The event
      // carries the same sentence (shown at Home), so an error after it is the same switch, not a refusal. An error
      // before it is shown in the switcher, and the event, if one follows, shows the sentence at Home.
      if (generation == before) rethrow;
    } finally {
      if (identical(_awaiting, waiting)) _awaiting = null;
    }
  }

  /// Adds a sentence to the message shown once at Home.
  void addNotice(String text) {
    _notice = [?_notice, text].join(' ');
    notifyListeners();
  }

  void onEvent(WorkspaceEvent e) {
    _apply(e.id, e.name, e.message, e.error);
    final waiting = _awaiting;
    if (waiting != null && !waiting.isCompleted) waiting.complete();
  }

  void _apply(String id, String name, String? message, String? error) {
    final known = byId(id);
    current = Workspace(
      id: id,
      name: name.isEmpty ? known?.name ?? '' : name,
      kind: known?.kind ?? '', // the event does not say; the list does
      role: known?.role ?? '',
      ssoRequired: known?.ssoRequired ?? false,
      ssoSignedIn: known?.ssoSignedIn ?? false,
    );
    final said = [?message, ?error].join(' ');
    _notice = said.isEmpty ? null : said;
    generation++;
    onSwitched?.call();
    notifyListeners();
  }

  Workspace? byId(String id) {
    for (final w in items) {
      if (w.id == id) return w;
    }
    return null;
  }

  void clear() {
    current = null;
    items = const [];
    state = LoadState.loading;
    error = null;
    _notice = null;
    notifyListeners();
  }
}
