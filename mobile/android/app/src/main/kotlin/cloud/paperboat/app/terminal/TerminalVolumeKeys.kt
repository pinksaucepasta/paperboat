package cloud.paperboat.app.terminal

import android.view.KeyEvent

/** The terminal text sizes the person may use, in sp. Dart's Settings owns the numbers and hands them to the view. */
internal data class FontRange(val min: Float, val max: Float) {
  init {
    require(min > 0f && min <= max) { "font range $min..$max" }
  }

  fun clamp(size: Float): Float = size.coerceIn(min, max)
}

/** The volume keys as text size, like ConnectBot's volumefont (util/PreferenceConstants.kt:90): up grows, down shrinks. */
internal object TerminalVolumeKeys {
  fun isVolumeKey(keyCode: Int) = keyCode == KeyEvent.KEYCODE_VOLUME_UP || keyCode == KeyEvent.KEYCODE_VOLUME_DOWN

  /** The size after [keyCode] from [current], kept in [range]; null for any other key. */
  fun resized(keyCode: Int, current: Float, range: FontRange): Float? = when (keyCode) {
    KeyEvent.KEYCODE_VOLUME_UP -> range.clamp(current + 1f)
    KeyEvent.KEYCODE_VOLUME_DOWN -> range.clamp(current - 1f)
    else -> null
  }
}
