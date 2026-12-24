import 'package:material_ui/material_ui.dart';
import 'package:shared_preferences/shared_preferences.dart';

/// Where the app keeps its own small preferences, as text.
abstract class SettingsStore {
  Future<String?> read(String key);
  Future<void> write(String key, String value);
}

/// Android's preferences, read once when the app starts: one trip to the platform instead of one per setting.
class PrefsSettingsStore implements SettingsStore {
  final _prefs = SharedPreferencesAsync();
  late final Future<Map<String, Object?>> _all = _prefs.getAll().then(
    (all) => {...all},
  );

  @override
  Future<String?> read(String key) async {
    final value = (await _all)[key];
    return value is String ? value : null;
  }

  @override
  Future<void> write(String key, String value) async {
    (await _all)[key] = value;
    await _prefs.setString(key, value);
  }
}

class MemorySettingsStore implements SettingsStore {
  MemorySettingsStore([Map<String, String>? values]) : _values = {...?values};

  final Map<String, String> _values;

  @override
  Future<String?> read(String key) async => _values[key];

  @override
  Future<void> write(String key, String value) async => _values[key] = value;
}

/// Appearance, terminal text size, the haptics and error reports switches. Saved as they change.
class Settings extends ChangeNotifier {
  Settings._(this._store);

  /// The terminal text sizes, in sp: one definition, handed to the native view (pinch and the volume keys clamp to
  /// it there) and used by the settings. The top is Termux's (termux-shared TermuxAppSharedPreferences.java:141,
  /// 256; ConnectBot stops at 30 sp); the bottom is a single unit, as the person asked, where Termux stops at 4 dp.
  static const minFontSize = 1.0;
  static const maxFontSize = 256.0;
  static const defaultFontSize = 14.0;

  /// The size one step up or down: a tenth, and at least 1, so a person can cross 1 to 256 in a few taps.
  static double steppedFontSize(double size, {required bool larger}) {
    final step = (size * 0.1).roundToDouble().clamp(1.0, maxFontSize);
    return (larger ? size + step : size - step).clamp(minFontSize, maxFontSize);
  }

  static Future<Settings> load(SettingsStore store) async {
    final s = Settings._(store);
    final themeName = await store.read('themeMode');
    s._themeMode = ThemeMode.values.firstWhere(
      (m) => m.name == themeName,
      orElse: () => ThemeMode.system,
    );
    s._dynamicColor = await store.read('dynamicColor') == 'on';
    s._fontSize =
        (double.tryParse(await store.read('fontSize') ?? '') ?? defaultFontSize)
            .clamp(minFontSize, maxFontSize)
            .toDouble();
    s._haptics = await store.read('haptics') != 'off';
    s._vpnExplained = await store.read('vpnExplained') == 'yes';
    s._errorReports = switch (await store.read('errorReports')) {
      'on' => true,
      'off' => false,
      _ => null,
    };
    s._otherServer = await store.read('otherServer') == 'yes';
    s._filesSeen = DateTime.tryParse(await store.read('filesSeen') ?? '');
    s._composerDrafts = await store.read('composerDrafts') ?? '';
    return s;
  }

  final SettingsStore _store;
  ThemeMode _themeMode = ThemeMode.system;
  double _fontSize = defaultFontSize;
  bool _dynamicColor = false;
  bool _haptics = true;
  bool _vpnExplained = false;
  bool? _errorReports;
  bool _otherServer = false;
  DateTime? _filesSeen;
  String _composerDrafts = '';

  /// The unsent prompts' text, as ComposerModel writes it.
  String get composerDrafts => _composerDrafts;
  void setComposerDrafts(String value) {
    _composerDrafts = value;
    _store.write('composerDrafts', value);
  }

  ThemeMode get themeMode => _themeMode;
  double get fontSize => _fontSize;

  /// True when the person chose the wallpaper colours (Material You, Android 12+) over Paperboat's blue.
  bool get dynamicColor => _dynamicColor;
  bool get haptics => _haptics;

  /// True once the person has seen the VPN permission explanation.
  bool get vpnExplained => _vpnExplained;

  /// Whether crash and error reports go to Paperboat: what the person chose, else only with Paperboat's own server.
  /// The one switch for both the app and its core: the app's reporting reads it, and [AppModels] hands every change
  /// to the core.
  bool get errorReports => _errorReports ?? !_otherServer;

  /// When the newest file the person has seen in the Inbox arrived; null before the first.
  DateTime? get filesSeen => _filesSeen;

  void setThemeMode(ThemeMode mode) =>
      _set('themeMode', mode.name, () => _themeMode = mode);

  void setDynamicColor(bool on) =>
      _set('dynamicColor', on ? 'on' : 'off', () => _dynamicColor = on);

  void setFontSize(double size) {
    final next = size.clamp(minFontSize, maxFontSize).toDouble();
    if (next == _fontSize) return;
    _set('fontSize', '$next', () => _fontSize = next);
  }

  void setHaptics(bool on) =>
      _set('haptics', on ? 'on' : 'off', () => _haptics = on);

  void setErrorReports(bool on) {
    if (on == _errorReports) return;
    _set('errorReports', on ? 'on' : 'off', () => _errorReports = on);
  }

  /// Whether the app uses a server that is not the build's own. Kept, so that reporting knows it at the next start
  /// before the core is open.
  void setOtherServer(bool other) {
    if (other == _otherServer) return;
    _set('otherServer', other ? 'yes' : 'no', () => _otherServer = other);
  }

  void markVpnExplained() =>
      _set('vpnExplained', 'yes', () => _vpnExplained = true);

  void setFilesSeen(DateTime at) =>
      _set('filesSeen', at.toIso8601String(), () => _filesSeen = at);

  void _set(String key, String value, void Function() apply) {
    apply();
    notifyListeners();
    _store.write(key, value).catchError((Object _) {});
  }
}
