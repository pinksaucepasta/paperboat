package cloud.paperboat.app.terminal

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

class TerminalThemeTest {
  private fun map(palette: Any? = List(16) { it }) = mapOf(
    "foreground" to 0xF5F5F5,
    "background" to 0x121212,
    "cursor" to 0x4275F8,
    "selection" to 0x203566,
    "palette" to palette,
  )

  @Test
  fun readsAChannelMapAndMakesEveryColourOpaque() {
    val theme = TerminalTheme.fromMap(map())!!
    assertEquals(0xFFF5F5F5.toInt(), theme.foreground)
    assertEquals(0xFF121212.toInt(), theme.background)
    assertEquals(0xFF000005.toInt(), theme.palette[5])
    assertEquals(16, theme.palette.size)
  }

  @Test
  fun aLongColourFromTheChannelStillMeansTheSameColour() {
    // Dart sends an int that does not fit 32 bits as a Long.
    val theme = TerminalTheme.fromMap(map() + ("cursor" to 0xFF4275F8L))!!
    assertEquals(0xFF4275F8.toInt(), theme.cursor)
  }

  @Test
  fun refusesAMapThatIsNotATheme() {
    assertNull(TerminalTheme.fromMap(null))
    assertNull(TerminalTheme.fromMap(map(palette = List(15) { 0 })))
    assertNull(TerminalTheme.fromMap(map(palette = List(16) { "red" })))
    assertNull(TerminalTheme.fromMap(map() - "cursor"))
  }
}
