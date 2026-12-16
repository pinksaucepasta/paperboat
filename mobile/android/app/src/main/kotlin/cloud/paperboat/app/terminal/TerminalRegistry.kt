package cloud.paperboat.app.terminal

import java.util.concurrent.ConcurrentHashMap

/** Terminal models by handle. A model outlives its view: views attach and detach. */
object TerminalRegistry {
  private val models = ConcurrentHashMap<String, TerminalModel>()

  fun model(handle: String): TerminalModel = models.getOrPut(handle) { TerminalModel(handle) }

  /** Frees the terminal for [handle] (the session was closed or ended). */
  fun remove(handle: String) {
    models.remove(handle)?.close()
  }
}
