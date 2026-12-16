package cloud.paperboat.app.terminal

import io.flutter.embedding.engine.FlutterEngine

object TerminalPlugin {
  const val VIEW_TYPE = "paperboat/terminal"

  /** Registers the native terminal view; call once per engine from MainActivity. */
  fun register(flutterEngine: FlutterEngine) {
    flutterEngine.platformViewsController.registry.registerViewFactory(
      VIEW_TYPE,
      TerminalViewFactory(flutterEngine.dartExecutor.binaryMessenger),
    )
  }
}
