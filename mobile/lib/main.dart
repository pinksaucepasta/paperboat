import 'dart:async';

import 'package:flutter/services.dart';
import 'package:flutter/widgets.dart';

import 'app.dart';
import 'core/channel_core.dart';
import 'core/licenses.dart';
import 'core/reporting.dart';
import 'state/app_models.dart';
import 'state/settings.dart';
import 'ui/terminal/terminal_prefs.dart';

/// The control plane address, set by the build (`--dart-define=PAPERBOAT_SERVER_URL=...`).
const _serverUrl = String.fromEnvironment('PAPERBOAT_SERVER_URL');

/// GlitchTip project "mobile" and the build's release name, set by the build; empty in local builds (reporting off).
const _reportingDsn = String.fromEnvironment('PAPERBOAT_MOBILE_DSN');
const _release = String.fromEnvironment('PAPERBOAT_RELEASE');

Future<void> main() async {
  WidgetsFlutterBinding.ensureInitialized();
  registerLicences();
  final store = PrefsSettingsStore();
  final (settings, terminalPrefs) = await (
    Settings.load(store),
    TerminalPrefs.load(store),
  ).wait;
  final models = AppModels(
    core: ChannelCore(reportingDsn: _reportingDsn, release: _release),
    settings: settings,
    serverUrl: _serverUrl,
    terminalPrefs: terminalPrefs,
  );
  // Reporting starts once the core has said where to, and only when the person has not turned it off (Settings).
  await followReporting(
    dsn: _reportingDsn,
    release: _release,
    to: () => models.sendsReports,
    toServer: (event) => reportToServer(models.core, event),
    changes: Listenable.merge([settings, models.reportsTo]),
  );
  unawaited(SystemChrome.setEnabledSystemUIMode(SystemUiMode.edgeToEdge));
  runApp(PaperboatApp(models: models));
}
