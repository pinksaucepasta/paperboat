package cloud.paperboat.app.terminal

// What the terminal with the older output keeps above the screen.
private const val HISTORY_LINES = 20_000
private const val HISTORY_SCROLLBACK_BYTES = 32 * 1024 * 1024

// Half a frame at 120 Hz.
private const val SEARCH_SLICE_MS = 4
private val NOTHING_FOUND = intArrayOf(0, -1)

/**
 * One terminal: the libghostty handle and the output that arrived before the first layout.
 * It outlives views: a view attaches to draw and to type, and detaches when Flutter disposes it.
 * [feed] and [reset] come from the core's thread, everything else from the UI thread.
 */
class TerminalModel internal constructor(val handle: String) {
  /** Set by the core plugin: typed bytes and the grid size go here. */
  @Volatile var sink: TerminalSink? = null

  private val lock = Any()
  private var session = 0L
  private var closed = false
  private val grid = TerminalGrid()
  private val hostSizes = HostSizeScanner()
  private var cellWidth = 1
  private var cellHeight = 1
  private var selecting = false
  private var theme = TerminalTheme.DEFAULT
  private var conpty = false

  // Output before the first layout: the grid size is unknown, so it is replayed into the
  // terminal when it is created. Bounded (512 KiB) like T3 Code's replay ring.
  private var pending: TerminalOutputBuffer? = TerminalOutputBuffer()

  // A second terminal with the older output, fed like the shown one: it takes its place once nobody is looking back.
  private var older = 0L
  private var olderSizes = HostSizeScanner()
  private var needle = "" // what is being searched for; the terminal is not replaced meanwhile
  @Volatile private var wanted = ""

  @Volatile private var viewOwner: Any? = null
  @Volatile private var onChanged: (() -> Unit)? = null

  /** What the bell notification calls this terminal (the machine's name), set by the view. */
  @Volatile var label = ""
  @Volatile private var onScreen = false
  private val bellGate = BellGate()

  /** Output from the machine. */
  fun feed(data: ByteArray) {
    if (data.isEmpty()) return
    var bell = false
    val responses = synchronized(lock) {
      when {
        closed -> null
        session == 0L -> {
          pending?.write(data, false)
          null
        }
        else -> {
          if (older != 0L) feedOlder(older, olderSizes, data, cellWidth, cellHeight)
          val replies = feedLocked(data)
          bell = GhosttyBridge.nativeTakeBells(session) > 0
          // The selection stays on its text; it is over once that text is gone.
          if (selecting && GhosttyBridge.nativeSelectionEnds(session) == null) selecting = false
          replaceLocked()
          replies
        }
      }
    }
    changed(responses)
    if (bell && bellGate.ring(System.currentTimeMillis())) TerminalAlerts.ring(handle, label, onScreen)
  }

  /** Forget everything before a full replay of the session. */
  fun reset() {
    val responses = synchronized(lock) {
      if (closed) return
      destroyLocked()
      pending = TerminalOutputBuffer()
      hostSizes.reset()
      grid.forgetHost()
      createLocked()
    }
    changed(responses)
  }

  /**
   * The terminal again with its older output, built by the core. It takes this one's place while the view is at the
   * bottom with nothing selected; scrolled up, it waits. Called between two calls of [feed], so building it off the
   * lock misses no output and holds up no frame.
   */
  fun history(data: ByteArray) {
    val sizes = HostSizeScanner()
    val width: Int
    val height: Int
    val next = synchronized(lock) {
      if (closed || session == 0L) return
      width = cellWidth
      height = cellHeight
      newTerminalLocked()
    }
    if (next == 0L) return
    GhosttyBridge.nativeKeepScrollback(next, HISTORY_LINES, HISTORY_SCROLLBACK_BYTES)
    feedOlder(next, sizes, data, width, height)
    synchronized(lock) {
      if (older != 0L) GhosttyBridge.nativeDestroy(older)
      older = next
      olderSizes = sizes
      // Closed meanwhile.
      if (session == 0L) destroyLocked() else replaceLocked()
    }
    changed(null)
  }

  /** The search [search] is to do next; one for another text gives up. */
  internal fun wantSearch(text: String) {
    wanted = text
  }

  /**
   * Matches and the marked one, see [GhosttyBridge.nativeSearchMark]. Not on the UI thread: a long scrollback is
   * searched in slices, and between two of them the terminal goes on with output, typing and drawing.
   */
  internal fun search(text: String, step: Int): IntArray {
    val same = synchronized(lock) {
      if (session == 0L) return NOTHING_FOUND
      clearSelectionLocked() // the marked match takes the selection's place
      val same = text == needle
      needle = text
      GhosttyBridge.nativeSearchFor(session, text.toByteArray(Charsets.UTF_8))
      if (text.isEmpty()) replaceLocked()
      same
    }
    while (true) {
      val found = synchronized(lock) {
        when {
          // Something else is searched for by now, or the terminal is a new one.
          session == 0L || needle != text || wanted != text -> NOTHING_FOUND
          !GhosttyBridge.nativeSearchSlice(session, SEARCH_SLICE_MS) -> null
          else -> {
            clearSelectionLocked()
            // The same needle and no step is a no-op for the matches.
            GhosttyBridge.nativeSearchMark(session, if (same) step else 0)
          }
        }
      }
      if (found != null) {
        changed(null)
        return found
      }
      Thread.sleep(1) // whoever waits for the terminal gets it before the next slice
    }
  }

  internal fun attach(owner: Any, listener: () -> Unit) {
    viewOwner = owner
    onChanged = listener
    listener()
  }

  internal fun detach(owner: Any) {
    if (viewOwner !== owner) return
    viewOwner = null
    onChanged = null
    onScreen = false
    sink?.visible(false)
  }

  /** The attached view is in front of the person (its window has focus), or not: only then is a bell already seen. */
  internal fun showing(owner: Any, on: Boolean) {
    if (viewOwner !== owner) return
    if (onScreen != on) sink?.visible(on)
    onScreen = on
    if (on) TerminalAlerts.clear(handle)
  }

  internal fun close() {
    synchronized(lock) {
      closed = true
      destroyLocked()
      pending = null
    }
    sink = null
    onChanged = null
  }

  /** The machine runs Windows (set by the core plugin): its screen changes size in ConPTY's way. */
  fun useConpty() {
    synchronized(lock) {
      conpty = true
      if (session != 0L) GhosttyBridge.nativeSetConpty(session)
    }
  }

  /** The view changed: the screen follows at once. The machine hears of it from [sendSize]. */
  internal fun resize(newCols: Int, newRows: Int, cellWidthPx: Int, cellHeightPx: Int) {
    val responses = synchronized(lock) {
      if (closed) return
      grid.view(newCols, newRows)
      cellWidth = cellWidthPx
      cellHeight = cellHeightPx
      if (session == 0L) {
        createLocked()
      } else {
        GhosttyBridge.nativeResize(session, grid.cols, grid.rows, cellWidth, cellHeight)
      }
    }
    changed(responses)
  }

  /** Gives the machine the view's size, once the view has stopped changing. */
  internal fun sendSize() {
    val size = synchronized(lock) { if (closed || !grid.send()) return else grid.view }
    sink?.resize(size.first, size.second)
  }

  /** Another window sets the PTY size: the screen is drawn at the host's grid, with a hint to take the size back. */
  internal fun hosted(): Boolean = synchronized(lock) { grid.hosted }

  /** Milliseconds until [settleSize] is worth a call, 0 for never (see [TerminalGrid.doubt]). */
  internal fun sizeDoubt(): Long = synchronized(lock) { if (session == 0L) 0 else grid.doubt() }

  internal fun settleSize() {
    val responses = synchronized(lock) {
      if (session == 0L || !grid.settle()) return
      GhosttyBridge.nativeResize(session, grid.cols, grid.rows, cellWidth, cellHeight)
    }
    changed(responses)
  }

  /** Asks the host to size the PTY to this view again; its size request comes back through [feed]. */
  internal fun fit() {
    sink?.fit()
  }

  internal fun setTheme(value: TerminalTheme) {
    synchronized(lock) {
      theme = value
      if (session != 0L) applyThemeLocked()
    }
    changed(null)
  }

  internal fun snapshot(): ByteArray? =
    synchronized(lock) { if (session == 0L) null else GhosttyBridge.nativeSnapshot(session) }

  internal fun hasSelection(): Boolean = synchronized(lock) { selecting }

  /** The screen and its scrollback as text (soft-wrapped lines joined), for the link scan. */
  internal fun screenText(): String = synchronized(lock) {
    if (session == 0L) "" else GhosttyBridge.nativeScreenText(session)?.let { String(it, Charsets.UTF_8) }.orEmpty()
  }

  internal fun scroll(rows: Int) {
    synchronized(lock) {
      if (session != 0L) GhosttyBridge.nativeScroll(session, rows)
      replaceLocked()
    }
    changed(null)
  }

  internal fun selectAt(col: Int, row: Int): Boolean =
    selection { GhosttyBridge.nativeSelectAt(it, col, row) }

  internal fun selectAll(): Boolean = selection { GhosttyBridge.nativeSelectAll(it) }

  internal fun anchorSelection(grabbed: Int) {
    synchronized(lock) { if (selecting) GhosttyBridge.nativeAnchorSelection(session, grabbed) }
  }

  internal fun extendSelection(col: Int, row: Int) {
    synchronized(lock) { if (selecting) GhosttyBridge.nativeExtendSelection(session, col, row) }
    changed(null)
  }

  internal fun selectionEnds(): IntArray? =
    synchronized(lock) { if (selecting) GhosttyBridge.nativeSelectionEnds(session) else null }

  internal fun clearSelection() {
    synchronized(lock) {
      clearSelectionLocked()
      replaceLocked()
    }
    changed(null)
  }

  internal fun selectionText(): String? = synchronized(lock) {
    if (session == 0L) {
      null
    } else {
      GhosttyBridge.nativeGetSelectionText(session)?.let { String(it, Charsets.UTF_8) }
    }
  }

  internal fun appCursorKeys(): Boolean = mode(GhosttyBridge.MODE_CURSOR_KEYS)

  internal fun bracketedPaste(): Boolean = mode(GhosttyBridge.MODE_BRACKETED_PASTE)

  /** The program is in the middle of a redraw it asked to show as one (mode 2026). */
  internal fun redrawing(): Boolean = mode(GhosttyBridge.MODE_SYNCHRONIZED_OUTPUT)

  /** Typed text, keys or a paste: the selection ends, back to the live screen, then to the machine. */
  internal fun input(text: String) {
    if (text.isEmpty()) return
    synchronized(lock) {
      clearSelectionLocked()
      if (session != 0L) GhosttyBridge.nativeScrollToBottom(session)
      replaceLocked()
    }
    sink?.write(text.toByteArray(Charsets.UTF_8))
    changed(null)
  }

  internal fun paste(text: String) = input(TerminalPaste.encode(text, bracketedPaste()))

  private fun mode(id: Int): Boolean =
    synchronized(lock) { session != 0L && GhosttyBridge.nativeModeEnabled(session, id) }

  private fun selection(action: (Long) -> Boolean): Boolean {
    val result = synchronized(lock) {
      if (session == 0L) return false
      action(session).also { if (it) selecting = true }
    }
    changed(null)
    return result
  }

  private fun clearSelectionLocked() {
    if (!selecting) return
    selecting = false
    if (session != 0L) GhosttyBridge.nativeClearSelection(session)
  }

  /** Creates the terminal once the grid size is known; returns the terminal's replies. */
  private fun createLocked(): ByteArray? {
    if (grid.cols <= 0 || grid.rows <= 0) return null
    session = newTerminalLocked()
    if (session == 0L) return null
    val replay = pending?.data
    pending = null
    if (replay == null || replay.isEmpty()) return null
    // Output that arrived before the first layout: nobody was looking, so its BELs do not ring.
    return feedLocked(replay).also { GhosttyBridge.nativeTakeBells(session) }
  }

  private fun newTerminalLocked(): Long {
    val made = GhosttyBridge.nativeCreate(
      grid.cols, grid.rows, cellWidth, cellHeight,
      theme.foreground, theme.background, theme.cursor, theme.palette,
    )
    if (made != 0L && conpty) GhosttyBridge.nativeSetConpty(made)
    return made
  }

  /** What the older output asks the program or answers is thrown away. */
  private fun feedOlder(terminal: Long, sizes: HostSizeScanner, data: ByteArray, cellWidth: Int, cellHeight: Int) {
    for (piece in sizes.scan(data)) {
      when (piece) {
        is Piece.Output -> GhosttyBridge.nativeFeed(terminal, piece.data)
        is Piece.HostSize -> GhosttyBridge.nativeResize(terminal, piece.cols, piece.rows, cellWidth, cellHeight)
      }
    }
  }

  /** Swaps the terminal with the older output in, within one frame. */
  private fun replaceLocked() {
    if (older == 0L || selecting || needle.isNotEmpty() || GhosttyBridge.nativeScrolledUp(session)) return
    GhosttyBridge.nativeDestroy(session)
    session = older
    older = 0L
    applyThemeLocked()
    GhosttyBridge.nativeResize(session, grid.cols, grid.rows, cellWidth, cellHeight)
    GhosttyBridge.nativeTakeBells(session)
  }

  /** Output in order with the host's size requests: the grid follows each one (see HostSize.kt). */
  private fun feedLocked(data: ByteArray): ByteArray? {
    grid.heard()
    var replies: ByteArray? = null
    for (piece in hostSizes.scan(data)) {
      val reply = when (piece) {
        is Piece.Output -> GhosttyBridge.nativeFeed(session, piece.data)
        is Piece.HostSize -> {
          grid.host(piece.cols, piece.rows)
          GhosttyBridge.nativeResize(session, grid.cols, grid.rows, cellWidth, cellHeight)
        }
      }
      replies = if (replies == null) reply else replies + reply
    }
    return replies
  }

  private fun applyThemeLocked() =
    GhosttyBridge.nativeSetTheme(session, theme.foreground, theme.background, theme.cursor, theme.palette)

  private fun destroyLocked() {
    if (session != 0L) GhosttyBridge.nativeDestroy(session)
    if (older != 0L) GhosttyBridge.nativeDestroy(older)
    session = 0L
    older = 0L
    selecting = false
    needle = ""
  }

  // The sink is called outside the lock: it may block on the core.
  private fun changed(responses: ByteArray?) {
    if (responses != null && responses.isNotEmpty()) sink?.write(responses)
    onChanged?.invoke()
  }
}
