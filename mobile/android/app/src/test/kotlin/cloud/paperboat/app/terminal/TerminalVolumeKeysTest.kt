package cloud.paperboat.app.terminal

import android.view.KeyEvent
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class TerminalVolumeKeysTest {
  private val range = FontRange(1f, 256f)

  @Test
  fun upGrowsDownShrinks() {
    assertEquals(15f, TerminalVolumeKeys.resized(KeyEvent.KEYCODE_VOLUME_UP, 14f, range))
    assertEquals(13f, TerminalVolumeKeys.resized(KeyEvent.KEYCODE_VOLUME_DOWN, 14f, range))
  }

  @Test
  fun reachesTheEdgesOfTheRangeAndStopsThere() {
    assertEquals(1f, TerminalVolumeKeys.resized(KeyEvent.KEYCODE_VOLUME_DOWN, 2f, range))
    assertEquals(1f, TerminalVolumeKeys.resized(KeyEvent.KEYCODE_VOLUME_DOWN, 1f, range))
    assertEquals(256f, TerminalVolumeKeys.resized(KeyEvent.KEYCODE_VOLUME_UP, 255f, range))
    assertEquals(256f, TerminalVolumeKeys.resized(KeyEvent.KEYCODE_VOLUME_UP, 256f, range))
  }

  @Test
  fun nothingIsClampedToTheOldLimits() {
    assertEquals(1f, range.clamp(1f))
    assertEquals(256f, range.clamp(256f))
    assertEquals(7f, range.clamp(7f))
    assertEquals(33f, range.clamp(33f))
  }

  @Test
  fun otherKeysAreNotVolumeKeys() {
    assertNull(TerminalVolumeKeys.resized(KeyEvent.KEYCODE_A, 14f, range))
    assertFalse(TerminalVolumeKeys.isVolumeKey(KeyEvent.KEYCODE_VOLUME_MUTE))
    assertTrue(TerminalVolumeKeys.isVolumeKey(KeyEvent.KEYCODE_VOLUME_UP))
  }
}
