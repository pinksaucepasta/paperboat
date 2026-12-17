package cloud.paperboat.app.terminal

/**
 * What a screen reader is told when the screen changes: the lines that are new, not the whole screen.
 * The cursor's line is left out because it is the line being typed (the keyboard already speaks those keys);
 * it is a normal line once the cursor leaves it, and by then it matches what was seen, so it is not repeated.
 */
internal object TerminalAnnouncer {
  const val MAX_CHARS = 2000

  fun added(previous: List<String>, next: List<String>, cursorRow: Int): String {
    val seen = HashMap<String, Int>()
    for (line in previous) if (line.isNotBlank()) seen.merge(line, 1, Int::plus)
    val out = StringBuilder()
    next.forEachIndexed { row, line ->
      if (row == cursorRow || line.isBlank()) return@forEachIndexed
      val count = seen[line] ?: 0
      if (count > 0) {
        seen[line] = count - 1
      } else if (out.length < MAX_CHARS) {
        if (out.isNotEmpty()) out.append('\n')
        out.append(line.trim())
      }
    }
    return out.take(MAX_CHARS).toString()
  }
}
