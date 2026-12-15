package cloud.paperboat.app.terminal

internal object TerminalPaste {
  private const val START = "\u001b[200~"
  private const val END = "\u001b[201~"

  // Control characters (ESC included) would let pasted text end bracketed paste or inject keys.
  private fun isSafe(c: Char): Boolean =
    c == '\n' || c == '\r' || c == '\t' || (c >= ' ' && c != '\u007f' && c !in '\u0080'..'\u009f')

  /** Text for the PTY: bracketed when the app enabled mode 2004, else newlines become CR. */
  fun encode(text: String, bracketed: Boolean): String {
    val clean = text.filter(::isSafe)
    if (clean.isEmpty()) return ""
    return if (bracketed) START + clean + END else clean.replace("\r\n", "\r").replace('\n', '\r')
  }
}
