package cloud.paperboat.app.terminal

import android.view.inputmethod.EditorInfo
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

class TerminalImeOptionsTest {
  @Test
  fun noActionKeyAndEnterIsNotAnAction() {
    val options = TerminalImeOptions.plainEnter(EditorInfo.IME_ACTION_SEND or EditorInfo.IME_FLAG_NO_FULLSCREEN)
    assertEquals(EditorInfo.IME_ACTION_UNSPECIFIED, options and EditorInfo.IME_MASK_ACTION)
    assertTrue(options and EditorInfo.IME_FLAG_NO_ENTER_ACTION != 0)
    assertTrue(options and EditorInfo.IME_FLAG_NO_FULLSCREEN != 0)
  }

  @Test
  fun whatTextViewAddsIsRemoved() {
    // TextView turns an unspecified action of a single line into Done (or Next); the terminal wants neither.
    val options = TerminalImeOptions.plainEnter(EditorInfo.IME_ACTION_DONE)
    assertEquals(EditorInfo.IME_ACTION_UNSPECIFIED, options and EditorInfo.IME_MASK_ACTION)
  }
}
