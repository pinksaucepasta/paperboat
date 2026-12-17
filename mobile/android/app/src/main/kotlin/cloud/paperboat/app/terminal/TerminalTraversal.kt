package cloud.paperboat.app.terminal

import java.text.BreakIterator

/**
 * Moving a screen reader's cursor through the text of one row by character, word or line, as a TextView does
 * (the granularity values are AccessibilityNodeInfo.MOVEMENT_GRANULARITY_*). ConnectBot does the same for its rows
 * (termlib TerminalAccessibilityView.kt, ACTION_NEXT_AT_MOVEMENT_GRANULARITY).
 */
internal object TerminalTraversal {
  const val CHARACTER = 1
  const val WORD = 2

  /** The text between [from] and [to] is what is read; the cursor is then at [to] going forward, [from] going back. */
  data class Move(val from: Int, val to: Int)

  /** The move from [cursor], or null when there is nothing further in that direction. */
  fun move(text: String, cursor: Int, granularity: Int, forward: Boolean): Move? {
    val segments = segments(text, granularity)
    return if (forward) {
      segments.firstOrNull { it.last > cursor }?.let { Move(maxOf(it.first, cursor), it.last) }
    } else {
      segments.lastOrNull { it.first < cursor }?.let { Move(it.first, minOf(it.last, cursor)) }
    }
  }

  /** Segments as (start, end exclusive); a row is one line, so every other granularity is the whole row. */
  private fun segments(text: String, granularity: Int): List<IntRange> {
    if (text.isEmpty()) return emptyList()
    val iterator = when (granularity) {
      CHARACTER -> BreakIterator.getCharacterInstance()
      WORD -> BreakIterator.getWordInstance()
      else -> return listOf(0..text.length)
    }
    iterator.setText(text)
    val out = ArrayList<IntRange>()
    var start = iterator.first()
    var end = iterator.next()
    while (end != BreakIterator.DONE) {
      if (granularity == CHARACTER || text.substring(start, end).any { !it.isWhitespace() }) out.add(start..end)
      start = end
      end = iterator.next()
    }
    return out
  }
}
