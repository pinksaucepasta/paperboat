package cloud.paperboat.app.terminal

import org.junit.Assert.assertEquals
import org.junit.Test

class TerminalAnnouncerTest {
  @Test
  fun announcesOnlyNewLines() {
    val before = listOf("$ ls", "a b", "$ ")
    val after = listOf("$ ls", "a b", "c d", "$ ")
    assertEquals("c d", TerminalAnnouncer.added(before, after, cursorRow = 3))
  }

  @Test
  fun scrolledOutputIsNotRepeated() {
    val before = listOf("one", "two", "three")
    val after = listOf("two", "three", "four")
    assertEquals("four", TerminalAnnouncer.added(before, after, cursorRow = 2 + 1))
  }

  @Test
  fun theLineBeingTypedIsLeftOut() {
    val before = listOf("out", "$ l")
    val after = listOf("out", "$ ls")
    assertEquals("", TerminalAnnouncer.added(before, after, cursorRow = 1))
  }

  @Test
  fun aRepeatedLineIsAnnouncedAgain() {
    val before = listOf("ok", "")
    val after = listOf("ok", "ok", "")
    assertEquals("ok", TerminalAnnouncer.added(before, after, cursorRow = 2))
  }

  @Test
  fun isBounded() {
    val after = List(500) { "line number $it of the output" }
    assertEquals(TerminalAnnouncer.MAX_CHARS, TerminalAnnouncer.added(emptyList(), after, cursorRow = -1).length)
  }
}
