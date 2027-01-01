package cloud.paperboat.app.terminal

import android.view.inputmethod.EditorInfo

/** The terminal's soft keyboard shows Enter, not Send: no action key, and the Enter key is a key event. */
internal object TerminalImeOptions {
  fun plainEnter(options: Int): Int =
    (options and EditorInfo.IME_MASK_ACTION.inv()) or EditorInfo.IME_FLAG_NO_ENTER_ACTION
}
