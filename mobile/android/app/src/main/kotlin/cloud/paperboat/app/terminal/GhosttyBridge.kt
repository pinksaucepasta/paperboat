package cloud.paperboat.app.terminal

// Adapted from T3 Code (MIT): apps/mobile/modules/t3-terminal/android/src/main/java/expo/modules/t3terminal/GhosttyBridge.kt

internal object GhosttyBridge {
  init {
    System.loadLibrary("ghostty-vt")
    System.loadLibrary("paperboatterminal")
  }

  @JvmStatic
  @Suppress("LongParameterList")
  external fun nativeCreate(
    cols: Int,
    rows: Int,
    cellWidth: Int,
    cellHeight: Int,
    foreground: Int,
    background: Int,
    cursor: Int,
    palette: IntArray
  ): Long

  @JvmStatic external fun nativeDestroy(handle: Long)

  @JvmStatic external fun nativeFeed(handle: Long, data: ByteArray): ByteArray

  @JvmStatic
  external fun nativeResize(
    handle: Long,
    cols: Int,
    rows: Int,
    cellWidth: Int,
    cellHeight: Int
  ): ByteArray

  /** The machine runs Windows: a resize leaves the scrollback alone, as ConPTY does. */
  @JvmStatic external fun nativeSetConpty(handle: Long)

  @JvmStatic external fun nativeScroll(handle: Long, rows: Int)

  /** The viewport is above the live screen. */
  @JvmStatic external fun nativeScrolledUp(handle: Long): Boolean

  /**
   * Starts a search of the screen and its scrollback (ASCII letters in either case), or picks up what changed when the
   * [needle] is the same. An empty one ends the search. Then [nativeSearchSlice] until it returns true.
   */
  @JvmStatic external fun nativeSearchFor(handle: Long, needle: ByteArray)

  /** Searches on for about [millis]. True when everything has been searched. */
  @JvmStatic external fun nativeSearchSlice(handle: Long, millis: Int): Boolean

  /**
   * Marks a match and scrolls to it: of a new needle the newest, [step] 1 the next older, -1 the next newer.
   * Returns {matches, marked one counted from the newest or -1}.
   */
  @JvmStatic external fun nativeSearchMark(handle: Long, step: Int): IntArray

  /** How much scrollback a terminal keeps: [lines] rows within [bytes]. */
  @JvmStatic external fun nativeKeepScrollback(handle: Long, lines: Int, bytes: Int)

  @JvmStatic
  external fun nativeSetTheme(
    handle: Long,
    foreground: Int,
    background: Int,
    cursor: Int,
    palette: IntArray
  )

  @JvmStatic external fun nativeSnapshot(handle: Long): ByteArray

  /** Selects the word at a viewport cell, or that cell when it is blank. */
  @JvmStatic external fun nativeSelectAt(handle: Long, col: Int, row: Int): Boolean

  /** What [nativeExtendSelection] keeps selected: 0 all of it, 1 its lower end, 2 its upper end. */
  @JvmStatic external fun nativeAnchorSelection(handle: Long, grabbed: Int)

  @JvmStatic external fun nativeExtendSelection(handle: Long, col: Int, row: Int)

  @JvmStatic external fun nativeSelectAll(handle: Long): Boolean

  /** {upper column, upper row, lower column, lower row} from the viewport's first row, or null without a selection. */
  @JvmStatic external fun nativeSelectionEnds(handle: Long): IntArray?

  @JvmStatic external fun nativeClearSelection(handle: Long)

  @JvmStatic external fun nativeGetSelectionText(handle: Long): ByteArray?

  @JvmStatic external fun nativeModeEnabled(handle: Long, mode: Int): Boolean

  @JvmStatic external fun nativeScrollToBottom(handle: Long)

  /** How many BELs the terminal saw since the last call. */
  @JvmStatic external fun nativeTakeBells(handle: Long): Int

  /** The whole screen with its scrollback as UTF-8 (the last ~1 MB), or null when it cannot be read. */
  @JvmStatic external fun nativeScreenText(handle: Long): ByteArray?

  // Mode ids understood by nativeModeEnabled.
  const val MODE_CURSOR_KEYS = 1
  const val MODE_BRACKETED_PASTE = 2
  const val MODE_SYNCHRONIZED_OUTPUT = 3
}
