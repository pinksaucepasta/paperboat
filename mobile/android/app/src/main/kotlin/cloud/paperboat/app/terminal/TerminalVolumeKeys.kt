package cloud.paperboat.app.terminal

import android.view.KeyEvent

/** The volume keys as text size, like ConnectBot's volumefont (util/PreferenceConstants.kt:90): up grows, down shrinks. */
internal object TerminalVolumeKeys {
  fun isVolumeKey(keyCode: Int) = keyCode == KeyEvent.KEYCODE_VOLUME_UP || keyCode == KeyEvent.KEYCODE_VOLUME_DOWN

  /** The size after [keyCode] from [current], kept in the terminal's range; null for any other key. */
  fun resized(keyCode: Int, current: Float): Float? = when (keyCode) {
    KeyEvent.KEYCODE_VOLUME_UP -> current + 1f
    KeyEvent.KEYCODE_VOLUME_DOWN -> current - 1f
    else -> null
  }?.coerceIn(TerminalCanvasView.MIN_FONT_SP, TerminalCanvasView.MAX_FONT_SP)
}
