package cloud.paperboat.app.terminal

import android.view.KeyEvent

/**
 * The sticky Ctrl/Alt latch of the extra-keys row, and the one place every typed key becomes bytes.
 * The latch applies to the next key from the row, the IME (committed text) or a hardware keyboard,
 * exactly once; [onLatchChanged] tells Dart when a key used it up so the row's chip un-highlights.
 * Design from Termux: terminal-view TerminalView.java readControlKey/readAltKey, and
 * termux-shared extrakeys ExtraKeysView (the row's keys use the same encoder as the keyboard).
 * Main thread only.
 */
internal class TerminalKeys(
  private val appCursorKeys: () -> Boolean,
  private val onLatchChanged: (ctrl: Boolean, alt: Boolean) -> Unit
) {
  private var ctrl = false
  private var alt = false

  /** The row's Ctrl/Alt chips changed. Dart already shows them, so no event goes back. */
  fun latch(ctrl: Boolean, alt: Boolean) {
    this.ctrl = ctrl
    this.alt = alt
  }

  /** A row key by name; null for an unknown name or a key with no bytes. */
  fun rowKey(name: String): String? {
    val keyCode = TerminalKeyEncoder.keyCode(name) ?: return null
    return hardwareKey(keyCode, 0, 0, down = true)
  }

  /** Text the IME committed or the row typed: the first character takes the latch. */
  fun commit(text: String): String {
    if (text.isEmpty() || !(ctrl || alt)) return text
    val first = text.offsetByCodePoints(0, 1)
    val head = text.substring(0, first)
    val control = if (ctrl && head.length == 1) controlCode(head[0].code) else null
    val sequence = (if (alt) "\u001b" else "") + (control?.toChar()?.toString() ?: head) + text.substring(first)
    used()
    return sequence
  }

  /**
   * Bytes for a hardware key (or a row key), null when the text input handles it. The latch joins
   * the key's own meta state and is used up only by a key that produced bytes, on key down.
   */
  fun hardwareKey(keyCode: Int, meta: Int, unicode: Int, down: Boolean): String? {
    val latch = (if (ctrl) KeyEvent.META_CTRL_ON else 0) or (if (alt) KeyEvent.META_ALT_ON else 0)
    val sequence = TerminalKeyEncoder.encode(keyCode, meta or latch, unicode, appCursorKeys()) ?: return null
    if (down && latch != 0) used()
    return sequence
  }

  private fun used() {
    ctrl = false
    alt = false
    onLatchChanged(false, false)
  }

  private fun controlCode(c: Int): Int? = when (c) {
    in 'a'.code..'z'.code, in '@'.code..'_'.code -> c and 0x1f
    ' '.code -> 0
    '/'.code -> 0x1f
    '?'.code -> 0x7f
    else -> null
  }
}
