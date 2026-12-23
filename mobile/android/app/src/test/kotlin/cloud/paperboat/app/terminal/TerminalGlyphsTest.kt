package cloud.paperboat.app.terminal

import android.content.Context
import android.graphics.Bitmap
import android.graphics.Canvas
import java.nio.ByteBuffer
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode

private const val WHITE = 0xFFFFFFFF.toInt()
private const val BLACK = 0xFF000000.toInt()
private const val BLUE = 0xFF0000FF.toInt()

@RunWith(RobolectricTestRunner::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE) // real pixels
@Config(sdk = [34], qualifiers = "w411dp-h914dp-420dpi") // a Pixel 6a
class TerminalGlyphsTest {
  private val glyphs = TerminalGlyphs()

  /** The mask's opacity, by row and column. */
  private fun mask(text: String, width: Int, height: Int): Array<IntArray> {
    val mask = glyphs.mask(text, width, height)!!
    val bytes = ByteBuffer.allocate(mask.allocationByteCount)
    mask.copyPixelsToBuffer(bytes)
    return Array(height) { y -> IntArray(width) { x -> bytes.get(y * mask.rowBytes + x).toInt() and 0xFF } }
  }

  private val drawn = (0x2500..0x1FBAF).filter(TerminalGlyphs::drawn)
  private val cells = listOf(19 to 48, 10 to 21, 9 to 24, 5 to 13)

  @Test
  fun everyCharacterHasItsOwnShapeAndTheFontDrawsTheRest() {
    assertEquals(160 + 256 + 8 + 175, drawn.size)
    val shapes = HashMap<String, Int>()
    for (code in drawn) {
      val shape = mask(Character.toString(code), 19, 48)
      if (code != 0x2800) assertTrue("U+%X is empty".format(code), shape.any { row -> row.any { it != 0 } })
      val same = shapes.put(shape.joinToString { it.joinToString() }, code)
      // Inverse medium shade is medium shade: the tint is even.
      if (code != 0x1FB90) assertNull("U+%X looks like U+%X".format(code, same ?: 0), same)
    }
    for (text in listOf("a", " ", "é", "漢", "→", "\u25A0", "\uE0A0", "─\u0301")) assertNull(text, glyphs.mask(text, 19, 48))
  }

  @Test
  fun straightCharactersHaveNoSoftEdge() {
    val straight = (0x2500..0x259F) - (0x256D..0x2573) - (0x2591..0x2593) + (0x2800..0x28FF) + (0x1FB00..0x1FB3B) + (0x1FB70..0x1FB8B)
    for ((width, height) in cells) for (code in straight) {
      for (row in mask(Character.toString(code), width, height)) {
        assertTrue("U+%X in %dx%d".format(code, width, height), row.all { it == 0 || it == 0xFF })
      }
    }
  }

  @Test
  fun neighboursMeet() {
    for ((width, height) in cells) {
      fun column(text: String, x: Int) = mask(text, width, height).map { it[x] }
      fun row(text: String, y: Int) = mask(text, width, height)[y].toList()
      for (text in listOf("├", "┌", "└", "┬", "┴", "┼", "╭", "╰", "╶")) assertEquals(text, column("─", 0), column(text, width - 1))
      for (text in listOf("┤", "┐", "┘", "╮", "╯", "╴")) assertEquals(text, column("─", width - 1), column(text, 0))
      for (text in listOf("┌", "┐", "┬", "├", "╭", "╮", "╷")) assertEquals(text, row("│", 0), row(text, height - 1))
      for (text in listOf("└", "┘", "┴", "┤", "╰", "╯", "╵")) assertEquals(text, row("│", height - 1), row(text, 0))
      for (text in listOf("╠", "╔", "╚", "╬", "╞")) assertEquals(text, column("═", 0), column(text, width - 1))
      for (text in listOf("╦", "╔", "╗", "╬", "╥")) assertEquals(text, row("║", 0), row(text, height - 1))
      for (text in listOf("╒", "╤", "╪", "╞", "╡")) assertEquals(text, row("│", 0), row(text, height - 1))
      for (text in listOf("╓", "╟", "╫", "╨", "╙")) assertEquals(text, column("─", 0), column(text, width - 1))
      for ((one, other) in listOf("▀" to "▄", "▌" to "▐", "▘" to "▟", "▝" to "▙", "▖" to "▜", "▗" to "▛", "▚" to "▞", "▔" to "▇")) {
        val rest = mask(other, width, height)
        mask(one, width, height).forEachIndexed { y, line -> line.forEachIndexed { x, a -> assertEquals("$one$other", 0xFF, a + rest[y][x]) } }
      }
    }
  }

  @Test
  fun boldLinesAreHeavy() {
    fun bytes(text: String, bold: Boolean) = glyphs.mask(text, 19, 48, bold)!!.let { mask -> ByteArray(mask.allocationByteCount).also { mask.copyPixelsToBuffer(ByteBuffer.wrap(it)) } }
    for ((light, heavy) in listOf("─" to "━", "┌" to "┏", "┼" to "╋")) assertArrayEquals(light, bytes(heavy, false), bytes(light, true))
    assertArrayEquals(bytes("█", false), bytes("█", true))
  }

  private val context: Context get() = RuntimeEnvironment.getApplication()

  private fun frame(cols: Int, rows: Int, background: Int = BLACK, cell: (Int) -> String) = TerminalFrame(
    cols = cols, rows = rows, cursorX = 0, cursorY = 0, cursorVisible = false, cursorStyle = 1, cursorBlinking = false,
    scrolled = false, foreground = WHITE, background = BLACK, cursorColor = BLUE, cellForegrounds = IntArray(cols * rows) { WHITE },
    cellBackgrounds = IntArray(cols * rows) { background }, cellFlags = IntArray(cols * rows), cellText = Array(cols * rows, cell),
  )

  private fun draw(shown: TerminalFrame, hosted: Boolean = false): Pair<TerminalCanvasView, Bitmap> {
    val view = TerminalCanvasView(context)
    view.fontSizeSp = 12f
    view.hosted = hosted
    view.layout(0, 0, 1080, 1800)
    view.setFrame(shown)
    val picture = Bitmap.createBitmap(1080, 1800, Bitmap.Config.ARGB_8888)
    view.draw(Canvas(picture))
    return view to picture
  }

  @Test
  fun blocksFillTheScreenWithoutSeamsAtEverySize() {
    // 54 columns are this phone's own; 97 are another window's, which fit no whole number of pixels.
    for ((cols, hosted) in listOf(54 to false, 97 to true, 200 to true)) {
      val (_, picture) = draw(frame(cols, 10) { "█" }, hosted)
      val row = IntArray(1080)
      picture.getPixels(row, 0, 1080, 0, 40, 1080, 1)
      val first = row.indexOf(WHITE)
      val last = row.lastIndexOf(WHITE)
      assertEquals("$cols columns", 21, first) // the padding, 8 dp
      assertTrue("$cols columns", last > 1000)
      for (x in first..last) assertEquals("column pixel $x of $cols", WHITE, row[x])
      val down = IntArray(1800)
      picture.getPixels(down, 0, 1, 500, 0, 1, 1800)
      for (y in down.indexOf(WHITE)..down.lastIndexOf(WHITE)) assertEquals("row pixel $y of $cols", WHITE, down[y])
    }
  }

  @Test
  fun aWideCharacterIsNotCutByTheNextCellsBackground() {
    val (view, picture) = draw(frame(4, 1, background = BLUE) { if (it == 0) "漢" else "" })
    val x = 21 + view.cellWidthPx.toInt()
    val pixels = IntArray((view.cellWidthPx * view.cellHeightPx).toInt())
    picture.getPixels(pixels, 0, view.cellWidthPx.toInt(), x, 21, view.cellWidthPx.toInt(), view.cellHeightPx.toInt())
    assertTrue(pixels.any { it != BLUE })
    assertNotEquals(BLACK, pixels[0])
  }
}
