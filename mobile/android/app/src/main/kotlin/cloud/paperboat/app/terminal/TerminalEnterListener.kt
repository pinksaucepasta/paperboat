package cloud.paperboat.app.terminal

// Adapted from T3 Code (MIT): apps/mobile/modules/t3-terminal/android/src/main/java/expo/modules/t3terminal/TerminalEnterListener.kt

import android.view.KeyEvent
import android.view.inputmethod.EditorInfo
import android.widget.TextView

/**
 * Enter from a keyboard that still sends an editor action although the input asks for none. The terminal's input
 * sets IME_FLAG_NO_ENTER_ACTION, so the usual soft Enter is a key event the view sends itself; this is the fallback
 * for a keyboard that ignores the flag (Termux has only the key path, TerminalView.java:339-341).
 */
internal class TerminalEnterListener(
  private val isReadOnly: () -> Boolean,
  private val sendEnter: () -> Unit
) : TextView.OnEditorActionListener {
  override fun onEditorAction(view: TextView?, actionId: Int, event: KeyEvent?): Boolean {
    if (isReadOnly()) return true
    val isKeyUp = event?.action == KeyEvent.ACTION_UP
    val isImeAction = actionId in ENTER_ACTIONS && !isKeyUp
    val isHardwareEnter = event?.keyCode == KeyEvent.KEYCODE_ENTER ||
      event?.keyCode == KeyEvent.KEYCODE_NUMPAD_ENTER
    if (isImeAction || (isHardwareEnter && !isKeyUp)) sendEnter()
    // An unconsumed Enter key-up makes a single-line TextView move focus to
    // the next view, so the terminal stops receiving keys.
    return isImeAction || isHardwareEnter
  }

  private companion object {
    val ENTER_ACTIONS = setOf(
      EditorInfo.IME_ACTION_SEND,
      EditorInfo.IME_ACTION_DONE,
      EditorInfo.IME_ACTION_GO,
      EditorInfo.IME_ACTION_NEXT,
      EditorInfo.IME_ACTION_SEARCH,
    )
  }
}
