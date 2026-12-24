import 'dart:async';
import 'dart:convert';
import 'dart:typed_data';

import 'package:flutter/foundation.dart';

import '../core/core.dart';
import '../core/models.dart';
import 'errors.dart';
import 'files_model.dart';
import 'settings.dart';

/// The most pictures and files one prompt carries, and the longest text.
const maxComposerFiles = 10;
const maxComposerChars = 32000;
const _keptDrafts = 20;

/// A path on the machine, quoted for its shell, as the console quotes it (console/lib/terminal/file-paste.ts
/// quoteRemotePath). Throws [FormatException] on one that cannot be typed safely.
String quoteRemotePath(String path) {
  final windows =
      RegExp(r'^[a-zA-Z]:[\\/]').hasMatch(path) || path.startsWith(r'\\');
  if (path.length > 4096 ||
      path.runes.any((c) => c < 32 || (c >= 127 && c < 160)) ||
      (!windows && !path.startsWith('/')) ||
      (windows && RegExp(r'["$`%!^]').hasMatch(path))) {
    throw const FormatException('unsafe path');
  }
  final safe = windows ? r'^[a-zA-Z0-9/_\-.:\\]+$' : r'^[a-zA-Z0-9/_\-.:]+$';
  if (RegExp(safe).hasMatch(path)) return path;
  if (windows) return '"$path"';
  return "'${path.replaceAll("'", "'\"'\"'")}'";
}

/// What is pasted: the text, then the files' paths, on one line with it.
String composedText(String text, List<String> paths) => [
  if (text.trim().isNotEmpty) text.trimRight(),
  ...paths.map(quoteRemotePath),
].join(' ');

/// One terminal's unsent prompt. The files are only names and addresses here, never their bytes.
class ComposerDraft {
  String text = '';
  List<LocalFile> files = const [];

  /// The upload of [files] and, once it is done, where the machine put them.
  String? transferId;
  List<String>? paths;

  /// Set while a send waits for the upload: whether Enter follows.
  bool? wantsEnter;

  String? error;
  double? progress;

  /// The last news of the upload that was taken in: a retry must not read the old failure again.
  Transfer? seen;
  final thumbnails = <String, Future<Uint8List?>>{};

  bool get uploading =>
      transferId != null && paths == null && error == null;
  bool get empty => text.trim().isEmpty && files.isEmpty;
}

/// The composer's drafts, one per terminal session, kept while the app runs; their text also on this phone, until
/// sent or signed out.
class ComposerModel extends ChangeNotifier {
  ComposerModel(this._core, this._files, this._settings) {
    _files.addListener(_transfersChanged);
  }

  final Core _core;
  final FilesModel _files;
  final Settings _settings;
  final _drafts = <String, ComposerDraft>{};

  ComposerDraft draft(String key) => _drafts.putIfAbsent(
    key,
    () => ComposerDraft()..text = _kept()[key] ?? '',
  );

  Map<String, String> _kept() {
    try {
      final json = jsonDecode(_settings.composerDrafts);
      if (json is Map) {
        return {
          for (final e in json.entries)
            if (e.value is String) '${e.key}': e.value as String,
        };
      }
    } on FormatException {
      // Nothing kept.
    }
    return {};
  }

  void _keep(String key, String text) {
    final kept = _kept()..remove(key);
    if (text.isNotEmpty) kept[key] = text;
    while (kept.length > _keptDrafts) {
      kept.remove(kept.keys.first);
    }
    _settings.setComposerDrafts(jsonEncode(kept));
  }

  void setText(String key, String text) {
    final d = draft(key);
    d.text = text;
    _keep(key, text);
    notifyListeners();
  }

  /// Adds picked files; false when some did not fit.
  bool add(String key, List<LocalFile> picked) {
    final d = draft(key);
    if (picked.isEmpty) return true;
    final room = maxComposerFiles - d.files.length;
    _drop(d);
    d.files = [...d.files, ...picked.take(room)];
    notifyListeners();
    return picked.length <= room;
  }

  void remove(String key, LocalFile file) {
    final d = draft(key);
    _drop(d);
    d.files = [
      for (final f in d.files)
        if (!identical(f, file)) f,
    ];
    notifyListeners();
  }

  /// The files changed: what was uploaded, or is on its way, is no longer what will be sent.
  void _drop(ComposerDraft d) {
    final id = d.transferId;
    if (id != null && id.isNotEmpty && d.paths == null) {
      unawaited(_core.filesCancel(id).catchError((Object _) {}));
    }
    d
      ..transferId = null
      ..paths = null
      ..wantsEnter = null
      ..error = null
      ..progress = null;
  }

  /// Uploads the files unless that is done; the draft is ready once [ComposerDraft.paths] is set. A failed upload is
  /// resumed, not started over.
  Future<void> upload(String key, Machine machine, {required bool enter}) async {
    final d = draft(key);
    d.wantsEnter = enter;
    if (d.files.isEmpty) d.paths = const [];
    if (d.paths != null || d.uploading) {
      notifyListeners();
      return;
    }
    final failed = d.transferId;
    d
      ..error = null
      ..progress = 0;
    try {
      if (failed != null) {
        notifyListeners();
        await _core.filesRetry(failed);
        return;
      }
      d.transferId = ''; // uploading, before the core has named it
      notifyListeners();
      final files = d.files;
      final id = await _files.send(machine, files);
      // Changed while the core took them: not wanted any more.
      if (!identical(d.files, files)) {
        unawaited(_core.filesCancel(id).catchError((Object _) {}));
        return;
      }
      d.transferId = id;
      _transfersChanged();
    } catch (e) {
      d
        ..transferId = null
        ..wantsEnter = null
        ..error = errorText(e);
    }
    notifyListeners();
  }

  void _transfersChanged() {
    var changed = false;
    for (final d in _drafts.values) {
      final id = d.transferId;
      if (id == null || id.isEmpty || d.paths != null) continue;
      final t = _files.transfers.where((t) => t.id == id).firstOrNull;
      if (t == null || identical(t, d.seen)) continue;
      d.seen = t;
      changed = true;
      d.progress = t.progress;
      switch (t.phase) {
        case TransferPhase.done:
          if (t.paths.length == d.files.length) {
            d.paths = t.paths;
          } else {
            d
              ..transferId = null
              ..wantsEnter = null
              ..error = 'The machine did not say where it put the files.';
          }
        case TransferPhase.failed:
          d
            ..wantsEnter = null
            ..error = t.message ?? 'The upload stopped.';
        case TransferPhase.cancelled:
          d
            ..transferId = null
            ..wantsEnter = null
            ..error = t.message ?? 'The upload was cancelled.';
        case _:
          d.error = null;
      }
    }
    if (changed) notifyListeners();
  }

  /// The prompt is in the terminal.
  void sent(String key) {
    _drafts.remove(key);
    _keep(key, '');
    notifyListeners();
  }

  void failed(String key, String why) {
    draft(key)
      ..wantsEnter = null
      ..error = why;
    notifyListeners();
  }

  /// Another account: its predecessor's words are not kept.
  void clear() {
    _drafts.clear();
    _settings.setComposerDrafts('');
    notifyListeners();
  }
}
