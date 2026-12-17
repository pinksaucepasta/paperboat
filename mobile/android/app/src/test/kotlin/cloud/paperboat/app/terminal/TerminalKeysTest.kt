package cloud.paperboat.app.terminal

import android.view.KeyEvent
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

class TerminalKeysTest {
  private var appCursor = false
  private val latchEvents = mutableListOf<Pair<Boolean, Boolean>>()
  private val keys = TerminalKeys({ appCursor }) { ctrl, alt -> latchEvents.add(ctrl to alt) }

  @Test
  fun latchedCtrlMakesTheNextCommittedLetterAControlCharacter() {
    keys.latch(ctrl = true, alt = false)
    assertEquals("\u0003", keys.commit("c"))
    assertEquals(listOf(false to false), latchEvents)
    assertEquals("c", keys.commit("c")) // used exactly once
    assertEquals(1, latchEvents.size)
  }

  @Test
  fun latchedAltPrefixesEscapeOnce() {
    keys.latch(ctrl = false, alt = true)
    assertEquals("\u001bx", keys.commit("x"))
    assertEquals("x", keys.commit("x"))
    assertEquals(listOf(false to false), latchEvents)
  }

  @Test
  fun ctrlAndAltTogetherAndOnlyTheFirstCharacterTakeTheLatch() {
    keys.latch(ctrl = true, alt = true)
    assertEquals("\u001b\u0003", keys.commit("c"))
    keys.latch(ctrl = true, alt = false)
    assertEquals("\u0003bc", keys.commit("cbc"))
  }

  @Test
  fun ctrlLeavesCharactersWithoutAControlCodeAlone() {
    keys.latch(ctrl = true, alt = false)
    assertEquals("1", keys.commit("1"))
    assertEquals(listOf(false to false), latchEvents)
    keys.latch(ctrl = true, alt = false)
    assertEquals("\u001f", keys.commit("/"))
  }

  @Test
  fun rowArrowsFollowCursorKeyMode() {
    assertEquals("\u001b[A", keys.rowKey("up"))
    appCursor = true
    assertEquals("\u001bOA", keys.rowKey("up"))
    assertEquals("\u001bOH", keys.rowKey("home"))
    assertEquals("\u001b[6~", keys.rowKey("pageDown"))
    assertNull(keys.rowKey("nope"))
  }

  @Test
  fun latchesCombineWithRowKeysAndAreUsedUp() {
    appCursor = true
    keys.latch(ctrl = true, alt = false)
    assertEquals("\u001b[1;5A", keys.rowKey("up"))
    assertEquals(listOf(false to false), latchEvents)
    assertEquals("\u001bOA", keys.rowKey("up"))
    keys.latch(ctrl = false, alt = true)
    assertEquals("\u001b\t", keys.rowKey("tab"))
  }

  @Test
  fun hardwareKeysTakeTheLatchOnKeyDownOnly() {
    keys.latch(ctrl = true, alt = false)
    assertEquals("\u0003", keys.hardwareKey(KeyEvent.KEYCODE_C, 0, 'c'.code, down = true))
    assertEquals(listOf(false to false), latchEvents)
    keys.latch(ctrl = false, alt = true)
    assertNull(keys.hardwareKey(KeyEvent.KEYCODE_ALT_LEFT, KeyEvent.META_ALT_ON, 0, down = true)) // a modifier is no key
    assertEquals("\u001bx", keys.hardwareKey(KeyEvent.KEYCODE_X, 0, 'x'.code, down = true))
    assertEquals(2, latchEvents.size)
  }

  @Test
  fun aKeyUpKeepsTheLatch() {
    keys.latch(ctrl = true, alt = false)
    assertEquals("\u0003", keys.hardwareKey(KeyEvent.KEYCODE_C, 0, 'c'.code, down = false))
    assertEquals(emptyList<Pair<Boolean, Boolean>>(), latchEvents)
    assertEquals("\u0003", keys.commit("c"))
  }

  @Test
  fun aLockedModifierStaysOnAfterAKeyAndTheEventSaysSo() {
    keys.latch(ctrl = true, alt = true, ctrlLock = true, altLock = false)
    assertEquals("\u001b\u0003", keys.commit("c"))
    assertEquals(listOf(true to false), latchEvents)
    assertEquals("\u0003", keys.commit("c")) // ctrl still locked, alt used up
    assertEquals("\u0003", keys.commit("c"))
    keys.latch(ctrl = false, alt = false)
    assertEquals("c", keys.commit("c"))
  }

  @Test
  fun aLockOnAModifierThatIsOffMeansNothing() {
    keys.latch(ctrl = false, alt = false, ctrlLock = true, altLock = true)
    assertEquals("c", keys.commit("c"))
    assertEquals(emptyList<Pair<Boolean, Boolean>>(), latchEvents)
  }

  @Test
  fun aNewlineFromTheKeyboardIsEnterCarriageReturn() {
    assertEquals("\r", keys.commit("\n"))
    assertEquals("ls\r", keys.commit("ls\n"))
  }

  @Test
  fun backspaceIsARowKey() {
    assertEquals("\u007f", keys.rowKey("backspace"))
  }
}
