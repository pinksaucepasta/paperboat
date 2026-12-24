package cloud.paperboat.app.terminal

import org.junit.Assert.assertEquals
import org.junit.Test

class FrameHoldTest {
  private var now = 5_000L
  private val hold = FrameHold { now }

  @Test
  fun theLastWholeScreenStaysWhileAProgramRedraws() {
    assertEquals(0, hold.left(redrawing = false))
    assertEquals(1000, hold.left(redrawing = true))
    now += 30
    assertEquals(970, hold.left(redrawing = true))
    assertEquals(0, hold.left(redrawing = false))
    now += 5_000
    assertEquals("each redraw has its own time", 1000, hold.left(redrawing = true))
  }

  @Test
  fun aProgramThatNeverEndsItsRedrawDoesNotFreezeTheScreen() {
    hold.left(redrawing = true)
    now += 1000
    assertEquals(0, hold.left(redrawing = true))
    now += 10
    assertEquals(0, hold.left(redrawing = true))
  }
}
