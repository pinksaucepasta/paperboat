import 'package:flutter/services.dart';
import 'package:material_ui/material_ui.dart';

import '../../state/app_models.dart';
import 'terminal_screen.dart';

/// Shows the terminal whose bell notification was tapped (the native side calls `open {handle}` on
/// `paperboat/terminal`; ConnectBot's notification opens its session the same way). The terminal comes forward in its
/// machine's tabs; when that machine's terminals are already on screen only the tab changes.
class TerminalOpener {
  TerminalOpener(this._models, this._navigator);

  final AppModels _models;
  final GlobalKey<NavigatorState> _navigator;

  static const _channel = MethodChannel('paperboat/terminal');

  /// Starts listening; call once the binding exists.
  void listen() => _channel.setMethodCallHandler(_call);

  Future<Object?> _call(MethodCall call) async {
    if (call.method == 'open') {
      final handle = (call.arguments as Map?)?['handle'];
      if (handle is String) open(handle);
    }
    return null;
  }

  /// Returns false when no terminal has this handle (the app was restarted since).
  bool open(String handle) {
    final hub = _models.terminals;
    for (final tab in hub.tabs) {
      if (tab.handle != handle) continue;
      hub.select(tab.machineId, handle);
      if (TerminalScreen.showing.value != tab.machineId) {
        _navigator.currentState?.push(
          MaterialPageRoute<void>(
            builder: (_) => TerminalScreen(machineId: tab.machineId),
          ),
        );
      }
      return true;
    }
    return false;
  }
}
