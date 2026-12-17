package cloud.paperboat.app.terminal

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

class TerminalTraversalTest {
  private val text = "git status"

  @Test
  fun charactersForwardAndBack() {
    assertEquals(TerminalTraversal.Move(0, 1), TerminalTraversal.move(text, 0, TerminalTraversal.CHARACTER, true))
    assertEquals(TerminalTraversal.Move(3, 4), TerminalTraversal.move(text, 3, TerminalTraversal.CHARACTER, true))
    assertEquals(TerminalTraversal.Move(2, 3), TerminalTraversal.move(text, 3, TerminalTraversal.CHARACTER, false))
    assertNull(TerminalTraversal.move(text, text.length, TerminalTraversal.CHARACTER, true))
    assertNull(TerminalTraversal.move(text, 0, TerminalTraversal.CHARACTER, false))
  }

  @Test
  fun aWholeEmojiIsOneCharacter() {
    val emoji = "a\uD83D\uDE00b"
    assertEquals(TerminalTraversal.Move(1, 3), TerminalTraversal.move(emoji, 1, TerminalTraversal.CHARACTER, true))
  }

  @Test
  fun wordsSkipTheSpacesBetweenThem() {
    assertEquals(TerminalTraversal.Move(0, 3), TerminalTraversal.move(text, 0, TerminalTraversal.WORD, true))
    assertEquals(TerminalTraversal.Move(4, 10), TerminalTraversal.move(text, 3, TerminalTraversal.WORD, true))
    assertEquals(TerminalTraversal.Move(0, 3), TerminalTraversal.move(text, 4, TerminalTraversal.WORD, false))
    assertNull(TerminalTraversal.move(text, 10, TerminalTraversal.WORD, true))
  }

  @Test
  fun aWordStartedInTheMiddleIsReadFromTheCursor() {
    assertEquals(TerminalTraversal.Move(5, 10), TerminalTraversal.move(text, 5, TerminalTraversal.WORD, true))
  }

  @Test
  fun otherGranularitiesAreTheWholeRow() {
    assertEquals(TerminalTraversal.Move(0, 10), TerminalTraversal.move(text, 0, 4, true))
    assertEquals(TerminalTraversal.Move(0, 10), TerminalTraversal.move(text, 10, 4, false))
    assertNull(TerminalTraversal.move(text, 10, 4, true))
  }

  @Test
  fun anEmptyRowHasNothingToRead() {
    assertNull(TerminalTraversal.move("", 0, TerminalTraversal.CHARACTER, true))
  }
}
