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
  /// it there) and used by the settings.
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
    s._emailShown = {
      for (final id in (await store.read('emailShown') ?? '').split(','))
        if (id.isNotEmpty) id,
    };
    s._filesSeen = DateTime.tryParse(await store.read('filesSeen') ?? '');
    return s;
  }

  final SettingsStore _store;
  ThemeMode _themeMode = ThemeMode.system;
  double _fontSize = defaultFontSize;
  bool _dynamicColor = false;
  bool _haptics = true;
  bool _vpnExplained = false;
  bool? _errorReports;
  Set<String> _emailShown = {};
  DateTime? _filesSeen;
  ThemeMode get themeMode => _themeMode;
  double get fontSize => _fontSize;

  /// True when the person chose the wallpaper colors (Material You, Android 12+) over Paperboat's blue.
  bool get dynamicColor => _dynamicColor;
  bool get haptics => _haptics;

  /// True once the person has seen the VPN permission explanation.
  bool get vpnExplained => _vpnExplained;

  /// Whether crash and error reports are sent: on until the person turns them off. Where they go the core decides.
  /// The one switch for both the app and its core: the app's reporting reads it, and [AppModels] hands every change
  /// to the core.
  bool get errorReports => _errorReports ?? true;

  /// Whether the account [accountId] hides its email, as last read. One not read yet counts as hiding it, so no
  /// address shows before the server answers.
  bool hideEmail(String accountId) => !_emailShown.contains(accountId);

  /// [email] of the account [accountId] as the app shows it.
  String shownEmail(String accountId, String email) =>
      hideEmail(accountId) && email.isNotEmpty ? 'Hidden email' : email;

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

  void setHideEmail(String accountId, bool on) {
    if (accountId.isEmpty || on == hideEmail(accountId)) return;
    final next = {..._emailShown};
    on ? next.remove(accountId) : next.add(accountId);
    _set('emailShown', next.join(','), () => _emailShown = next);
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
