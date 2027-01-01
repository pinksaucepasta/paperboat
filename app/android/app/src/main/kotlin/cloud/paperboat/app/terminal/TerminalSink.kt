package cloud.paperboat.app.terminal

/** Where a terminal sends what the user types and the size it needs. Set by the core plugin. */
interface TerminalSink {
  /** Bytes for the machine's PTY (typed keys, paste, replies to terminal queries). */
  fun write(data: ByteArray)

  /** The visible grid changed; tell the PTY. */
  fun resize(cols: Int, rows: Int)

  /** Another window holds the PTY size and this one asks for it: the host sizes the PTY to this view. */
  fun fit()

  /** The terminal is in front of the person, or not: the machine calls nobody's phone to one they look at. */
  fun visible(on: Boolean)
}
