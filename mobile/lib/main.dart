import 'package:flutter/widgets.dart';

import 'app.dart';
import 'core/channel_core.dart';
import 'state/app_models.dart';
import 'state/settings.dart';

/// The control plane address, set by the build (`--dart-define=PAPERBOAT_SERVER_URL=...`).
const _serverUrl = String.fromEnvironment('PAPERBOAT_SERVER_URL');

Future<void> main() async {
  WidgetsFlutterBinding.ensureInitialized();
  final settings = await Settings.load(PrefsSettingsStore());
  runApp(
    PaperboatApp(
      models: AppModels(
        core: ChannelCore(),
        settings: settings,
        serverUrl: _serverUrl,
      ),
    ),
  );
}
