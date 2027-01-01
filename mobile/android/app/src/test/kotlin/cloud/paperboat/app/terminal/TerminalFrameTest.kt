package cloud.paperboat.app.terminal

import java.nio.ByteBuffer
import java.nio.ByteOrder
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class TerminalFrameTest {
  private val magic = 0x54564250 // "PBVT", little endian

  private fun snapshot(cols: Int, rows: Int, cells: List<Triple<Int, Int, String>>, cursorY: Int = 0, scrolled: Boolean = false): ByteArray {
    val bodies = cells.map { it.third.toByteArray(Charsets.UTF_8) }
    val buffer = ByteBuffer.allocate(30 + cells.size * 12 + bodies.sumOf { it.size })
      .order(ByteOrder.LITTLE_ENDIAN)
    buffer.putInt(magic).putShort(1).putShort(cols.toShort()).putShort(rows.toShort())
    buffer.putShort(1).putShort(cursorY.toShort())
    buffer.put(1).put(2).put(1).put(if (scrolled) 1 else 0)
    buffer.putInt(0xFFF5F5F5.toInt()).putInt(0xFF121212.toInt()).putInt(0xFF4275F8.toInt())
    cells.forEachIndexed { index, (fg, flags, _) ->
      buffer.putInt(fg).putInt(0xFF121212.toInt()).putShort(flags.toShort())
      buffer.putShort(bodies[index].size.toShort()).put(bodies[index])
    }
    return buffer.array()
  }

  @Test
  fun decodesHeaderAndCells() {
    val bytes = snapshot(2, 1, listOf(Triple(0xFFFF0000.toInt(), 1 or 256, "é"), Triple(0xFF00FF00.toInt(), 0, "")))
    val frame = TerminalFrame.decode(bytes)!!

    assertEquals(2, frame.cols)
    assertEquals(1, frame.rows)
    assertEquals(1, frame.cursorX)
    assertEquals(0, frame.cursorY)
    assertTrue(frame.cursorVisible)
    assertEquals(2, frame.cursorStyle)
    assertTrue(frame.cursorBlinking)
    assertEquals(0xFF4275F8.toInt(), frame.cursorColor)
    assertEquals(0xFF121212.toInt(), frame.background)
    assertArrayEquals(arrayOf("é", ""), frame.cellText)
    assertArrayEquals(intArrayOf(0xFFFF0000.toInt(), 0xFF00FF00.toInt()), frame.cellForegrounds)
    assertEquals(1 or 256, frame.cellFlags[0])
    assertFalse(frame.cellFlags[1] != 0)
  }

  @Test
  fun rejectsBadMagicVersionAndTruncation() {
    val good = snapshot(1, 1, listOf(Triple(0, 0, "a")))
    assertNull(TerminalFrame.decode(ByteArray(0)))
    assertNull(TerminalFrame.decode(good.copyOf(good.size - 1)))
    val badMagic = good.copyOf().also { it[0] = 0 }
    assertNull(TerminalFrame.decode(badMagic))
    val badVersion = good.copyOf().also { it[4] = 2 }
    assertNull(TerminalFrame.decode(badVersion))
  }

  @Test
  fun linesAreTheTextOfEachRowWithoutTrailingBlanks() {
    val frame = TerminalFrame.decode(
      snapshot(2, 2, listOf(Triple(0, 0, "h"), Triple(0, 0, "i"), Triple(0, 0, ""), Triple(0, 0, "x"))),
    )!!
    assertEquals(listOf("hi", " x"), frame.lines())
  }

  @Test
  fun aWideCharacterReadsAsOneWithoutASpaceAfterIt() {
    val spacer = Triple(0, 1 shl 9, "")
    val frame = TerminalFrame.decode(
      snapshot(6, 1, listOf(Triple(0, 0, "日"), spacer, Triple(0, 0, "本"), spacer, Triple(0, 0, ""), Triple(0, 0, "x"))),
    )!!
    assertEquals(listOf("日本 x"), frame.lines())
  }

  @Test
  fun invisibleCellsReadAsBlanks() {
    val frame = TerminalFrame.decode(snapshot(2, 1, listOf(Triple(0, 1 shl 4, "s"), Triple(0, 0, "x"))))!!
    assertEquals(listOf(" x"), frame.lines())
  }

  private fun screen(vararg lines: String, cursorY: Int, scrolled: Boolean = false) =
    TerminalFrame.decode(snapshot(1, lines.size, lines.map { Triple(0, 0, it) }, cursorY, scrolled))!!

  @Test
  fun theKeyboardLiftsAFullScreenByTheRowsItCoversAndALittleOutputNotAtAll() {
    assertEquals(3, screen("a", "b", "c", "d", "$", cursorY = 4).rowsToLift(2))
    assertEquals(0, screen("a", "$", "", "", "", cursorY = 1).rowsToLift(2))
    assertEquals(1, screen("a", "b", "$", "", "", cursorY = 2).rowsToLift(2))
    // A program's status line below the cursor stays in view too.
    assertEquals(3, screen("a", "", "", "", "status", cursorY = 0).rowsToLift(2))
    assertEquals(0, screen("a", "b", "c", "d", "$", cursorY = 4).rowsToLift(5))
  }

  @Test
  fun aScreenScrolledBackKeepsItsPlaceUnderTheKeyboard() {
    assertEquals(0, screen("a", "b", "c", "d", "e", cursorY = 0, scrolled = true).rowsToLift(2))
  }
}
