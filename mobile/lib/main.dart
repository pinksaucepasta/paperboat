import 'package:flutter/services.dart';
import 'package:flutter/widgets.dart';
import 'package:sentry_flutter/sentry_flutter.dart';

import 'app.dart';
import 'core/channel_core.dart';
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
  await SentryFlutter.init(
    (options) =>
        configureReporting(options, dsn: _reportingDsn, release: _release),
    appRunner: () async {
      WidgetsFlutterBinding.ensureInitialized();
      await SystemChrome.setEnabledSystemUIMode(SystemUiMode.edgeToEdge);
      final store = PrefsSettingsStore();
      final settings = await Settings.load(store);
      final terminalPrefs = await TerminalPrefs.load(store);
      runApp(
        PaperboatApp(
          models: AppModels(
            core: ChannelCore(reportingDsn: _reportingDsn, release: _release),
            settings: settings,
            serverUrl: _serverUrl,
            terminalPrefs: terminalPrefs,
          ),
        ),
      );
    },
  );
}
