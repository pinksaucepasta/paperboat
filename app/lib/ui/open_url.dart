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

/// [machineId]'s Services page in the console, where services are set up, in the workspace the app shows; with
/// [tunnelOf], the id of one of them, at the form that makes a tunnel of it.
Future<void> openConsoleServices(
  BuildContext context,
  String machineId, {
  String? tunnelOf,
}) {
  final workspace = AppScope.of(context).workspace.current?.id;
  final query = {
    'workspace': ?workspace,
    if (tunnelOf != null) ...{'service': tunnelOf, 'tunnel': '1'},
  };
  return openConsole(
    context,
    Uri(
      path: '/machines/$machineId/services',
      queryParameters: query.isEmpty ? null : query,
    ).toString(),
  );
}
