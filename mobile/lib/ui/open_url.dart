import 'package:material_ui/material_ui.dart';

import '../state/app_models.dart';
import '../state/errors.dart';
import '../widgets/copy.dart';

/// Opens [url] in the browser; a failure is said in a message.
Future<void> openUrl(BuildContext context, String url) async {
  final core = AppScope.of(context).core;
  final messenger = ScaffoldMessenger.of(context);
  try {
    await core.openBrowser(url);
  } catch (e) {
    showMessageOn(messenger, errorText(e));
  }
}

/// Opens [path] of the web console, for what the app does not do itself.
Future<void> openConsole(BuildContext context, [String path = '/']) async {
  final core = AppScope.of(context).core;
  final messenger = ScaffoldMessenger.of(context);
  try {
    final base = Uri.parse(await core.consoleUrl());
    await core.openBrowser(base.resolve(path).toString());
  } catch (e) {
    showMessageOn(messenger, errorText(e));
  }
}
