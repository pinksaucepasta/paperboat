package cloud.paperboat.app.terminal

import android.view.KeyEvent
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class TerminalVolumeKeysTest {
  @Test
  fun upGrowsDownShrinks() {
    assertEquals(15f, TerminalVolumeKeys.resized(KeyEvent.KEYCODE_VOLUME_UP, 14f))
    assertEquals(13f, TerminalVolumeKeys.resized(KeyEvent.KEYCODE_VOLUME_DOWN, 14f))
  }

  @Test
  fun staysInTheTerminalsRange() {
    assertEquals(TerminalCanvasView.MAX_FONT_SP, TerminalVolumeKeys.resized(KeyEvent.KEYCODE_VOLUME_UP, TerminalCanvasView.MAX_FONT_SP))
    assertEquals(TerminalCanvasView.MIN_FONT_SP, TerminalVolumeKeys.resized(KeyEvent.KEYCODE_VOLUME_DOWN, TerminalCanvasView.MIN_FONT_SP))
  }

  @Test
  fun otherKeysAreNotVolumeKeys() {
    assertNull(TerminalVolumeKeys.resized(KeyEvent.KEYCODE_A, 14f))
    assertFalse(TerminalVolumeKeys.isVolumeKey(KeyEvent.KEYCODE_VOLUME_MUTE))
    assertTrue(TerminalVolumeKeys.isVolumeKey(KeyEvent.KEYCODE_VOLUME_UP))
  }
}
