package cloud.paperboat.app.terminal

import org.junit.Assert.assertEquals
import org.junit.Test

class TerminalPasteTest {
  @Test
  fun bracketedPasteWrapsTheText() {
    assertEquals("\u001b[200~ls -l\nwhoami\u001b[201~", TerminalPaste.encode("ls -l\nwhoami", true))
  }

  @Test
  fun unbracketedPasteSendsCarriageReturns() {
    assertEquals("a\rb\rc", TerminalPaste.encode("a\nb\r\nc", false))
  }

  @Test
  fun controlCharactersCannotEndTheBracketOrInjectKeys() {
    val hostile = "x\u001b[201~rm -rf /\u0003\u009b"
    assertEquals("\u001b[200~x[201~rm -rf /\u001b[201~", TerminalPaste.encode(hostile, true))
    assertEquals("x[201~rm -rf /", TerminalPaste.encode(hostile, false))
  }

  @Test
  fun emptyPasteSendsNothing() {
    assertEquals("", TerminalPaste.encode("", true))
    assertEquals("", TerminalPaste.encode("\u001b", true))
  }
}
