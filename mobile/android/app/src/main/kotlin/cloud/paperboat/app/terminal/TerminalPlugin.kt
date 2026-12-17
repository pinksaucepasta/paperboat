package cloud.paperboat.app.terminal

import io.flutter.embedding.engine.FlutterEngine
import io.flutter.plugin.common.MethodChannel

object TerminalPlugin {
  const val VIEW_TYPE = "paperboat/terminal"

  /** App-level calls to Dart: `open {handle}` when a bell notification is tapped. */
  private const val CHANNEL = "paperboat/terminal"

  /** Registers the native terminal view; call once per engine from MainActivity. */
  fun register(flutterEngine: FlutterEngine) {
    val messenger = flutterEngine.dartExecutor.binaryMessenger
    flutterEngine.platformViewsController.registry.registerViewFactory(VIEW_TYPE, TerminalViewFactory(messenger))
    val channel = MethodChannel(messenger, CHANNEL)
    TerminalAlerts.opener = { handle -> channel.invokeMethod("open", mapOf("handle" to handle)) }
  }

  /** The engine is going away: a bell tap now only opens the app. */
  fun unregister() {
    TerminalAlerts.opener = null
  }
}
