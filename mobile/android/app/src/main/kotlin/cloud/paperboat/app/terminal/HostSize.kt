package cloud.paperboat.app.terminal

import kotlin.math.max

// The host gives the PTY the size of the window that was last active (hostruntime/session/window_size.go) and tells
// every attached window with ESC [ 8 ; rows ; cols t in the output (manager_input.go). The console applies it
// (console/lib/terminal/use-terminal-connection.ts: terminal.resize to the host size); tmux draws a client that
// does not control the size at the window's size too. Ghostty ignores the request, so this reads it out of the byte
// stream, in order with the output around it.

internal sealed interface Piece {
  class Output(val data: ByteArray) : Piece

  class HostSize(val cols: Int, val rows: Int) : Piece
}

private const val NONE = -1
private const val PARTIAL = -2
private val PREFIX = byteArrayOf(0x1b, '['.code.toByte(), '8'.code.toByte(), ';'.code.toByte())

// The console's bounds: 1 to 3 digits, no leading zero, at most 200 rows and 500 columns.
private const val MAX_HOST_ROWS = 200
private const val MAX_HOST_COLS = 500

/** What starts at one position: a request of [length] bytes, NONE, or PARTIAL when the data ends inside one. */
private class Probe(val length: Int, val rows: Int = 0, val cols: Int = 0)

private val NO_REQUEST = Probe(NONE)
private val CUT_REQUEST = Probe(PARTIAL)

private fun probe(data: ByteArray, from: Int): Probe {
  var i = from
  for (expected in PREFIX) {
    if (i == data.size) return CUT_REQUEST
    if (data[i] != expected) return NO_REQUEST
    i += 1
  }
  val values = IntArray(2)
  for (n in 0..1) {
    var digits = 0
    while (true) {
      if (i == data.size) return CUT_REQUEST
      val c = data[i].toInt()
      if (c !in '0'.code..'9'.code) break
      if (digits == 0 && c == '0'.code || digits == 3) return NO_REQUEST
      values[n] = values[n] * 10 + (c - '0'.code)
      digits += 1
      i += 1
    }
    if (digits == 0 || data[i].toInt() != (if (n == 0) ';' else 't').code) return NO_REQUEST
    i += 1
  }
  return Probe(i - from, rows = values[0], cols = values[1])
}

/** Splits output into bytes and host size requests. A request that ends inside a chunk waits for the next one. */
internal class HostSizeScanner {
  private var held = ByteArray(0)

  fun reset() {
    held = ByteArray(0)
  }

  fun scan(chunk: ByteArray): List<Piece> {
    val data = if (held.isEmpty()) chunk else held + chunk
    held = ByteArray(0)
    val pieces = ArrayList<Piece>(1)
    var start = 0
    var at = 0
    var end = data.size
    while (at < data.size) {
      if (data[at] != PREFIX[0]) {
        at += 1
        continue
      }
      val found = probe(data, at)
      if (found.length == PARTIAL) {
        held = data.copyOfRange(at, data.size)
        end = at
        break
      }
      if (found.length == NONE) {
        at += 1
        continue
      }
      if (at > start) pieces.add(Piece.Output(data.copyOfRange(start, at)))
      if (found.rows in 1..MAX_HOST_ROWS && found.cols in 1..MAX_HOST_COLS) pieces.add(Piece.HostSize(found.cols, found.rows))
      at += found.length
      start = at
    }
    if (end > start) pieces.add(Piece.Output(if (start == 0 && end == data.size) data else data.copyOfRange(start, end)))
    return pieces
  }
}

/** How long the host's answer to a size may still be under way. */
private const val ANSWER_MS = 10_000L

/** How long after a size was sent or said the last word of the host counts, whosever size it is. */
private const val DOUBT_MS = 3_000L

/**
 * The emulator's grid: the view's own, or the host's while another window sets the PTY size. Typing in this window
 * (or a tap on the hint) makes the host size the PTY to this view again, and its next request ends the hosted state.
 */
internal class TerminalGrid(private val now: () -> Long = { System.nanoTime() / 1_000_000 }) {
  private var viewCols = 0
  private var viewRows = 0
  private var hostCols = 0
  private var hostRows = 0

  // The sizes this view gave the host and when, newest last. The host says every size it applies, and ConPTY prints it
  // once more, so an answer to an earlier size arrives while the view already has another one: it is still this view's.
  private val sent = ArrayDeque<Sent>()

  private class Sent(val cols: Int, val rows: Int, val at: Long)

  // The last size the host said, and when it was last heard at all.
  private var said: Sent? = null
  private var heardAt = 0L

  /** True while the host's size is not this view's. */
  var hosted = false
    private set

  val cols get() = if (hosted) hostCols else viewCols
  val rows get() = if (hosted) hostRows else viewRows

  /** The view's own columns and rows. */
  val view get() = viewCols to viewRows

  /** The view's own size changed. The host's request that follows decides whether another window still holds the size. */
  fun view(cols: Int, rows: Int) {
    viewCols = cols
    viewRows = rows
    if (hosted) hosted = hostCols != viewCols || hostRows != viewRows
  }

  /** The host is being given the view's size. Returns false when it has it already. */
  fun send(): Boolean {
    val last = sent.lastOrNull()
    if (viewCols <= 0 || last != null && last.cols == viewCols && last.rows == viewRows) return false
    val at = now()
    while (sent.size > 1 && at - sent.first().at > ANSWER_MS) sent.removeFirst()
    sent.addLast(Sent(viewCols, viewRows, at))
    return true
  }

  // Another window may have exactly a size this view had: [settle] tells them apart.
  private fun isOurs(cols: Int, rows: Int): Boolean {
    val last = sent.lastOrNull()
    return sent.any { it.cols == cols && it.rows == rows && (it === last || now() - it.at <= ANSWER_MS) }
  }

  /** Output came: the host is there. */
  fun heard() {
    heardAt = now()
  }

  /**
   * How long until [settle] can decide; 0 when there is nothing to. While this view sets the size, the host answers its
   * latest one. If it goes on without that answer, its last size is what the PTY has, and another window's.
   */
  fun doubt(): Long = left()?.let { max(1L, it) } ?: 0

  private fun left(): Long? {
    val last = sent.lastOrNull()
    val said = said
    if (hosted || last == null || said == null || said.cols == viewCols && said.rows == viewRows) return null
    if (last.cols != viewCols || last.rows != viewRows || heardAt < last.at) return null // not sent yet, or out of reach
    return max(last.at, said.at) + DOUBT_MS - now()
  }

  /** Takes the host's last size when this view's was not answered in time. Returns true when the grid changed. */
  fun settle(): Boolean {
    val size = said
    val left = left()
    if (size == null || left == null || left > 0) return false
    hostCols = size.cols
    hostRows = size.rows
    hosted = true
    return true
  }

  fun host(cols: Int, rows: Int) {
    said = Sent(cols, rows, now())
    if (isOurs(cols, rows)) {
      hosted = false
      return
    }
    hostCols = cols
    hostRows = rows
    hosted = viewCols > 0 && (cols != viewCols || rows != viewRows)
  }

  /** A new screen replay starts: nothing is known of another window until the host says so. */
  fun forgetHost() {
    said = null
    hostCols = 0
    hostRows = 0
    hosted = false
  }
}
