package cloud.paperboat.app.terminal

import kotlin.math.max

// Where a selection is on the screen. The text it holds is the native terminal's (cpp/selection_view.h).

/**
 * Where the cells are in the view. A grid another window sized is drawn smaller from the same padded corner, so
 * [width] and [height] are the drawn cell's, and a touch maps back through the same scale.
 */
internal class CellGeometry(private val padding: Float, val width: Float, val height: Float) {
  fun column(x: Float, cols: Int): Int = ((x - padding) / width).toInt().coerceIn(0, max(cols - 1, 0))

  fun row(y: Float, rows: Int): Int = ((y - padding) / height).toInt().coerceIn(0, max(rows - 1, 0))

  fun left(column: Int): Float = padding + column * width

  fun top(row: Int): Float = padding + row * height
}

/** The rows a drag at [y] scrolls: one towards the history above [top], one towards the live screen below [bottom]. */
internal fun edgeScroll(y: Float, top: Float, bottom: Float): Int = when {
  y < top -> -1
  y > bottom -> 1
  else -> 0
}

/** A selection's ends in viewport cells. A row outside 0 until the screen's rows is scrolled out of view. */
internal data class SelectionEnds(val startCol: Int, val startRow: Int, val endCol: Int, val endRow: Int) {
  companion object {
    /** [GhosttyBridge.nativeSelectionEnds]'s answer. */
    fun of(cells: IntArray?): SelectionEnds? = cells?.let { SelectionEnds(it[0], it[1], it[2], it[3]) }
  }
}

/** Selection operations backed by the native terminal: the canvas only drives gestures and draws the result. */
internal interface TerminalSelectionDelegate {
  fun selectAt(col: Int, row: Int): Boolean

  /** What [extendSelection] keeps selected: see [GhosttyBridge.nativeAnchorSelection]. */
  fun anchorSelection(grabbed: Int)

  fun extendSelection(col: Int, row: Int)

  fun selectAll(): Boolean

  fun clearSelection()

  fun selectionText(): String?

  fun selectionEnds(): SelectionEnds?

  fun paste()
}
