package cloud.paperboat.app.terminal

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

class TerminalSelectionTest {
  @Test
  fun touchMapsToTheCellUnderIt() {
    val cells = CellGeometry(padding = 16f, width = 20f, height = 40f)
    assertEquals(0, cells.column(16f, 80))
    assertEquals(3, cells.column(16f + 3 * 20f + 19f, 80))
    assertEquals(2, cells.row(16f + 2 * 40f, 24))
  }

  @Test
  fun hostedGridMapsThroughItsScale() {
    // A grid another window sized, drawn at half the view's own cells of 20 by 40.
    val cells = CellGeometry(padding = 16f, width = 20f * 0.5f, height = 40f * 0.5f)
    assertEquals(70, cells.column(16f + 70 * 10f + 1f, 200))
    assertEquals(30, cells.row(16f + 30 * 20f + 1f, 50))
    assertEquals(716f, cells.left(70), 0f)
    assertEquals(616f, cells.top(30), 0f)
  }

  @Test
  fun touchOutsideTheGridStaysOnItsEdge() {
    val cells = CellGeometry(padding = 16f, width = 20f, height = 40f)
    assertEquals(0, cells.column(-100f, 80))
    assertEquals(79, cells.column(10_000f, 80))
    assertEquals(0, cells.row(0f, 24))
    assertEquals(23, cells.row(10_000f, 24))
    assertEquals(0, cells.column(100f, 0))
  }

  @Test
  fun dragPastAnEdgeScrollsOneRow() {
    assertEquals(-1, edgeScroll(y = 3f, top = 16f, bottom = 900f))
    assertEquals(0, edgeScroll(y = 16f, top = 16f, bottom = 900f))
    assertEquals(0, edgeScroll(y = 900f, top = 16f, bottom = 900f))
    assertEquals(1, edgeScroll(y = 2000f, top = 16f, bottom = 900f))
  }

  @Test
  fun endsComeFromTheNativeAnswer() {
    assertNull(SelectionEnds.of(null))
    assertEquals(SelectionEnds(5, -2, 6, 3), SelectionEnds.of(intArrayOf(5, -2, 6, 3)))
  }
}
