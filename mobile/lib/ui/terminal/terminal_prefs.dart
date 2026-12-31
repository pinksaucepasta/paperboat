import 'dart:convert';

import 'package:material_ui/material_ui.dart';

import '../../state/settings.dart';
import 'extra_key_defs.dart';
import 'terminal_themes.dart';

final _defaultJson = jsonEncode([for (final k in defaultExtraKeys) k.toJson()]);

/// What the terminal does when a program rings its bell (BEL): ConnectBot's bell, bellVibrate, bellNotification
/// and bellVolume.
@immutable
class BellPrefs {
  const BellPrefs({
    this.sound = false,
    this.vibrate = true,
    this.notify = false,
    this.volume = defaultVolume,
  });

  static const defaultVolume = 0.25;

  final bool sound;
  final bool vibrate;

  /// A notification when the terminal is not on screen.
  final bool notify;

  /// 0 to 1, for the sound.
  final double volume;

  BellPrefs copyWith({
    bool? sound,
    bool? vibrate,
    bool? notify,
    double? volume,
  }) => BellPrefs(
    sound: sound ?? this.sound,
    vibrate: vibrate ?? this.vibrate,
    notify: notify ?? this.notify,
    volume: volume ?? this.volume,
  );

  /// The native view's form; [label] names the terminal in its notification.
  Map<String, Object> toChannel(String label) => {
    'sound': sound,
    'vibrate': vibrate,
    'notify': notify,
    'volume': volume,
    'label': label,
  };

  @override
  bool operator ==(Object other) =>
      other is BellPrefs &&
      other.sound == sound &&
      other.vibrate == vibrate &&
      other.notify == notify &&
      other.volume == volume;

  @override
  int get hashCode => Object.hash(sound, vibrate, notify, volume);
}

/// The terminal's own preferences: the theme, the bell, the volume keys and the extra-keys row. Saved as they change.
class TerminalPrefs extends ChangeNotifier {
  TerminalPrefs(this._store);

  static Future<TerminalPrefs> load(SettingsStore store) async {
    final p = TerminalPrefs(store);
    final volume = double.tryParse(await store.read(_bellVolumeKey) ?? '');
    p._bell = BellPrefs(
      sound: await store.read(_bellSoundKey) == 'on',
      vibrate: await store.read(_bellVibrateKey) != 'off',
      notify: await store.read(_bellNotifyKey) == 'on',
      volume: (volume ?? BellPrefs.defaultVolume).clamp(0.0, 1.0),
    );
    p._notices = await store.read(_noticesKey) != 'off';
    p._volumeKeys = await store.read(_volumeKeysKey) != 'off';
    final theme = await store.read(_themeKey);
    p._ownTheme =
        theme == automaticTheme || terminalThemes.any((t) => t.id == theme)
        ? theme
        : null;
    p._accountTheme = await store.read(_accountThemeKey) ?? automaticTheme;
    p._extraKeys = _parseKeys(await store.read(_extraKeysKey));
    final scale = double.tryParse(await store.read(_keyScaleKey) ?? '');
    p._keyScale = (scale ?? 1.0).clamp(minKeyScale, maxKeyScale);
    return p;
  }

  static const _bellSoundKey = 'terminal.bellSound';
  static const _bellVibrateKey = 'terminal.bellVibrate';
  static const _bellNotifyKey = 'terminal.bellNotify';
  static const _bellVolumeKey = 'terminal.bellVolume';
  static const _noticesKey = 'terminal.notices';
  static const _volumeKeysKey = 'terminal.volumeKeys';
  static const _extraKeysKey = 'terminal.extraKeys';
  static const _keyScaleKey = 'terminal.keyScale';
  static const _themeKey = 'terminal.theme';
  static const _accountThemeKey = 'terminal.accountTheme';

  /// How much taller or shorter than 44 dp the key rows are (Termux's terminal-toolbar-height scale factor,
  /// TermuxPropertyConstants.java:263-266).
  static const minKeyScale = 0.75;
  static const maxKeyScale = 1.5;

  final SettingsStore _store;
  BellPrefs _bell = const BellPrefs();
  bool _notices = true;
  bool _volumeKeys = true;
  List<ExtraKeyDef> _extraKeys = defaultExtraKeys;
  double _keyScale = 1.0;
  String? _ownTheme;
  String _accountTheme = automaticTheme;

  BellPrefs get bell => _bell;

  /// A notification when a terminal needs the person or finishes long work.
  bool get notices => _notices;

  /// True when the volume keys make the text larger and smaller (ConnectBot's volumefont, on by default).
  bool get volumeKeys => _volumeKeys;
  List<ExtraKeyDef> get extraKeys => _extraKeys;
  bool get extraKeysAreDefault =>
      jsonEncode([for (final k in _extraKeys) k.toJson()]) == _defaultJson;
  double get keyScale => _keyScale;

  /// The theme picked on this phone; null without one, and then the account's default applies.
  String? get ownTheme => _ownTheme;

  /// The account's default as last read, so a terminal opens in it before the server answers.
  String get accountTheme => _accountTheme;

  /// The theme in use: a theme's id, or [automaticTheme] (Paperboat Dark or Light to suit the app, as the console does).
  String get themeId => _ownTheme ?? _accountTheme;

  void setOwnTheme(String? id) {
    if (id == _ownTheme) return;
    _ownTheme = id;
    notifyListeners();
    _save(_themeKey, id ?? '');
  }

  void setAccountTheme(String id) {
    if (id == _accountTheme) return;
    _accountTheme = id;
    notifyListeners();
    _save(_accountThemeKey, id);
  }

  void setKeyScale(double scale) {
    final next = scale.clamp(minKeyScale, maxKeyScale);
    if (next == _keyScale) return;
    _keyScale = next;
    notifyListeners();
    _save(_keyScaleKey, '$next');
  }

  void setBell(BellPrefs bell) {
    if (bell == _bell) return;
    _bell = bell;
    notifyListeners();
    _save(_bellSoundKey, bell.sound ? 'on' : 'off');
    _save(_bellVibrateKey, bell.vibrate ? 'on' : 'off');
    _save(_bellNotifyKey, bell.notify ? 'on' : 'off');
    _save(_bellVolumeKey, '${bell.volume}');
  }

  void setNotices(bool on) {
    if (on == _notices) return;
    _notices = on;
    notifyListeners();
    _save(_noticesKey, on ? 'on' : 'off');
  }

  void setVolumeKeys(bool on) {
    if (on == _volumeKeys) return;
    _volumeKeys = on;
    notifyListeners();
    _save(_volumeKeysKey, on ? 'on' : 'off');
  }

  /// Replaces the rows. They never hold more than [ExtraKeyDef.maxKeys] keys in [ExtraKeyDef.maxRows] rows.
  void setExtraKeys(List<ExtraKeyDef> keys) {
    _extraKeys = _bounded(keys);
    notifyListeners();
    _save(_extraKeysKey, jsonEncode([for (final k in _extraKeys) k.toJson()]));
  }

  void resetExtraKeys() {
    _extraKeys = defaultExtraKeys;
    notifyListeners();
    _save(_extraKeysKey, '');
  }

  void _save(String key, String value) =>
      _store.write(key, value).catchError((Object _) {});

  /// At most [ExtraKeyDef.maxKeys] keys and [ExtraKeyDef.maxRows] rows; a break with nothing before it is dropped.
  static List<ExtraKeyDef> _bounded(List<ExtraKeyDef> keys) {
    final out = <ExtraKeyDef>[];
    var rows = 1;
    for (final k in keys) {
      if (out.length >= ExtraKeyDef.maxKeys) break;
      if (k.isRowBreak) {
        if (out.isEmpty || out.last.isRowBreak || rows >= ExtraKeyDef.maxRows) {
          continue;
        }
        rows++;
      }
      out.add(k);
    }
    return List.unmodifiable(out);
  }

  /// The saved rows; the default when nothing is saved or it cannot be read. Entries the catalog no longer
  /// knows are dropped.
  static List<ExtraKeyDef> _parseKeys(String? saved) {
    if (saved == null || saved.isEmpty) return defaultExtraKeys;
    try {
      final list = jsonDecode(saved);
      if (list is! List) return defaultExtraKeys;
      return _bounded([for (final entry in list) ?ExtraKeyDef.fromJson(entry)]);
    } on FormatException {
      return defaultExtraKeys;
    }
  }
}
