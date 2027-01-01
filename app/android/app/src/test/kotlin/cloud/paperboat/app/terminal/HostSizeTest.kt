package cloud.paperboat.app.terminal

import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class HostSizeTest {
  private fun bytes(text: String) = text.toByteArray(Charsets.ISO_8859_1)

  private fun describe(pieces: List<Piece>) = pieces.map {
    when (it) {
      is Piece.Output -> String(it.data, Charsets.ISO_8859_1)
      is Piece.HostSize -> "size ${it.cols}x${it.rows}"
    }
  }

  @Test
  fun readsTheHostsSizeRequestInOrderWithTheOutputAroundIt() {
    val scanner = HostSizeScanner()
    val pieces = scanner.scan(bytes("ab\u001b[8;42;162tcd\u001b[8;30;47te"))
    assertEquals(listOf("ab", "size 162x42", "cd", "size 47x30", "e"), describe(pieces))
  }

  @Test
  fun outputWithoutARequestIsOnePieceAndTheSameBytes() {
    val data = bytes("plain \u001b[31mred\u001b[0m")
    val pieces = HostSizeScanner().scan(data)
    assertEquals(1, pieces.size)
    assertArrayEquals(data, (pieces[0] as Piece.Output).data)
  }

  @Test
  fun aRequestSplitAcrossChunksWaitsForTheRest() {
    val scanner = HostSizeScanner()
    assertEquals(listOf("x"), describe(scanner.scan(bytes("x\u001b[8;4"))))
    assertEquals(listOf("size 162x42", "y"), describe(scanner.scan(bytes("2;162ty"))))
    // A held escape that turns out to be something else is output after all.
    assertEquals(emptyList<String>(), describe(scanner.scan(bytes("\u001b["))))
    assertEquals(listOf("\u001b[31m"), describe(scanner.scan(bytes("31m"))))
  }

  @Test
  fun otherEscapeSequencesAndOutOfRangeRequestsAreNotSizes() {
    val scanner = HostSizeScanner()
    assertEquals(listOf("\u001b[8;24H"), describe(scanner.scan(bytes("\u001b[8;24H"))))
    assertEquals(listOf("\u001b[8;24tx"), describe(scanner.scan(bytes("\u001b[8;24tx"))))
    assertEquals(listOf("\u001b[8;024;80t"), describe(scanner.scan(bytes("\u001b[8;024;80t"))))
    assertEquals(listOf("\u001b[8;24;80;5t"), describe(scanner.scan(bytes("\u001b[8;24;80;5t"))))
    // The console refuses more than 200 rows or 500 columns; the request is dropped, never applied.
    assertEquals(listOf("a", "b"), describe(scanner.scan(bytes("a\u001b[8;201;80tb"))))
    assertEquals(listOf("a", "b"), describe(scanner.scan(bytes("a\u001b[8;24;501tb"))))
  }

  @Test
  fun resetForgetsAHeldRequest() {
    val scanner = HostSizeScanner()
    scanner.scan(bytes("\u001b[8;4"))
    scanner.reset()
    assertEquals(listOf("2;162t"), describe(scanner.scan(bytes("2;162t"))))
  }

  @Test
  fun aHostSizeThatIsNotTheViewsMakesTheGridTheHostsAndTheViewsOwnSizeTakesItBack() {
    val grid = TerminalGrid()
    grid.view(47, 30)
    grid.host(47, 30)
    assertFalse(grid.hosted)
    assertEquals(47 to 30, grid.cols to grid.rows)
    // The console typed: the PTY is 162x42 and the phone's grid follows it.
    grid.host(162, 42)
    assertTrue(grid.hosted)
    assertEquals(162 to 42, grid.cols to grid.rows)
    // The phone's view changes (the keyboard) while another window holds the size: still the host's grid.
    grid.view(47, 13)
    assertTrue(grid.hosted)
    assertEquals(162 to 42, grid.cols to grid.rows)
    // The phone typed: the host sized the PTY to the phone and said so.
    grid.host(47, 13)
    assertFalse(grid.hosted)
    assertEquals(47 to 13, grid.cols to grid.rows)
  }

  @Test
  fun theViewFollowsItsOwnSizeWhileItControlsAndTheHostEchoesIt() {
    val grid = TerminalGrid()
    grid.view(47, 30)
    grid.host(47, 30)
    grid.view(47, 13) // the keyboard opens: the grid follows at once, before the host's echo arrives
    assertFalse(grid.hosted)
    assertEquals(47 to 13, grid.cols to grid.rows)
    grid.host(47, 13)
    assertFalse(grid.hosted)
  }

  @Test
  fun anotherWindowWithASizeThisViewHadIsAnotherWindow() {
    var now = 0L
    val grid = TerminalGrid { now }
    grid.view(47, 30)
    grid.send()
    grid.host(47, 30)
    grid.view(47, 13)
    grid.send()
    grid.host(47, 13)
    grid.heard()
    assertEquals(0L, grid.doubt())
    // Another phone of the same size, its keyboard closed, takes the PTY.
    now = 1_000
    grid.host(47, 30)
    grid.heard()
    assertFalse(grid.hosted)
    assertEquals(3_000L, grid.doubt())
    now = 3_999
    assertFalse(grid.settle())
    now = 4_000
    assertTrue(grid.settle())
    assertTrue(grid.hosted)
    assertEquals(47 to 30, grid.cols to grid.rows)
    assertEquals(0L, grid.doubt())
    // This view takes it back.
    grid.host(47, 13)
    assertFalse(grid.hosted)
    assertEquals(47 to 13, grid.cols to grid.rows)
  }

  @Test
  fun aSizeTheHostNeverAnsweredIsNotThePtysUnlessTheHostIsOutOfReach() {
    var now = 0L
    val grid = TerminalGrid { now }
    grid.view(47, 30)
    grid.send()
    grid.host(47, 30)
    grid.heard()
    now = 1_000
    grid.view(80, 20) // turned
    grid.send()
    now = 60_000
    assertEquals(0L, grid.doubt()) // nothing came since: the connection may be gone
    assertFalse(grid.settle())
    grid.heard()
    assertTrue(grid.settle())
    assertEquals(47 to 30, grid.cols to grid.rows)
  }

  @Test
  fun aNewReplayStartsWithoutAHost() {
    val grid = TerminalGrid()
    grid.view(47, 30)
    grid.host(162, 42)
    grid.forgetHost()
    assertFalse(grid.hosted)
    assertEquals(47 to 30, grid.cols to grid.rows)
  }

  @Test
  fun theAnswersToThisViewsOwnEarlierSizesAreNotAnotherWindow() {
    var now = 0L
    val grid = TerminalGrid { now }
    grid.view(47, 30)
    assertTrue(grid.send())
    grid.host(47, 30)
    grid.view(47, 13)
    assertTrue(grid.send())
    assertFalse(grid.send()) // once per size
    grid.view(47, 30) // the keyboard closes before the host answered 13 rows
    grid.host(47, 13)
    assertFalse(grid.hosted)
    assertEquals(47 to 30, grid.cols to grid.rows)
    assertTrue(grid.send())
    grid.host(47, 30)
    grid.host(47, 13) // ConPTY prints the size it had once more
    assertFalse(grid.hosted)
    assertEquals(47 to 30, grid.cols to grid.rows)
    // Another window's size is still another window's, and so is an old one of this view after a while.
    grid.host(162, 42)
    assertTrue(grid.hosted)
    grid.host(47, 30)
    assertFalse(grid.hosted)
    now = 60_000
    grid.host(47, 13)
    assertTrue(grid.hosted)
  }
}
