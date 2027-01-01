package cloud.paperboat.app.terminal

import android.content.ActivityNotFoundException
import android.content.ClipboardManager
import android.content.Context
import android.content.Intent
import android.net.Uri
import android.graphics.Color
import android.graphics.Typeface
import android.os.Handler
import android.os.Looper
import android.text.Editable
import android.text.InputType
import android.text.TextWatcher
import android.view.Gravity
import android.view.KeyCharacterMap
import android.view.KeyEvent
import android.view.View
import android.view.ViewGroup
import android.view.inputmethod.EditorInfo
import android.view.inputmethod.InputConnection
import android.view.inputmethod.InputMethodManager
import android.widget.EditText
import android.widget.FrameLayout
import android.widget.TextView
import cloud.paperboat.app.R
import java.util.concurrent.Executors
import java.util.concurrent.atomic.AtomicBoolean
import kotlin.math.ceil
import kotlin.math.max
import kotlin.math.min

private val searcher = Executors.newSingleThreadExecutor { Thread(it, "terminal-search").apply { isDaemon = true } }
private val mainThread = Handler(Looper.getMainLooper())

// Adapted from T3 Code (MIT): apps/mobile/modules/t3-terminal/android/src/main/java/expo/modules/t3terminal/T3TerminalView.kt
// Changes: a plain FrameLayout over a TerminalModel (no Expo props/events), hardware keyboard through
// TerminalKeyEncoder, paste, Paperboat themes, pinch-to-zoom, TalkBack description.

private const val ALT_AND_CTRL = KeyEvent.META_ALT_MASK or KeyEvent.META_CTRL_MASK
private const val MIN_COLS = 2
private const val MAX_COLS = 400
private const val MIN_ROWS = 2
private const val MAX_ROWS = 200

// The space changes on every frame while the keyboard slides, the phone turns or fingers pinch. The machine gets the
// size it ends with, once: each one makes the shell redraw its prompt. The console waits as long.
private const val SIZE_SETTLED_MS = 120L

internal class TerminalView(
  context: Context,
  private val model: TerminalModel,
  fontSize: Float,
  private val fontRange: FontRange,
  theme: TerminalTheme,
  private val onFontSize: (Float) -> Unit,
  onLatchChanged: (ctrl: Boolean, alt: Boolean) -> Unit
) : FrameLayout(context) {
  private val canvas = TerminalCanvasView(context)
  private val sentText = TerminalSentText()
  private val keys = TerminalKeys(model::appCursorKeys, onLatchChanged)
  private val renderPending = AtomicBoolean(false)

  // Shown while another window (the console) sets the PTY size: this screen is drawn at that window's grid.
  private val hostedHint = TextView(context).apply {
    text = context.getString(R.string.terminal_host_sized)
    textSize = 12f
    setTextColor(Color.WHITE)
    setBackgroundColor(0xCC000000.toInt())
    val pad = (8 * resources.displayMetrics.density).toInt()
    setPadding(pad * 2, pad, pad * 2, pad)
    visibility = View.GONE
    setOnClickListener { model.fit() }
  }
  private var measuredCols = 0
  private var measuredRows = 0
  private var clearingInput = false
  private var volumeKeysResize = false

  // Newer Android can request autofill even with importantForAutofill=no.
  // Reporting no autofill type keeps terminal input out of credential autofill.
  private val inputView = object : EditText(context) {
    override fun getAutofillType(): Int = View.AUTOFILL_TYPE_NONE

    override fun onCreateInputConnection(outAttrs: EditorInfo): InputConnection? =
      super.onCreateInputConnection(outAttrs)?.let { connection ->
        outAttrs.imeOptions = TerminalImeOptions.plainEnter(outAttrs.imeOptions)
        TerminalInputConnection(connection, sentText, { true }) { count ->
          model.input("\u007F".repeat(count))
        }
      }
  }

  private val renderRunnable = Runnable {
    renderPending.set(false)
    render()
  }
  private val frameHold = FrameHold()
  private val heldRender = Runnable { render() }
  private val sizeCheck = Runnable { model.settleSize() }

  // The keyboard covers the lower part of this view, which keeps its size: resizing a platform view on every frame
  // lags behind the keyboard, so the prompt hid under it and jumped at the end. While the keyboard moves, the canvas
  // moves up by the rows that would be covered. The grid gives those rows up when the keyboard has stopped, and takes
  // them back when it starts to leave, and neither changes the picture.
  private var covered = 0
  private var gridCovered = 0
  private var frame: TerminalFrame? = null

  private val settled = Runnable {
    gridCovered = covered
    fitGrid()
    model.sendSize()
  }

  init {
    // The canvas is what TalkBack reads (its screen text and new output); this container only holds it.
    importantForAccessibility = IMPORTANT_FOR_ACCESSIBILITY_NO
    canvas.fontRange = fontRange
    canvas.fontSizeSp = fontRange.clamp(fontSize)
    canvas.onRequestKeyboard = { requestKeyboardFocus() }
    canvas.onScrollRows = { delta ->
      model.scroll(delta)
    }
    canvas.onCellMetricsChanged = { viewChanged() }
    canvas.onFit = { model.fit() }
    canvas.onPinchFontSize = { size -> setFontSize(size); onFontSize(canvas.fontSizeSp) }
    canvas.selectionDelegate = SelectionDelegate()
    canvas.addOnLayoutChangeListener { _, _, _, _, _, _, _, _, _ -> viewChanged() }
    configureInputView()
    addView(canvas, LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT))
    addView(inputView, LayoutParams(1, 1))
    addView(hostedHint, LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT, Gravity.TOP or Gravity.CENTER_HORIZONTAL))
    setTheme(theme)
  }

  override fun onAttachedToWindow() {
    super.onAttachedToWindow()
    model.attach(this) { scheduleRender() }
    model.showing(this, hasWindowFocus())
    viewChanged() // a size still waiting when the view was detached
  }

  override fun onWindowFocusChanged(hasWindowFocus: Boolean) {
    super.onWindowFocusChanged(hasWindowFocus)
    model.showing(this, hasWindowFocus)
  }

  override fun onDetachedFromWindow() {
    model.detach(this)
    removeCallbacks(renderRunnable)
    removeCallbacks(heldRender)
    removeCallbacks(sizeCheck)
    removeCallbacks(settled)
    super.onDetachedFromWindow()
  }

  // Below Android 13 Back is a key: it ends a selection and nothing else.
  override fun dispatchKeyEventPreIme(event: KeyEvent): Boolean {
    if (event.keyCode != KeyEvent.KEYCODE_BACK || !canvas.hasActiveSelection()) return super.dispatchKeyEventPreIme(event)
    if (event.action == KeyEvent.ACTION_UP) canvas.clearSelection()
    return true
  }

  fun setFontSize(size: Float) {
    val clamped = fontRange.clamp(size)
    canvas.fontSizeSp = clamped
    inputView.textSize = max(clamped, 13f)
    viewChanged()
  }

  fun setTheme(theme: TerminalTheme) {
    setBackgroundColor(theme.background)
    canvas.setBackgroundColor(theme.background)
    canvas.selectionColor = theme.selection
    model.setTheme(theme)
  }

  fun focusInput() = requestKeyboardFocus()

  fun setModifiers(ctrl: Boolean, alt: Boolean, ctrlLock: Boolean, altLock: Boolean) =
    keys.latch(ctrl, alt, ctrlLock, altLock)

  /** A named key of the extra-keys row, encoded like the same hardware key. */
  fun sendKey(name: String): Boolean = keys.rowKey(name)?.also(model::input) != null

  fun sendText(text: String) = model.input(keys.commit(text))

  fun copy(): Boolean = canvas.copySelection()

  fun paste() {
    val clipboard = context.getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager
    val text = clipboard?.primaryClip?.takeIf { it.itemCount > 0 }?.getItemAt(0)?.coerceToText(context)
    if (!text.isNullOrEmpty()) model.paste(text.toString())
  }

  fun selectAll() = canvas.selectAllFromOutside()

  fun setVolumeKeysResize(on: Boolean) {
    volumeKeysResize = on
  }

  /** The bell choice is the app's, one for every terminal; the label names this terminal in its notification. */
  fun setBell(config: BellConfig, label: String) {
    TerminalAlerts.config = config
    model.label = label
  }

  /** Searches beside the UI thread, one after another; [done] is called on it. */
  fun search(text: String, step: Int, done: (Map<String, Int>) -> Unit) {
    model.wantSearch(text)
    searcher.execute {
      val found = model.search(text, step)
      mainThread.post { done(mapOf("total" to found[0], "index" to found[1])) }
    }
  }

  /** The web links on the screen and in its scrollback, newest first. */
  fun links(): List<String> = TerminalLinks.scan(model.screenText())

  /** Hands a web link to the system. False when it is not http(s) or nothing can open it. */
  fun openLink(url: String): Boolean {
    if (!TerminalLinks.isOpenable(url)) return false
    return try {
      context.startActivity(Intent(Intent.ACTION_VIEW, Uri.parse(url)).addCategory(Intent.CATEGORY_BROWSABLE).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK))
      true
    } catch (_: ActivityNotFoundException) {
      false
    }
  }

  private fun scheduleRender() {
    if (renderPending.compareAndSet(false, true)) post(renderRunnable)
  }

  private fun render() {
    val wait = frameHold.left(model.redrawing())
    if (wait > 0) {
      removeCallbacks(heldRender)
      postDelayed(heldRender, wait)
      return
    }
    val frame = model.snapshot()?.let(TerminalFrame::decode) ?: return
    val hosted = model.hosted()
    removeCallbacks(sizeCheck)
    model.sizeDoubt().let { if (it > 0) postDelayed(sizeCheck, it) }
    canvas.hosted = hosted
    hostedHint.visibility = if (hosted) View.VISIBLE else View.GONE
    canvas.setFrame(frame)
    this.frame = frame
    // The model ended the selection: its text is gone, or something was typed.
    if (canvas.hasActiveSelection() && !model.hasSelection()) canvas.resetSelectionState()
    placeCanvas()
  }

  /** [px] of the view's lower part are under the keyboard; called on every frame while it moves. */
  fun setCovered(px: Int) {
    if (px == covered) return
    if (px < covered) gridCovered = 0
    covered = px
    canvas.coveredPx = px
    viewChanged()
    placeCanvas()
  }

  private fun visibleRows(coveredPx: Int): Int =
    (canvas.usableHeight(coveredPx) / canvas.cellHeightPx).toInt().coerceIn(MIN_ROWS, MAX_ROWS)

  private var lift = 0

  private fun placeCanvas() {
    lift = when {
      canvas.hosted -> 0
      // Output must not move the picture under a selection; only a keyboard that leaves takes its lift along.
      canvas.hasActiveSelection() -> min(lift, ceil(covered / canvas.cellHeightPx).toInt())
      else -> frame?.rowsToLift(visibleRows(covered)) ?: 0
    }
    canvas.translationY = -lift * canvas.cellHeightPx
  }

  private fun viewChanged() {
    if (canvas.width <= 0 || canvas.height <= 0) return
    removeCallbacks(settled)
    if (measuredCols == 0) {
      settled.run()
    } else {
      fitGrid()
      postDelayed(settled, SIZE_SETTLED_MS)
    }
  }

  private fun fitGrid() {
    if (canvas.width <= 0 || canvas.height <= 0) return
    val cols = (canvas.usableWidth() / canvas.cellWidthPx).toInt().coerceIn(MIN_COLS, MAX_COLS)
    val rows = visibleRows(gridCovered)
    if (cols == measuredCols && rows == measuredRows) return
    measuredCols = cols
    measuredRows = rows
    model.resize(cols, rows, canvas.cellWidthPx.toInt(), canvas.cellHeightPx.toInt())
  }

  private fun requestKeyboardFocus() {
    inputView.requestFocus()
    val inputMethodManager = context.getSystemService(Context.INPUT_METHOD_SERVICE) as? InputMethodManager
    inputMethodManager?.showSoftInput(inputView, InputMethodManager.SHOW_IMPLICIT)
  }

  /** The input view keeps its focus, so a hardware keyboard goes on typing. */
  fun hideKeyboard() {
    val inputMethodManager = context.getSystemService(Context.INPUT_METHOD_SERVICE) as? InputMethodManager
    inputMethodManager?.hideSoftInputFromWindow(inputView.windowToken, 0)
  }

  private fun configureInputView() {
    inputView.setSingleLine(true)
    inputView.setTextColor(Color.TRANSPARENT)
    inputView.setHintTextColor(Color.TRANSPARENT)
    inputView.setBackgroundColor(Color.TRANSPARENT)
    inputView.typeface = Typeface.MONOSPACE
    inputView.alpha = 0.01f
    inputView.isFocusableInTouchMode = true
    inputView.importantForAccessibility = IMPORTANT_FOR_ACCESSIBILITY_NO
    // No fullscreen editor and no action, so the key is Enter, not Send.
    inputView.imeOptions = TerminalImeOptions.plainEnter(
      EditorInfo.IME_FLAG_NO_EXTRACT_UI or EditorInfo.IME_FLAG_NO_FULLSCREEN or EditorInfo.IME_FLAG_NO_PERSONALIZED_LEARNING,
    )
    inputView.inputType = InputType.TYPE_CLASS_TEXT or
      InputType.TYPE_TEXT_VARIATION_VISIBLE_PASSWORD or
      InputType.TYPE_TEXT_FLAG_NO_SUGGESTIONS
    inputView.setPadding(0, 0, 0, 0)
    // Enter must send CR: raw-mode TUIs treat LF as Ctrl+J (insert newline).
    inputView.setOnEditorActionListener(TerminalEnterListener({ false }) { model.input("\r") })
    inputView.setOnKeyListener { _, keyCode, event -> onHardwareKey(keyCode, event) }
    inputView.addTextChangedListener(
      object : TextWatcher {
        override fun beforeTextChanged(s: CharSequence?, start: Int, count: Int, after: Int) = Unit

        override fun onTextChanged(s: CharSequence?, start: Int, before: Int, count: Int) {
          if (clearingInput || s == null || count <= 0) return
          val end = (start + count).coerceAtMost(s.length)
          if (start < end) {
            val inserted = s.subSequence(start, end).toString()
            sentText.append(inserted)
            model.input(keys.commit(inserted))
          }
        }

        override fun afterTextChanged(editable: Editable?) {
          if (clearingInput || editable.isNullOrEmpty()) return
          clearingInput = true
          editable.clear()
          clearingInput = false
        }
      },
    )
  }

  // Keys the encoder knows are consumed on both down and up so focus never leaves the terminal.
  private fun onHardwareKey(keyCode: Int, event: KeyEvent): Boolean {
    if (volumeKeysResize && TerminalVolumeKeys.isVolumeKey(keyCode)) {
      if (event.action == KeyEvent.ACTION_DOWN) {
        TerminalVolumeKeys.resized(keyCode, canvas.fontSizeSp, fontRange)?.let { setFontSize(it); onFontSize(canvas.fontSizeSp) }
      }
      return true
    }
    val withoutModifiers = event.getUnicodeChar(event.metaState and ALT_AND_CTRL.inv())
    val unicode = if (withoutModifiers and KeyCharacterMap.COMBINING_ACCENT != 0) 0 else withoutModifiers
    val down = event.action == KeyEvent.ACTION_DOWN
    if (keyCode == KeyEvent.KEYCODE_ENTER || keyCode == KeyEvent.KEYCODE_NUMPAD_ENTER) {
      val enter = keys.hardwareKey(keyCode, event.metaState, unicode, down) ?: if (down) keys.commit("\r") else null
      if (down && enter != null) model.input(enter)
      return true
    }
    val sequence = keys.hardwareKey(keyCode, event.metaState, unicode, down) ?: return false
    if (down) {
      if (keyCode == KeyEvent.KEYCODE_DEL) sentText.removeCodePoints(1)
      model.input(sequence)
    }
    return true
  }

  private inner class SelectionDelegate : TerminalSelectionDelegate {
    override fun selectAt(col: Int, row: Int): Boolean = model.selectAt(col, row).also { render() }

    override fun anchorSelection(grabbed: Int) = model.anchorSelection(grabbed)

    override fun extendSelection(col: Int, row: Int) {
      model.extendSelection(col, row)
      render()
    }

    override fun selectAll(): Boolean = model.selectAll().also { render() }

    override fun clearSelection() {
      model.clearSelection()
      render()
    }

    override fun selectionText(): String? = model.selectionText()

    override fun selectionEnds(): SelectionEnds? = SelectionEnds.of(model.selectionEnds())

    override fun paste() = this@TerminalView.paste()
  }
}
