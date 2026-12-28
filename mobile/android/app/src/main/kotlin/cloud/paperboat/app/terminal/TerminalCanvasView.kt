package cloud.paperboat.app.terminal

import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.graphics.Canvas
import android.graphics.Color
import android.graphics.Paint
import android.graphics.Rect
import android.graphics.Typeface
import android.icu.lang.UCharacter
import android.icu.lang.UProperty
import android.os.Build
import android.util.Log
import android.util.LruCache
import android.view.ActionMode
import android.view.GestureDetector
import android.view.HapticFeedbackConstants
import android.view.Menu
import android.view.MenuItem
import android.view.MotionEvent
import android.view.ScaleGestureDetector
import android.view.View
import android.view.ViewConfiguration
import android.view.accessibility.AccessibilityManager
import androidx.core.view.ViewCompat
import cloud.paperboat.app.R
import android.view.accessibility.AccessibilityNodeInfo
import android.widget.OverScroller
import android.window.OnBackInvokedCallback
import android.window.OnBackInvokedDispatcher
import kotlin.math.ceil
import kotlin.math.hypot
import kotlin.math.max
import kotlin.math.min
import kotlin.math.roundToInt

// JetBrains Mono ships as app assets (assets/fonts); the system monospace face is the fallback.
private class TerminalTypefaces(context: Context) {
  val regular: Typeface = load(context, "Regular", Typeface.NORMAL)
  val bold: Typeface = load(context, "Bold", Typeface.BOLD)
  val italic: Typeface = load(context, "Italic", Typeface.ITALIC)
  val boldItalic: Typeface = load(context, "BoldItalic", Typeface.BOLD_ITALIC)

  fun of(flags: Int): Typeface {
    val italic = flags and TerminalCanvasView.FLAG_ITALIC != 0
    return if (flags and TerminalCanvasView.FLAG_BOLD != 0) {
      if (italic) boldItalic else bold
    } else {
      if (italic) this.italic else regular
    }
  }

  private fun load(context: Context, name: String, style: Int): Typeface =
    try {
      Typeface.createFromAsset(context.assets, "fonts/JetBrainsMono-$name.ttf")
    } catch (e: RuntimeException) {
      Log.w("PaperboatTerminal", "JetBrains Mono $name missing, using system monospace", e)
      Typeface.create(Typeface.MONOSPACE, style)
    }
}

// Adapted from T3 Code (MIT): apps/mobile/modules/t3-terminal/android/src/main/java/expo/modules/t3terminal/TerminalCanvasView.kt
// Changes: JetBrains Mono assets instead of ReactFontManager, theme selection color, pinch-to-zoom, cells on whole pixels,
// TerminalGlyphs.
internal class TerminalCanvasView(context: Context) : View(context) {
  companion object {
    const val FLAG_BOLD = 1 shl 0
    const val FLAG_ITALIC = 1 shl 1
    const val FLAG_INVISIBLE = 1 shl 4
    const val FLAG_STRIKETHROUGH = 1 shl 5
    const val FLAG_OVERLINE = 1 shl 6
    const val FLAG_UNDERLINE = 1 shl 7
    const val FLAG_SELECTED = 1 shl 8

    private const val SPEAK_DELAY_MS = 400L

    // One row of a drag past the screen's edge.
    private const val EDGE_SCROLL_MS = 60L


    private const val MENU_COPY = 1
    private const val MENU_SELECT_ALL = 2
    private const val MENU_PASTE = 3

    // Which end of the selection a drag moves, see GhosttyBridge.nativeAnchorSelection.
    private const val GRABBED_NONE = 0
    private const val GRABBED_START = 1
    private const val GRABBED_END = 2
    private const val HANDLE_COLOR = 0xFF7AA2F7.toInt()
  }

  private val density = resources.displayMetrics.density
  private val scaledDensity = density * resources.configuration.fontScale
  private val paint = Paint(Paint.ANTI_ALIAS_FLAG or Paint.SUBPIXEL_TEXT_FLAG)

  private val typefaces = TerminalTypefaces(context)
  private val gestureDetector = GestureDetector(context, TerminalGestureListener())
  private val contentPadding = (8f * density).roundToInt().toFloat()
  private val glyphs = TerminalGlyphs()

  /** How a character is written to the canvas, and how far right it is drawn, in em. */
  private class Sign(val shape: String, val reach: Float)

  private val signs = LruCache<String, Sign>(1024)
  private val ink = Rect()
  private var frame: TerminalFrame? = null
  private var scrollRemainder = 0f
  private val scroller = OverScroller(context)
  private var flingLastY = 0
  private val flingRunnable = object : Runnable {
    override fun run() {
      if (!scroller.computeScrollOffset()) return
      val currentY = scroller.currY
      val deltaPx = (currentY - flingLastY).toFloat()
      flingLastY = currentY
      scrollRemainder += -deltaPx / cellHeightPx
      val rows = scrollRemainder.toInt()
      if (rows != 0) {
        scrollRemainder -= rows
        scrollBy(rows)
      }
      postOnAnimation(this)
    }
  }
  private var cursorOn = true
  private val cursorBlink = object : Runnable {
    override fun run() {
      val currentFrame = frame ?: return
      if (!currentFrame.cursorBlinking || !currentFrame.cursorVisible) return
      cursorOn = !cursorOn
      invalidate()
      postDelayed(this, 500)
    }
  }

  // What a screen reader has been told: the last frame's lines, and the new lines waiting for a pause in the output.
  private var spokenLines: List<String>? = null
  private var spokenSize = 0
  private val pendingSpeech = StringBuilder()
  private val speak = Runnable {
    accessibilityRows.invalidateRoot()
    if (pendingSpeech.isNotEmpty()) announceForAccessibility(pendingSpeech.toString())
    pendingSpeech.setLength(0)
  }
  private val accessibility = context.getSystemService(Context.ACCESSIBILITY_SERVICE) as? AccessibilityManager
  private val accessibilityRows = TerminalAccessibilityHelper(this)

  var onScrollRows: ((Int) -> Unit)? = null
  var onRequestKeyboard: (() -> Unit)? = null
  var onCellMetricsChanged: (() -> Unit)? = null
  var selectionDelegate: TerminalSelectionDelegate? = null

  /**
   * Another window sets the PTY size and the screen is that window's grid: it is drawn smaller to fit this view
   * (tmux draws a client that does not control the size at the window's size), and a tap asks for this view's size.
   */
  var hosted = false
    set(value) {
      if (field == value) return
      field = value
      invalidate()
    }
  var onFit: (() -> Unit)? = null

  /** Called with the new size in sp while the user pinches; the owner applies it via [fontSizeSp]. */
  var onPinchFontSize: ((Float) -> Unit)? = null

  /** Background of selected cells (the theme's selection color). */
  var selectionColor: Int = 0x80808080.toInt()
    set(value) {
      field = value
      invalidate()
    }
  private var pinchSize = 0f
  private val scaleDetector = ScaleGestureDetector(
    context,
    object : ScaleGestureDetector.SimpleOnScaleGestureListener() {
      override fun onScaleBegin(detector: ScaleGestureDetector): Boolean {
        pinchSize = fontSizeSp
        return !selectionActive
      }

      override fun onScale(detector: ScaleGestureDetector): Boolean {
        pinchSize = fontRange.clamp(pinchSize * detector.scaleFactor)
        val size = Math.round(pinchSize).toFloat()
        if (size != fontSizeSp) onPinchFontSize?.invoke(size)
        return true
      }
    },
  )

  private val handlePaint = Paint(Paint.ANTI_ALIAS_FLAG)
  private var selectionActive = false
  private var dragSelecting = false
  private var actionMode: ActionMode? = null
  private var actionBounds = Rect()

  // Android 13 and newer: the selection's own Back, an OnBackInvokedCallback while there is a selection.
  private var backCallback: Any? = null

  // Where the selection's ends are in the current frame; they drive the handles and the menu's place.
  private var ends: SelectionEnds? = null

  // The drag under way: where the finger is, how far it is from the cell it moves, and that cell as last sent.
  private var dragX = 0f
  private var dragY = 0f
  private var grabDx = 0f
  private var grabDy = 0f
  private var extent = -1 to -1
  private var dragMoved = false // a still finger trembles; that is no drag
  private val touchSlop = ViewConfiguration.get(context).scaledTouchSlop
  private var edgeScrolling = false
  private val edgeScroller = object : Runnable {
    override fun run() {
      val rows = edgeRows()
      edgeScrolling = dragSelecting && rows != 0
      if (!edgeScrolling) return
      scrollBy(rows)
      extent = -1 to -1 // the same cell of the screen now holds other text
      extendSelectionToFinger()
      postDelayed(this, EDGE_SCROLL_MS)
    }
  }

  /** The text sizes allowed; set by the owner before the first size. */
  lateinit var fontRange: FontRange

  var fontSizeSp: Float = 10f
    set(value) {
      if (field == value) return
      field = value
      updateCellMetrics()
    }

  var cellWidthPx: Float = 1f
    private set
  var cellHeightPx: Float = 1f
    private set
  private var baselineOffsetPx: Float = 1f

  init {
    isClickable = true
    isFocusable = true
    isFocusableInTouchMode = true
    // The screen is readable text for TalkBack (ConnectBot: util/PreferenceConstants.kt:44 terminal accessibility).
    importantForAccessibility = IMPORTANT_FOR_ACCESSIBILITY_YES
    paint.typeface = typefaces.regular
    ViewCompat.setAccessibilityDelegate(this, accessibilityRows)
    updateCellMetrics()
  }

  fun setFrame(value: TerminalFrame) {
    frame = value
    if (accessibility?.isEnabled == true) speakChanges(value) else spokenLines = null
    cursorOn = true
    updateSelectionEnds()
    removeCallbacks(cursorBlink)
    if (value.cursorBlinking && value.cursorVisible) postDelayed(cursorBlink, 500)
    invalidate()
  }

  // Announce what output added, not what scrolling or a resize moved: those only change which lines are in view.
  private fun speakChanges(value: TerminalFrame) {
    val lines = value.lines()
    val before = spokenLines
    val size = value.cols * value.rows
    spokenLines = lines
    accessibilityRows.setRows(lines)
    val moved = size != spokenSize || scrolledByPerson
    spokenSize = size
    scrolledByPerson = false
    if (lines == before) return
    if (!moved && before != null) {
      val added = TerminalAnnouncer.added(before, lines, value.cursorY)
      if (added.isNotEmpty()) {
        if (pendingSpeech.isNotEmpty()) pendingSpeech.append('\n')
        pendingSpeech.append(added)
        if (pendingSpeech.length > TerminalAnnouncer.MAX_CHARS) pendingSpeech.delete(0, pendingSpeech.length - TerminalAnnouncer.MAX_CHARS)
      }
    }
    // The row nodes and the announcement wait for a pause in the output.
    removeCallbacks(speak)
    postDelayed(speak, SPEAK_DELAY_MS)
  }

  private var scrolledByPerson = false

  private fun scrollBy(rows: Int) {
    scrolledByPerson = true
    onScrollRows?.invoke(rows)
  }

  override fun onInitializeAccessibilityNodeInfo(info: AccessibilityNodeInfo) {
    super.onInitializeAccessibilityNodeInfo(info)
    // The host of the row nodes: they carry the text, so this one only names the region and scrolls it.
    info.className = "android.widget.ScrollView"
    info.contentDescription = context.getString(R.string.terminal_a11y_output)
    info.isScrollable = true
    info.addAction(AccessibilityNodeInfo.AccessibilityAction.ACTION_SCROLL_FORWARD)
    info.addAction(AccessibilityNodeInfo.AccessibilityAction.ACTION_SCROLL_BACKWARD)
    info.addAction(AccessibilityNodeInfo.AccessibilityAction.ACTION_SCROLL_DOWN)
    info.addAction(AccessibilityNodeInfo.AccessibilityAction.ACTION_SCROLL_UP)
  }

  override fun dispatchHoverEvent(event: MotionEvent): Boolean = accessibilityRows.dispatchHoverEvent(event) || super.dispatchHoverEvent(event)

  override fun performAccessibilityAction(action: Int, arguments: android.os.Bundle?): Boolean {
    // A page, less one row so the line at the edge stays in view.
    val page = max((frame?.rows ?: 2) - 1, 1)
    return when (action) {
      AccessibilityNodeInfo.ACTION_SCROLL_FORWARD, AccessibilityNodeInfo.AccessibilityAction.ACTION_SCROLL_DOWN.id -> true.also { scrollBy(page) }
      AccessibilityNodeInfo.ACTION_SCROLL_BACKWARD, AccessibilityNodeInfo.AccessibilityAction.ACTION_SCROLL_UP.id -> true.also { scrollBy(-page) }
      else -> super.performAccessibilityAction(action, arguments)
    }
  }

  /** The row under [y] in view coordinates (clamped to the screen). */
  fun rowAtY(y: Float): Int = rowAt(y)

  /** Where [row] is, in this view's own coordinates. */
  fun rowRect(row: Int): Rect = geometry().let { Rect(0, it.top(row).toInt(), width, it.top(row + 1).toInt()) }

  fun resetSelectionState() {
    selectionActive = false
    dragSelecting = false
    ends = null
    removeCallbacks(edgeScroller)
    edgeScrolling = false
    releaseBack()
    actionMode?.finish()
    invalidate()
  }

  // Back ends the selection and nothing else (Termux: TerminalView.onKeyPreIme). Android 13 and newer ask the window's
  // callbacks, where this stands above Flutter's own; the floating menu registers none. Older ones send a key to the
  // focused view (TerminalView.dispatchKeyEventPreIme).
  private fun holdBack() {
    if (Build.VERSION.SDK_INT < Build.VERSION_CODES.TIRAMISU) {
      if ((parent as? View)?.hasFocus() != true) requestFocus()
    } else if (backCallback == null) {
      val dispatcher = findOnBackInvokedDispatcher() ?: return
      val callback = OnBackInvokedCallback { clearSelection() }
      dispatcher.registerOnBackInvokedCallback(OnBackInvokedDispatcher.PRIORITY_OVERLAY, callback)
      backCallback = callback
    }
  }

  private fun releaseBack() {
    if (Build.VERSION.SDK_INT < Build.VERSION_CODES.TIRAMISU) return
    (backCallback as? OnBackInvokedCallback)?.let { findOnBackInvokedDispatcher()?.unregisterOnBackInvokedCallback(it) }
    backCallback = null
  }

  fun hasActiveSelection(): Boolean = selectionActive

  fun usableWidth(): Float = max(width - contentPadding * 2f, 1f)

  /** The height left above [covered] pixels of keyboard. */
  fun usableHeight(covered: Int): Float = max(height - covered - contentPadding * 2f, 1f)

  /** The keyboard and the keys row cover this much of the view's lower part. */
  var coveredPx = 0
    set(value) {
      if (field == value) return
      field = value
      if (hosted) invalidate()
    }

  /** How much smaller than the view's own cells a hosted grid is drawn so that all of it shows. */
  private fun hostedScale(shown: TerminalFrame): Float {
    if (!hosted || shown.cols <= 0 || shown.rows <= 0) return 1f
    return min(1f, min(usableWidth() / (shown.cols * cellWidthPx), usableHeight(coveredPx) / (shown.rows * cellHeightPx)))
  }

  /**
   * Where each cell is drawn. Its edges are whole pixels, also when a hosted grid's cells are not: neighbours share an
   * edge, so nothing shows between them. [cell] is reused, for a screen is thousands of cells a frame.
   */
  private inner class Cells(private val width: Float, private val height: Float) {
    private val cell = Rect()

    fun x(column: Int): Int = (contentPadding + column * width).roundToInt()

    fun y(row: Int): Int = (contentPadding + row * height).roundToInt()

    fun at(column: Int, row: Int): Rect = cell.apply { set(x(column), y(row), x(column + 1), y(row + 1)) }
  }

  @Suppress("ComplexCondition")
  override fun onDraw(canvas: Canvas) {
    super.onDraw(canvas)
    val currentFrame = frame
    if (currentFrame == null) {
      canvas.drawColor(Color.TRANSPARENT)
      return
    }
    canvas.drawColor(currentFrame.background)
    canvas.save()
    canvas.clipRect(
      contentPadding,
      contentPadding,
      width - contentPadding,
      height - contentPadding,
    )
    val scale = hostedScale(currentFrame)
    paint.textSize = fontSizeSp * scaledDensity * scale
    val cells = Cells(cellWidthPx * scale, cellHeightPx * scale)
    drawBackgrounds(canvas, currentFrame, cells)
    // After every background: a wide character and an italic one reach into the next cell.
    for (row in 0 until currentFrame.rows) {
      for (column in 0 until currentFrame.cols) {
        val index = row * currentFrame.cols + column
        drawCell(canvas, currentFrame, index, currentFrame.cellForegrounds[index], cells.at(column, row))
      }
    }

    if (currentFrame.cursorVisible && cursorOn &&
      currentFrame.cursorX in 0 until currentFrame.cols &&
      currentFrame.cursorY in 0 until currentFrame.rows
    ) {
      drawCursor(canvas, currentFrame, cells)
    }
    canvas.restore()
    drawSelectionHandles(canvas)
  }

  /** Cells of one colour side by side are one rectangle. */
  private fun drawBackgrounds(canvas: Canvas, shown: TerminalFrame, cells: Cells) {
    fun colorAt(index: Int): Int =
      if (shown.cellFlags[index] and FLAG_SELECTED != 0) selectionColor else shown.cellBackgrounds[index]

    paint.style = Paint.Style.FILL
    for (row in 0 until shown.rows) {
      var start = 0
      while (start < shown.cols) {
        val color = colorAt(row * shown.cols + start)
        var end = start + 1
        while (end < shown.cols && colorAt(row * shown.cols + end) == color) end += 1
        if (color != shown.background) {
          paint.color = color
          canvas.drawRect(cells.x(start).toFloat(), cells.y(row).toFloat(), cells.x(end).toFloat(), cells.y(row + 1).toFloat(), paint)
        }
        start = end
      }
    }
  }

  private fun drawCell(canvas: Canvas, shown: TerminalFrame, index: Int, color: Int, cell: Rect) {
    val text = shown.cellText[index]
    val flags = shown.cellFlags[index]
    if (text.isEmpty() || flags and FLAG_INVISIBLE != 0) return
    paint.style = Paint.Style.FILL
    paint.color = color
    val glyph = glyphs.mask(text, cell.width(), cell.height(), lineThickness())
    val baseline = cell.top + (baselineOffsetPx * cell.height() / cellHeightPx).roundToInt()
    if (glyph != null) {
      canvas.drawBitmap(glyph, cell.left.toFloat(), cell.top.toFloat(), paint)
    } else if (text != " ") {
      paint.typeface = typefaces.of(flags)
      if (text[0] <= '~') {
        canvas.drawText(text, cell.left.toFloat(), baseline.toFloat(), paint)
      } else {
        drawFitted(canvas, text, cell, baseline, room = if (roomBeside(shown, index)) 2 else 1)
      }
    }
    drawLines(canvas, flags, cell, baseline)
  }

  /** The font's underline thickness, 0.05 em, in whole pixels: Ghostty's for every line it draws. */
  private fun lineThickness(): Int = max(1, ceil(paint.textSize * 0.05f).toInt())

  /** Whether a character may reach into the next cell: it is blank, or the second half of a wide character. */
  private fun roomBeside(shown: TerminalFrame, index: Int): Boolean =
    (index + 1) % shown.cols != 0 && shown.cellText[index + 1].isBlank()

  /**
   * A character that may come from another font, made smaller when it is wider than its [room] in cells, so that it does
   * not run into the next one (Ghostty src/renderer/cell.zig constraintWidth, size fit).
   */
  private fun drawFitted(canvas: Canvas, text: String, cell: Rect, baseline: Int, room: Int) {
    val sign = signs.get(text) ?: asText(text).let { shape ->
      paint.getTextBounds(shape, 0, shape.length, ink)
      Sign(shape, ink.right / paint.textSize).also { signs.put(text, it) }
    }
    val shape = sign.shape
    val width = sign.reach * paint.textSize
    val most = (room * cell.width()).toFloat()
    // A pixel over is only the rounding of the cell.
    if (width <= most + 1) return canvas.drawText(shape, cell.left.toFloat(), baseline.toFloat(), paint)
    val scale = most / width
    canvas.save()
    // Around the middle of the capitals.
    canvas.scale(scale, scale, cell.left.toFloat(), baseline - paint.textSize * 0.365f)
    canvas.drawText(shape, cell.left.toFloat(), baseline.toFloat(), paint)
    canvas.restore()
  }

  /** Signs like the check mark, which are text unless a program asks for the emoji, drawn as text and in its colour. */
  private fun asText(text: String): String {
    val code = text.codePointAt(0)
    val sign = Character.charCount(code) == text.length && Build.VERSION.SDK_INT >= Build.VERSION_CODES.P &&
      UCharacter.hasBinaryProperty(code, UProperty.EMOJI) && !UCharacter.hasBinaryProperty(code, UProperty.EMOJI_PRESENTATION)
    return if (sign) text + "\uFE0E" else text
  }

  /** Under, through and over the text, from edge to edge so that they do not break between cells. */
  private fun drawLines(canvas: Canvas, flags: Int, cell: Rect, baseline: Int) {
    if (flags and (FLAG_UNDERLINE or FLAG_STRIKETHROUGH or FLAG_OVERLINE) == 0) return
    val thickness = lineThickness()

    fun line(top: Int) =
      canvas.drawRect(cell.left.toFloat(), top.toFloat(), cell.right.toFloat(), (top + thickness).toFloat(), paint)

    // Where the font puts them: 0.155 em under and 0.32 em over the baseline.
    if (flags and FLAG_UNDERLINE != 0) line(min(baseline + (paint.textSize * 0.155f).roundToInt(), cell.bottom - thickness))
    if (flags and FLAG_STRIKETHROUGH != 0) line(baseline - (paint.textSize * 0.32f).roundToInt())
    if (flags and FLAG_OVERLINE != 0) line(cell.top)
  }

  override fun onTouchEvent(event: MotionEvent): Boolean {
    if (event.actionMasked == MotionEvent.ACTION_DOWN) {
      parent?.requestDisallowInterceptTouchEvent(true)
      // Touch-down always stops momentum, even when the event is consumed by
      // a selection-handle grab and never reaches the gesture detector.
      scroller.forceFinished(true)
      removeCallbacks(flingRunnable)
    } else if (event.actionMasked == MotionEvent.ACTION_UP ||
      event.actionMasked == MotionEvent.ACTION_CANCEL
    ) {
      parent?.requestDisallowInterceptTouchEvent(false)
    }
    scaleDetector.onTouchEvent(event)
    if (scaleDetector.isInProgress) return true
    return when {
      dragSelecting -> {
        when (event.actionMasked) {
          MotionEvent.ACTION_MOVE -> dragTo(event.x, event.y)
          MotionEvent.ACTION_UP, MotionEvent.ACTION_CANCEL -> {
            dragSelecting = false
            removeCallbacks(edgeScroller)
            edgeScrolling = false
            showSelectionActions()
          }
        }
        true
      }
      event.actionMasked == MotionEvent.ACTION_DOWN && grabHandleAt(event.x, event.y) -> true
      else -> gestureDetector.onTouchEvent(event) || super.onTouchEvent(event)
    }
  }

  override fun onDetachedFromWindow() {
    removeCallbacks(cursorBlink)
    removeCallbacks(flingRunnable)
    removeCallbacks(speak)
    removeCallbacks(edgeScroller)
    actionMode?.finish()
    releaseBack()
    super.onDetachedFromWindow()
  }

  private fun updateCellMetrics() {
    paint.textSize = fontSizeSp * scaledDensity
    paint.typeface = typefaces.regular
    // Ghostty's cell (src/font/Metrics.zig): the font's own width and height to the nearest pixel, the letters in its middle.
    cellWidthPx = paint.measureText("M").roundToInt().toFloat().coerceAtLeast(1f)
    val metrics = paint.fontMetrics
    val glyphHeight = metrics.descent - metrics.ascent
    cellHeightPx = glyphHeight.roundToInt().toFloat().coerceAtLeast(1f)
    baselineOffsetPx = cellHeightPx - (metrics.descent - (cellHeightPx - glyphHeight) / 2f).roundToInt()
    onCellMetricsChanged?.invoke()
    invalidate()
  }

  private fun drawCursor(canvas: Canvas, currentFrame: TerminalFrame, cells: Cells) {
    val index = currentFrame.cursorY * currentFrame.cols + currentFrame.cursorX
    val text = currentFrame.cellText[index]
    val cell = cells.at(currentFrame.cursorX, currentFrame.cursorY)
    val covered = Rect(cell)
    paint.typeface = typefaces.regular
    // The frame does not say which characters are two cells wide; the font does.
    if (paint.measureText(text) > cell.width() * 1.5f) covered.right += cell.width()
    val thickness = max(2f * density, 2f).roundToInt()
    paint.style = Paint.Style.FILL
    paint.color = currentFrame.cursorColor
    when (currentFrame.cursorStyle) {
      0 -> covered.right = covered.left + thickness
      2 -> covered.top = covered.bottom - thickness
      3 -> {
        val line = max(density, 1f).roundToInt()
        paint.style = Paint.Style.STROKE
        paint.strokeWidth = line.toFloat()
        val inset = line / 2f // inside the cell, on whole pixels
        canvas.drawRect(covered.left + inset, covered.top + inset, covered.right - inset, covered.bottom - inset, paint)
        return
      }
    }
    canvas.drawRect(covered, paint)
    if (currentFrame.cursorStyle != 0 && currentFrame.cursorStyle != 2) drawCell(canvas, currentFrame, index, currentFrame.background, cell)
  }

  private fun geometry(): CellGeometry {
    val scale = frame?.let(::hostedScale) ?: 1f
    return CellGeometry(contentPadding, cellWidthPx * scale, cellHeightPx * scale)
  }

  private fun rowAt(py: Float): Int = geometry().row(py, frame?.rows ?: 0)

  /** A long press: the word under the finger, or its cell, with the menu once the finger lifts. */
  private fun startSelection(px: Float, py: Float) {
    val delegate = selectionDelegate ?: return
    val shown = frame ?: return
    val cells = geometry()
    val col = cells.column(px, shown.cols)
    val row = cells.row(py, shown.rows)
    // Set before selectAt: the delegate re-renders synchronously, and the ends are read only while selecting.
    // Dragging before the old menu goes: its dismissal then leaves the selection alone.
    dragSelecting = true
    actionMode?.finish()
    selectionActive = true
    if (!delegate.selectAt(col, row)) {
      selectionActive = false
      dragSelecting = false
      return
    }
    holdBack()
    delegate.anchorSelection(GRABBED_NONE)
    startDrag(px, py, 0f, 0f, col to row)
    performHapticFeedback(HapticFeedbackConstants.LONG_PRESS)
  }

  private fun startDrag(px: Float, py: Float, dx: Float, dy: Float, cell: Pair<Int, Int>) {
    dragX = px
    dragY = py
    grabDx = dx
    grabDy = dy
    extent = cell
    dragMoved = false
  }

  private fun dragTo(px: Float, py: Float) {
    if (!dragMoved && hypot(px - dragX, py - dragY) < touchSlop) return
    dragMoved = true
    dragX = px
    dragY = py
    if (edgeRows() == 0) {
      removeCallbacks(edgeScroller)
      edgeScrolling = false
    } else if (!edgeScrolling) {
      edgeScrolling = true
      post(edgeScroller)
    }
    extendSelectionToFinger()
  }

  /** The visible top and bottom of the grid: the view may be moved up under the keyboard. */
  private fun edgeRows(): Int {
    val shown = frame ?: return 0
    val top = contentPadding - translationY
    val bottom = min(geometry().top(shown.rows), height - coveredPx - translationY)
    return edgeScroll(dragY - grabDy, top, bottom)
  }

  private fun extendSelectionToFinger() {
    val shown = frame ?: return
    if (!selectionActive) return
    val cells = geometry()
    val cell = cells.column(dragX - grabDx, shown.cols) to cells.row(dragY - grabDy, shown.rows)
    if (cell == extent) return
    extent = cell
    selectionDelegate?.extendSelection(cell.first, cell.second)
  }

  fun clearSelection() {
    if (!selectionActive) return
    resetSelectionState()
    selectionDelegate?.clearSelection()
  }

  /** Copies the selection to the clipboard; false when nothing is selected. */
  fun copySelection(): Boolean {
    val text = selectionDelegate?.selectionText()
    return !text.isNullOrEmpty() && copyText(text)
  }

  fun copyText(text: String): Boolean {
    val clipboard = context.getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager
    clipboard?.setPrimaryClip(ClipData.newPlainText("Terminal", text))
    return clipboard != null
  }

  /** Select-all requested by the app (not the floating toolbar). */
  fun selectAllFromOutside() {
    val delegate = selectionDelegate ?: return
    selectionActive = true
    if (!delegate.selectAll()) {
      selectionActive = false
      return
    }
    holdBack()
    showSelectionActions()
  }

  private fun handleCenterY(cells: CellGeometry, row: Int): Float = cells.top(row + 1) + handleRadius()

  private fun handleRadius(): Float = max(cellHeightPx * 0.45f, 12f)

  private fun rowShows(row: Int): Boolean = row in 0 until (frame?.rows ?: 0)

  private fun grabHandleAt(px: Float, py: Float): Boolean {
    val selected = ends ?: return false
    val cells = geometry()
    val slop = max(handleRadius() * 2f, 24 * density)

    fun near(cx: Float, row: Int): Boolean {
      val dx = px - cx
      val dy = py - handleCenterY(cells, row)
      return rowShows(row) && dx * dx + dy * dy <= slop * slop
    }

    val grabbed = when {
      near(cells.left(selected.startCol), selected.startRow) -> GRABBED_START
      near(cells.left(selected.endCol + 1), selected.endRow) -> GRABBED_END
      else -> return false
    }
    val col = if (grabbed == GRABBED_START) selected.startCol else selected.endCol
    val row = if (grabbed == GRABBED_START) selected.startRow else selected.endRow
    // The drag moves the cell the handle hangs from, not the one under the finger (Termux: TextSelectionHandleView).
    startDrag(px, py, px - (cells.left(col) + cells.width / 2), py - (cells.top(row) + cells.height / 2), col to row)
    dragSelecting = true
    selectionDelegate?.anchorSelection(grabbed)
    actionMode?.finish()
    return true
  }

  private fun updateSelectionEnds() {
    ends = if (selectionActive) selectionDelegate?.selectionEnds() else null
    // The menu follows its text when output or a scroll moved it.
    if (actionMode != null && selectionBounds() != actionBounds) actionMode?.invalidateContentRect()
  }

  /** The selection's part on the screen, for the menu to stay clear of. */
  private fun selectionBounds(): Rect {
    val selected = ends ?: return Rect()
    val cells = geometry()
    val last = max((frame?.rows ?: 1) - 1, 0)
    val oneRow = selected.startRow == selected.endRow
    val left = cells.left(if (oneRow) selected.startCol else 0)
    val right = cells.left(if (oneRow) selected.endCol + 1 else frame?.cols ?: 0)
    val top = cells.top(selected.startRow.coerceIn(0, last))
    val bottom = cells.top(selected.endRow.coerceIn(0, last) + 1) + 2 * handleRadius()
    return Rect(left.toInt(), top.toInt(), right.toInt(), bottom.toInt())
  }

  private fun clipboardHasText(): Boolean {
    val clipboard = context.getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager
    // The description only: reading the clip itself would show Android's "pasted from" notice.
    return clipboard?.primaryClipDescription?.hasMimeType("text/*") == true
  }

  private fun showSelectionActions() {
    if (actionMode != null || !selectionActive) return
    actionMode = startActionMode(
      object : ActionMode.Callback2() {
        override fun onCreateActionMode(mode: ActionMode, menu: Menu): Boolean {
          menu.add(Menu.NONE, MENU_COPY, 0, android.R.string.copy)
          menu.add(Menu.NONE, MENU_PASTE, 1, android.R.string.paste).isEnabled = clipboardHasText()
          menu.add(Menu.NONE, MENU_SELECT_ALL, 2, android.R.string.selectAll)
          return true
        }

        override fun onPrepareActionMode(mode: ActionMode, menu: Menu): Boolean = false

        override fun onActionItemClicked(mode: ActionMode, item: MenuItem): Boolean =
          when (item.itemId) {
            MENU_COPY -> {
              copySelection()
              clearSelection()
              true
            }
            MENU_PASTE -> {
              val delegate = selectionDelegate
              clearSelection()
              delegate?.paste()
              true
            }
            MENU_SELECT_ALL -> {
              selectionDelegate?.selectAll()
              true
            }
            else -> false
          }

        override fun onDestroyActionMode(mode: ActionMode) {
          actionMode = null
          // Dismissing the toolbar (e.g. Back) drops the selection too —
          // except mid-drag, where grabHandleAt finishes the mode on purpose.
          if (selectionActive && !dragSelecting) clearSelection()
        }

        override fun onGetContentRect(mode: ActionMode, view: View, outRect: Rect) {
          actionBounds = selectionBounds()
          outRect.set(actionBounds)
        }
      },
      ActionMode.TYPE_FLOATING,
    )
  }

  private fun drawSelectionHandles(canvas: Canvas) {
    val selected = ends ?: return
    val cells = geometry()
    val radius = handleRadius()
    handlePaint.color = HANDLE_COLOR
    val stemWidth = max(radius / 4f, 2f)

    fun drawHandle(cx: Float, row: Int) {
      if (!rowShows(row)) return
      val cy = handleCenterY(cells, row)
      canvas.drawRect(cx - stemWidth / 2f, cells.top(row + 1), cx + stemWidth / 2f, cy, handlePaint)
      canvas.drawCircle(cx, cy, radius, handlePaint)
    }

    drawHandle(cells.left(selected.startCol), selected.startRow)
    drawHandle(cells.left(selected.endCol + 1), selected.endRow)
  }

  private fun blend(foreground: Int, background: Int, amount: Float): Int {
    val inverseAmount = 1f - amount
    return Color.rgb(
      (Color.red(foreground) * amount + Color.red(background) * inverseAmount).toInt(),
      (Color.green(foreground) * amount + Color.green(background) * inverseAmount).toInt(),
      (Color.blue(foreground) * amount + Color.blue(background) * inverseAmount).toInt(),
    )
  }

  private inner class TerminalGestureListener : GestureDetector.SimpleOnGestureListener() {
    override fun onDown(event: MotionEvent): Boolean {
      scroller.forceFinished(true)
      removeCallbacks(flingRunnable)
      return true
    }

    override fun onSingleTapUp(event: MotionEvent): Boolean {
      if (selectionActive) {
        clearSelection()
      } else if (hosted) {
        onFit?.invoke()
      } else {
        // A tap, not every touch: scrolling back or selecting must not open the keyboard over what is being read.
        onRequestKeyboard?.invoke()
        performClick()
      }
      return true
    }

    override fun onLongPress(event: MotionEvent) {
      startSelection(event.x, event.y)
    }

    override fun onScroll(
      first: MotionEvent?,
      current: MotionEvent,
      distanceX: Float,
      distanceY: Float
    ): Boolean {
      scrollRemainder += distanceY / cellHeightPx
      val rows = scrollRemainder.toInt()
      if (rows != 0) {
        scrollRemainder -= rows
        scrollBy(rows)
      }
      return true
    }

    override fun onFling(
      first: MotionEvent?,
      current: MotionEvent,
      velocityX: Float,
      velocityY: Float
    ): Boolean {
      flingLastY = 0
      scroller.fling(0, 0, 0, velocityY.toInt(), 0, 0, Int.MIN_VALUE / 2, Int.MAX_VALUE / 2)
      postOnAnimation(flingRunnable)
      return true
    }
  }
}
