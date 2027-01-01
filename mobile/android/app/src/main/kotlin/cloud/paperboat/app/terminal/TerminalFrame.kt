package cloud.paperboat.app.terminal

// Adapted from T3 Code (MIT): apps/mobile/modules/t3-terminal/android/src/main/java/expo/modules/t3terminal/TerminalFrame.kt

import java.nio.ByteBuffer
import java.nio.ByteOrder
import kotlin.math.max

internal data class TerminalFrame(
  val cols: Int,
  val rows: Int,
  val cursorX: Int,
  val cursorY: Int,
  val cursorVisible: Boolean,
  val cursorStyle: Int,
  val cursorBlinking: Boolean,
  /** The person scrolled up: this is not the live screen. */
  val scrolled: Boolean,
  val foreground: Int,
  val background: Int,
  val cursorColor: Int,
  val cellForegrounds: IntArray,
  val cellBackgrounds: IntArray,
  val cellFlags: IntArray,
  val cellText: Array<String>
) {
  /** The text of each row, without trailing blanks: what a screen reader reads. A wide character is read once. */
  fun lines(): List<String> = List(rows) { row ->
    val line = StringBuilder()
    for (column in 0 until cols) {
      val index = row * cols + column
      if (cellFlags[index] and FLAG_SPACER != 0) continue
      line.append(if (cellFlags[index] and FLAG_INVISIBLE != 0) " " else cellText[index].ifEmpty { " " })
    }
    line.toString().trimEnd()
  }

  /** The rows down to the cursor or the last one that shows something. */
  fun usedRows(): Int {
    val last = (cols * rows - 1 downTo 0).firstOrNull { cellText[it].isNotBlank() || cellBackgrounds[it] != background } ?: 0
    return max(last / cols, if (cursorVisible) cursorY else 0) + 1
  }

  /** How many rows the picture moves up so that its last used row stays above what covers the view's lower part. */
  fun rowsToLift(visibleRows: Int): Int = if (scrolled) 0 else max(0, usedRows() - visibleRows)

  companion object {
    private const val FLAG_INVISIBLE = 1 shl 4
    private const val FLAG_SPACER = 1 shl 9
    private const val MAGIC = 0x54564250
    private const val VERSION = 1
    private const val HEADER_BYTES = 32
    private const val CELL_HEADER_BYTES = 12

    @Suppress("ReturnCount")
    fun decode(bytes: ByteArray): TerminalFrame? {
      if (bytes.size < HEADER_BYTES) return null
      val buffer = ByteBuffer.wrap(bytes).order(ByteOrder.LITTLE_ENDIAN)
      if (buffer.int != MAGIC || buffer.short.toInt() != VERSION) return null

      val cols = buffer.short.toInt() and 0xFFFF
      val rows = buffer.short.toInt() and 0xFFFF
      val cursorX = buffer.short.toInt() and 0xFFFF
      val cursorY = buffer.short.toInt() and 0xFFFF
      val cursorVisible = buffer.get().toInt() != 0
      val cursorStyle = buffer.get().toInt() and 0xFF
      val cursorBlinking = buffer.get().toInt() != 0
      val scrolled = buffer.get().toInt() != 0
      val foreground = buffer.int
      val background = buffer.int
      val cursorColor = buffer.int
      val cellCount = cols * rows
      val foregrounds = IntArray(cellCount)
      val backgrounds = IntArray(cellCount)
      val flags = IntArray(cellCount)
      val text = Array(cellCount) { "" }

      for (index in 0 until cellCount) {
        if (buffer.remaining() < CELL_HEADER_BYTES) return null
        foregrounds[index] = buffer.int
        backgrounds[index] = buffer.int
        flags[index] = buffer.short.toInt() and 0xFFFF
        val textLength = buffer.short.toInt() and 0xFFFF
        if (buffer.remaining() < textLength) return null
        if (textLength > 0) {
          text[index] = String(bytes, buffer.position(), textLength, Charsets.UTF_8)
          buffer.position(buffer.position() + textLength)
        }
      }

      return TerminalFrame(
        cols = cols,
        rows = rows,
        cursorX = cursorX,
        cursorY = cursorY,
        cursorVisible = cursorVisible,
        cursorStyle = cursorStyle,
        cursorBlinking = cursorBlinking,
        scrolled = scrolled,
        foreground = foreground,
        background = background,
        cursorColor = cursorColor,
        cellForegrounds = foregrounds,
        cellBackgrounds = backgrounds,
        cellFlags = flags,
        cellText = text,
      )
    }
  }
}
