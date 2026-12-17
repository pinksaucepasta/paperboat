package cloud.paperboat.app.terminal

import android.graphics.Rect
import android.os.Bundle
import android.view.accessibility.AccessibilityEvent
import android.view.accessibility.AccessibilityNodeInfo
import androidx.core.view.accessibility.AccessibilityNodeInfoCompat
import androidx.core.view.accessibility.AccessibilityNodeInfoCompat.AccessibilityActionCompat
import androidx.customview.widget.ExploreByTouchHelper
import cloud.paperboat.app.R

/**
 * The terminal's rows as nodes a screen reader can walk: one node per non-blank row with its text, moving by
 * character, word or line inside a row, and a "copy line" action. The host is a scrollable collection of the rows
 * on screen; scroll actions move the screen. ConnectBot exposes its terminal the same way (termlib
 * TerminalAccessibilityView.kt:228-300, one virtual node per row). Row text comes from the frame ([setRows]).
 */
internal class TerminalAccessibilityHelper(private val canvas: TerminalCanvasView) : ExploreByTouchHelper(canvas) {
  private var rows: List<String> = emptyList()
  private val cursors = HashMap<Int, Pair<String, Int>>() // row -> (text the cursor is in, position)

  fun setRows(next: List<String>) {
    rows = next
  }

  override fun getVirtualViewAt(x: Float, y: Float): Int {
    val row = canvas.rowAtY(y)
    return if (rows.getOrNull(row)?.isNotBlank() == true) row else ExploreByTouchHelper.INVALID_ID
  }

  override fun getVisibleVirtualViews(virtualViewIds: MutableList<Int>) {
    rows.forEachIndexed { row, text -> if (text.isNotBlank()) virtualViewIds.add(row) }
  }

  override fun onPopulateEventForVirtualView(virtualViewId: Int, event: AccessibilityEvent) {
    event.contentDescription = rows.getOrNull(virtualViewId)?.ifBlank { " " } ?: " "
  }

  override fun onPopulateNodeForVirtualView(virtualViewId: Int, node: AccessibilityNodeInfoCompat) {
    // A row that went blank since it was listed still needs some text; it is gone from the next listing.
    val text = rows.getOrNull(virtualViewId)?.ifBlank { " " } ?: " "
    node.text = text
    node.className = "android.widget.TextView"
    node.setBoundsInParent(canvas.rowRect(virtualViewId))
    node.isScreenReaderFocusable = true
    node.movementGranularities = AccessibilityNodeInfoCompat.MOVEMENT_GRANULARITY_CHARACTER or
      AccessibilityNodeInfoCompat.MOVEMENT_GRANULARITY_WORD or
      AccessibilityNodeInfoCompat.MOVEMENT_GRANULARITY_LINE
    node.addAction(AccessibilityNodeInfoCompat.ACTION_NEXT_AT_MOVEMENT_GRANULARITY)
    node.addAction(AccessibilityNodeInfoCompat.ACTION_PREVIOUS_AT_MOVEMENT_GRANULARITY)
    node.addAction(AccessibilityActionCompat(R.id.terminal_a11y_copy_line, canvas.context.getString(R.string.terminal_a11y_copy_line)))
    node.setCollectionItemInfo(AccessibilityNodeInfoCompat.CollectionItemInfoCompat.obtain(virtualViewId, 1, 0, 1, false))
  }

  override fun onPerformActionForVirtualView(virtualViewId: Int, action: Int, arguments: Bundle?): Boolean = when (action) {
    AccessibilityNodeInfoCompat.ACTION_NEXT_AT_MOVEMENT_GRANULARITY -> traverse(virtualViewId, arguments, forward = true)
    AccessibilityNodeInfoCompat.ACTION_PREVIOUS_AT_MOVEMENT_GRANULARITY -> traverse(virtualViewId, arguments, forward = false)
    R.id.terminal_a11y_copy_line -> rows.getOrNull(virtualViewId)?.let { canvas.copyText(it.trim()) } == true
    else -> false
  }

  private fun traverse(row: Int, arguments: Bundle?, forward: Boolean): Boolean {
    val text = rows.getOrNull(row) ?: return false
    val granularity = arguments?.getInt(AccessibilityNodeInfo.ACTION_ARGUMENT_MOVEMENT_GRANULARITY_INT) ?: return false
    val saved = cursors[row]
    val cursor = if (saved != null && saved.first == text) saved.second else if (forward) 0 else text.length
    val move = TerminalTraversal.move(text, cursor, granularity, forward) ?: return false
    cursors[row] = text to if (forward) move.to else move.from
    val event = AccessibilityEvent.obtain(AccessibilityEvent.TYPE_VIEW_TEXT_TRAVERSED_AT_MOVEMENT_GRANULARITY)
    event.setSource(canvas, row)
    event.packageName = canvas.context.packageName
    event.className = "android.widget.TextView"
    event.fromIndex = move.from
    event.toIndex = move.to
    event.movementGranularity = granularity
    event.action = if (forward) AccessibilityNodeInfoCompat.ACTION_NEXT_AT_MOVEMENT_GRANULARITY else AccessibilityNodeInfoCompat.ACTION_PREVIOUS_AT_MOVEMENT_GRANULARITY
    event.text.add(text)
    canvas.parent?.requestSendAccessibilityEvent(canvas, event)
    return true
  }
}
