package cloud.paperboat.app.terminal

/** As in the console (@wterm/dom): a program that never ends its redraw does not freeze the screen. */
private const val LONGEST_MS = 1000L

/**
 * A program that clears and redraws its screen says when it begins and ends (synchronized output, mode 2026). In between
 * the last whole screen stays: drawn as it came, the half-empty one in the middle was a flicker.
 */
internal class FrameHold(private val now: () -> Long = { System.nanoTime() / 1_000_000 }) {
  private var since: Long? = null

  /** How long the screen on show still stays, 0 when the new one can be drawn. */
  fun left(redrawing: Boolean): Long {
    if (!redrawing) {
      since = null
      return 0
    }
    val began = since ?: now().also { since = it }
    return (LONGEST_MS - (now() - began)).coerceAtLeast(0)
  }
}
