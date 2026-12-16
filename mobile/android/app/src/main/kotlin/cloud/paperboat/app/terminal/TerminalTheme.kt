package cloud.paperboat.app.terminal

// Paperboat Dark / Light terminal themes, copied from the console (console/lib/terminal/themes.ts).
internal class TerminalTheme(
  val foreground: Int,
  val background: Int,
  val cursor: Int,
  val selection: Int,
  val palette: IntArray
) {
  companion object {
    private fun rgb(value: Int): Int = 0xFF000000.toInt() or value

    val DARK = TerminalTheme(
      foreground = rgb(0xF5F5F5),
      background = rgb(0x121212),
      cursor = rgb(0x4275F8),
      selection = rgb(0x203566),
      palette = intArrayOf(
        0x2E2E2E, 0xF75D5C, 0x22C373, 0xF7AC4D, 0x4275F8, 0xBB8AEF, 0x04BBC3, 0xC4C4C4,
        0x808080, 0xFFABA3, 0x68E099, 0xFAD779, 0xA8C4FE, 0xD5B2FF, 0x10DEE7, 0xF5F5F5,
      ).map(::rgb).toIntArray(),
    )

    val LIGHT = TerminalTheme(
      foreground = rgb(0x0D0D0D),
      background = rgb(0xFFFFFF),
      cursor = rgb(0x1D52EB),
      selection = rgb(0xCEDEFF),
      palette = intArrayOf(
        0x0D0D0D, 0xDC2627, 0x057743, 0x855904, 0x1D52EB, 0x7A41AF, 0x057176, 0x6C6C6C,
        0x555555, 0xE64343, 0x069253, 0xA46E01, 0x4275F8, 0x925AC9, 0x048B91, 0x868686,
      ).map(::rgb).toIntArray(),
    )

    fun of(dark: Boolean): TerminalTheme = if (dark) DARK else LIGHT
  }
}
