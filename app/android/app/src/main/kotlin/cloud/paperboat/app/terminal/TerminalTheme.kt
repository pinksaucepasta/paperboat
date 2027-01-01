package cloud.paperboat.app.terminal

/** A terminal's colours. The themes themselves live in Dart (terminal_themes.dart); the view is sent one as 0xRRGGBB. */
internal class TerminalTheme(
  val foreground: Int,
  val background: Int,
  val cursor: Int,
  val selection: Int,
  val palette: IntArray
) {
  companion object {
    private fun rgb(value: Int): Int = 0xFF000000.toInt() or (value and 0xFFFFFF)

    /** Paperboat Dark: what a terminal has until its view is given a theme. */
    val DEFAULT = TerminalTheme(
      foreground = rgb(0xF5F5F5),
      background = rgb(0x121212),
      cursor = rgb(0x4275F8),
      selection = rgb(0x203566),
      palette = IntArray(PALETTE_SIZE) { rgb(0xF5F5F5) },
    )

    private const val PALETTE_SIZE = 16

    /** The theme in a channel map ({foreground, background, cursor, selection, palette[16]}), or null if it is not one. */
    fun fromMap(map: Map<*, *>?): TerminalTheme? {
      fun color(key: String): Int? = (map?.get(key) as? Number)?.toInt()
      val palette = (map?.get("palette") as? List<*>)?.map { (it as? Number)?.toInt() }
      if (palette == null || palette.size != PALETTE_SIZE || palette.any { it == null }) return null
      return TerminalTheme(
        foreground = rgb(color("foreground") ?: return null),
        background = rgb(color("background") ?: return null),
        cursor = rgb(color("cursor") ?: return null),
        selection = rgb(color("selection") ?: return null),
        palette = palette.map { rgb(it!!) }.toIntArray(),
      )
    }
  }
}
