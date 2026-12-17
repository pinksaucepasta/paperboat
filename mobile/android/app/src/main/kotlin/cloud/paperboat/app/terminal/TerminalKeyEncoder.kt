package cloud.paperboat.app.terminal

import android.view.KeyEvent

/**
 * xterm byte sequences for hardware keys. Returns null for keys the text input handles itself
 * (printable characters and a plain Enter, which the IME sends as an editor action).
 */
internal object TerminalKeyEncoder {
  private const val ESC = "\u001b"
  private val FUNCTION_TILDE = intArrayOf(15, 17, 18, 19, 20, 21, 23, 24) // F5..F12

  /** The key the extra-keys row names (Dart sends these names), null for any other name. */
  fun keyCode(name: String): Int? = when (name) {
    "esc" -> KeyEvent.KEYCODE_ESCAPE
    "tab" -> KeyEvent.KEYCODE_TAB
    "up" -> KeyEvent.KEYCODE_DPAD_UP
    "down" -> KeyEvent.KEYCODE_DPAD_DOWN
    "left" -> KeyEvent.KEYCODE_DPAD_LEFT
    "right" -> KeyEvent.KEYCODE_DPAD_RIGHT
    "home" -> KeyEvent.KEYCODE_MOVE_HOME
    "end" -> KeyEvent.KEYCODE_MOVE_END
    "pageUp" -> KeyEvent.KEYCODE_PAGE_UP
    "pageDown" -> KeyEvent.KEYCODE_PAGE_DOWN
    "insert" -> KeyEvent.KEYCODE_INSERT
    "delete" -> KeyEvent.KEYCODE_FORWARD_DEL
    "backspace" -> KeyEvent.KEYCODE_DEL
    else -> functionKey(name)
  }

  // "f1".."f12"
  private fun functionKey(name: String): Int? {
    val number = if (name.length in 2..3 && name[0] == 'f') name.substring(1).toIntOrNull() else null
    return number?.takeIf { it in 1..12 }?.let { KeyEvent.KEYCODE_F1 + it - 1 }
  }

  /** xterm modifier parameter: 1 + shift 1 + alt 2 + ctrl 4 + meta 8. */
  fun modifierParam(meta: Int): Int {
    var param = 1
    if (meta and KeyEvent.META_SHIFT_ON != 0) param += 1
    if (meta and KeyEvent.META_ALT_ON != 0) param += 2
    if (meta and KeyEvent.META_CTRL_ON != 0) param += 4
    if (meta and KeyEvent.META_META_ON != 0) param += 8
    return param
  }

  /**
   * @param unicode the character the key types without Ctrl or Alt applied, 0 for none.
   * @param appCursorKeys the app enabled application cursor keys (DECCKM).
   */
  fun encode(keyCode: Int, meta: Int, unicode: Int, appCursorKeys: Boolean): String? {
    val param = modifierParam(meta)
    val modified = param > 1
    val alt = meta and KeyEvent.META_ALT_ON != 0
    val ctrl = meta and KeyEvent.META_CTRL_ON != 0
    val shift = meta and KeyEvent.META_SHIFT_ON != 0

    cursorFinal(keyCode)?.let { final ->
      return when {
        modified -> "$ESC[1;$param$final"
        appCursorKeys -> "${ESC}O$final"
        else -> "$ESC[$final"
      }
    }
    tildeNumber(keyCode)?.let { return tilde(it, param) }
    if (keyCode in KeyEvent.KEYCODE_F1..KeyEvent.KEYCODE_F4) {
      val final = "PQRS"[keyCode - KeyEvent.KEYCODE_F1]
      return if (modified) "$ESC[1;$param$final" else "${ESC}O$final"
    }
    if (keyCode in KeyEvent.KEYCODE_F5..KeyEvent.KEYCODE_F12) {
      return tilde(FUNCTION_TILDE[keyCode - KeyEvent.KEYCODE_F5], param)
    }
    return when (keyCode) {
      KeyEvent.KEYCODE_TAB -> if (shift) "$ESC[Z" else if (alt) "$ESC\t" else "\t"
      KeyEvent.KEYCODE_ESCAPE -> if (alt) "$ESC$ESC" else ESC
      KeyEvent.KEYCODE_DEL -> if (ctrl) "\b" else if (alt) "$ESC\u007f" else "\u007f"
      KeyEvent.KEYCODE_ENTER, KeyEvent.KEYCODE_NUMPAD_ENTER -> if (alt) "$ESC\r" else null
      else -> typed(keyCode, unicode, ctrl, alt)
    }
  }

  private fun typed(keyCode: Int, unicode: Int, ctrl: Boolean, alt: Boolean): String? {
    val text = when {
      ctrl -> controlChar(keyCode) ?: return null
      alt && unicode > 0 -> String(Character.toChars(unicode))
      else -> return null
    }
    return if (alt) ESC + text else text
  }

  private fun controlChar(keyCode: Int): String? = when (keyCode) {
    in KeyEvent.KEYCODE_A..KeyEvent.KEYCODE_Z -> (keyCode - KeyEvent.KEYCODE_A + 1).toChar().toString()
    KeyEvent.KEYCODE_SPACE, KeyEvent.KEYCODE_2 -> "\u0000"
    KeyEvent.KEYCODE_LEFT_BRACKET -> "\u001b"
    KeyEvent.KEYCODE_BACKSLASH -> "\u001c"
    KeyEvent.KEYCODE_RIGHT_BRACKET -> "\u001d"
    KeyEvent.KEYCODE_6 -> "\u001e"
    KeyEvent.KEYCODE_MINUS, KeyEvent.KEYCODE_SLASH -> "\u001f"
    else -> null
  }

  private fun cursorFinal(keyCode: Int): Char? = when (keyCode) {
    KeyEvent.KEYCODE_DPAD_UP -> 'A'
    KeyEvent.KEYCODE_DPAD_DOWN -> 'B'
    KeyEvent.KEYCODE_DPAD_RIGHT -> 'C'
    KeyEvent.KEYCODE_DPAD_LEFT -> 'D'
    KeyEvent.KEYCODE_MOVE_HOME -> 'H'
    KeyEvent.KEYCODE_MOVE_END -> 'F'
    else -> null
  }

  private fun tildeNumber(keyCode: Int): Int? = when (keyCode) {
    KeyEvent.KEYCODE_INSERT -> 2
    KeyEvent.KEYCODE_FORWARD_DEL -> 3
    KeyEvent.KEYCODE_PAGE_UP -> 5
    KeyEvent.KEYCODE_PAGE_DOWN -> 6
    else -> null
  }

  private fun tilde(number: Int, param: Int): String =
    if (param > 1) "$ESC[$number;$param~" else "$ESC[$number~"
}
