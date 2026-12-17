package cloud.paperboat.app.terminal

import android.view.KeyEvent
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

class TerminalKeyEncoderTest {
  private val shift = KeyEvent.META_SHIFT_ON
  private val alt = KeyEvent.META_ALT_ON
  private val ctrl = KeyEvent.META_CTRL_ON

  private fun encode(keyCode: Int, meta: Int = 0, unicode: Int = 0, appCursor: Boolean = false) =
    TerminalKeyEncoder.encode(keyCode, meta, unicode, appCursor)

  @Test
  fun arrowsFollowCursorKeyMode() {
    assertEquals("\u001b[A", encode(KeyEvent.KEYCODE_DPAD_UP))
    assertEquals("\u001bOA", encode(KeyEvent.KEYCODE_DPAD_UP, appCursor = true))
    assertEquals("\u001b[D", encode(KeyEvent.KEYCODE_DPAD_LEFT))
    assertEquals("\u001bOH", encode(KeyEvent.KEYCODE_MOVE_HOME, appCursor = true))
  }

  @Test
  fun modifiedArrowsUseTheXtermParameter() {
    assertEquals("\u001b[1;2A", encode(KeyEvent.KEYCODE_DPAD_UP, shift))
    assertEquals("\u001b[1;3C", encode(KeyEvent.KEYCODE_DPAD_RIGHT, alt))
    assertEquals("\u001b[1;5D", encode(KeyEvent.KEYCODE_DPAD_LEFT, ctrl))
    assertEquals("\u001b[1;6F", encode(KeyEvent.KEYCODE_MOVE_END, ctrl or shift, appCursor = true))
  }

  @Test
  fun editingKeys() {
    assertEquals("\u001b[2~", encode(KeyEvent.KEYCODE_INSERT))
    assertEquals("\u001b[3~", encode(KeyEvent.KEYCODE_FORWARD_DEL))
    assertEquals("\u001b[5~", encode(KeyEvent.KEYCODE_PAGE_UP))
    assertEquals("\u001b[6;5~", encode(KeyEvent.KEYCODE_PAGE_DOWN, ctrl))
    assertEquals("\u001b[3;3~", encode(KeyEvent.KEYCODE_FORWARD_DEL, alt))
  }

  @Test
  fun functionKeys() {
    assertEquals("\u001bOP", encode(KeyEvent.KEYCODE_F1))
    assertEquals("\u001b[1;2S", encode(KeyEvent.KEYCODE_F4, shift))
    assertEquals("\u001b[15~", encode(KeyEvent.KEYCODE_F5))
    assertEquals("\u001b[24~", encode(KeyEvent.KEYCODE_F12))
    assertEquals("\u001b[20;5~", encode(KeyEvent.KEYCODE_F9, ctrl))
  }

  @Test
  fun controlCombos() {
    assertEquals("\u0003", encode(KeyEvent.KEYCODE_C, ctrl, 'c'.code))
    assertEquals("\u001a", encode(KeyEvent.KEYCODE_Z, ctrl, 'z'.code))
    assertEquals("\u0000", encode(KeyEvent.KEYCODE_SPACE, ctrl))
    assertEquals("\u001d", encode(KeyEvent.KEYCODE_RIGHT_BRACKET, ctrl))
    assertEquals("\u001b\u0003", encode(KeyEvent.KEYCODE_C, ctrl or alt, 'c'.code))
  }

  @Test
  fun altSendsAnEscPrefix() {
    assertEquals("\u001bx", encode(KeyEvent.KEYCODE_X, alt, 'x'.code))
    assertEquals("\u001bX", encode(KeyEvent.KEYCODE_X, alt or shift, 'X'.code))
    assertEquals("\u001b\r", encode(KeyEvent.KEYCODE_ENTER, alt))
    assertEquals("\u001b\u007f", encode(KeyEvent.KEYCODE_DEL, alt))
  }

  @Test
  fun tabEscapeAndBackspace() {
    assertEquals("\t", encode(KeyEvent.KEYCODE_TAB))
    assertEquals("\u001b[Z", encode(KeyEvent.KEYCODE_TAB, shift))
    assertEquals("\u001b", encode(KeyEvent.KEYCODE_ESCAPE))
    assertEquals("\u007f", encode(KeyEvent.KEYCODE_DEL))
    assertEquals("\b", encode(KeyEvent.KEYCODE_DEL, ctrl))
  }

  @Test
  fun plainTextAndPlainEnterAreLeftToTheInput() {
    assertNull(encode(KeyEvent.KEYCODE_A, 0, 'a'.code))
    assertNull(encode(KeyEvent.KEYCODE_A, shift, 'A'.code))
    assertNull(encode(KeyEvent.KEYCODE_ENTER))
    assertNull(encode(KeyEvent.KEYCODE_CTRL_LEFT, ctrl))
  }

  @Test
  fun rowKeyNamesIncludeFunctionInsertAndDelete() {
    assertEquals(KeyEvent.KEYCODE_F1, TerminalKeyEncoder.keyCode("f1"))
    assertEquals(KeyEvent.KEYCODE_F12, TerminalKeyEncoder.keyCode("f12"))
    assertEquals(KeyEvent.KEYCODE_INSERT, TerminalKeyEncoder.keyCode("insert"))
    assertEquals(KeyEvent.KEYCODE_FORWARD_DEL, TerminalKeyEncoder.keyCode("delete"))
    assertNull(TerminalKeyEncoder.keyCode("f0"))
    assertNull(TerminalKeyEncoder.keyCode("f13"))
    assertNull(TerminalKeyEncoder.keyCode("f"))
    assertNull(TerminalKeyEncoder.keyCode("fx"))
    assertEquals("\u001bOP", encode(KeyEvent.KEYCODE_F1))
    assertEquals("\u001b[24~", encode(KeyEvent.KEYCODE_F12))
    assertEquals("\u001b[3~", encode(KeyEvent.KEYCODE_FORWARD_DEL))
    assertEquals("\u001b[2~", encode(KeyEvent.KEYCODE_INSERT))
  }
}
