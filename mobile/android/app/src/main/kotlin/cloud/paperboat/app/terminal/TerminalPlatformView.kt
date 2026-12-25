package cloud.paperboat.app.terminal

import android.Manifest
import android.app.Activity
import android.content.Context
import android.content.ContextWrapper
import android.content.pm.PackageManager
import android.os.Build
import android.view.View
import io.flutter.plugin.common.BinaryMessenger
import io.flutter.plugin.common.MethodCall
import io.flutter.plugin.common.MethodChannel
import io.flutter.plugin.common.StandardMessageCodec
import io.flutter.plugin.platform.PlatformView
import io.flutter.plugin.platform.PlatformViewFactory

/**
 * Flutter `AndroidView(viewType: "paperboat/terminal", creationParams: {handle, fontSize, minFontSize, maxFontSize, theme, ...})`.
 * View-local calls arrive on `paperboat/terminal/<viewId>`: setFontSize {size}, setCovered {px} (the keyboard is over this much of the view), setTheme {foreground, background, cursor, selection, palette},
 * focus, copy -> {copied}, paste, selectAll, setModifiers {ctrl, alt, ctrlLock, altLock} (the row's sticky latch; a locked one stays on until turned off),
 * sendKey {key} (esc, tab, up, down, left, right, home, end, pageUp, pageDown, insert, delete, f1..f12) and sendText {text},
 * setBell {sound, vibrate, notify, volume, label}, setVolumeKeys {on} (the volume keys resize the text),
 * submit {text, enter} (one paste, then Enter when asked),
 * search {text, step} -> {total, index} (marks a match and scrolls to it; empty text ends it),
 * links -> {links: [url]} (web links on the screen and in its scrollback), openLink {url} and requestNotifications.
 * The view reports back on the same channel as the method `event`: pinch zoom as
 * {type: "fontSize", size}, and a key using up the latch as {type: "modifiers", ctrl, alt}.
 */
internal class TerminalPlatformView(
  context: Context,
  viewId: Int,
  messenger: BinaryMessenger,
  params: Map<*, *>
) : PlatformView, MethodChannel.MethodCallHandler {
  private val channel = MethodChannel(messenger, "paperboat/terminal/$viewId")
  private val terminalView: TerminalView

  init {
    val handle = requireNotNull(params["handle"] as? String) { "terminal view needs a handle" }
    val fontSize = (params["fontSize"] as? Number)?.toFloat() ?: DEFAULT_FONT_SP
    val fontRange = FontRange(
      requireNotNull((params["minFontSize"] as? Number)?.toFloat()) { "terminal view needs minFontSize" },
      requireNotNull((params["maxFontSize"] as? Number)?.toFloat()) { "terminal view needs maxFontSize" },
    )
    val theme = requireNotNull(TerminalTheme.fromMap(params["theme"] as? Map<*, *>)) { "terminal view needs a theme" }
    TerminalAlerts.attach(context)
    terminalView = TerminalView(
      context,
      TerminalRegistry.model(handle),
      fontSize,
      fontRange,
      theme,
      { size -> channel.invokeMethod("event", mapOf("type" to "fontSize", "size" to size.toDouble())) },
      { ctrl, alt -> channel.invokeMethod("event", mapOf("type" to "modifiers", "ctrl" to ctrl, "alt" to alt)) }
    )
    (params["bell"] as? Map<*, *>)?.let(::applyBell)
    terminalView.setVolumeKeysResize(params["volumeKeys"] as? Boolean ?: false)
    terminalView.setCovered((params["covered"] as? Number)?.toInt() ?: 0)
    channel.setMethodCallHandler(this)
  }

  private fun applyBell(args: Map<*, *>) {
    val config = BellConfig(
      sound = args["sound"] as? Boolean ?: false,
      vibrate = args["vibrate"] as? Boolean ?: false,
      notify = args["notify"] as? Boolean ?: false,
      volume = (args["volume"] as? Number)?.toFloat()?.coerceIn(0f, 1f) ?: BellConfig().volume,
    )
    terminalView.setBell(config, args["label"] as? String ?: "")
  }

  override fun getView(): View = terminalView

  override fun dispose() {
    channel.setMethodCallHandler(null)
  }

  override fun onMethodCall(call: MethodCall, result: MethodChannel.Result) {
    when (call.method) {
      "setFontSize" -> withNumber(call, "size", result) { terminalView.setFontSize(it.toFloat()) }
      "setCovered" -> withNumber(call, "px", result) { terminalView.setCovered(it.toInt()) }
      "setTheme" -> {
        val theme = TerminalTheme.fromMap(call.arguments as? Map<*, *>)
        if (theme == null) badArguments(call, result) else terminalView.setTheme(theme).also { result.success(null) }
      }
      "setModifiers" -> {
        val ctrl = call.argument<Boolean>("ctrl")
        val alt = call.argument<Boolean>("alt")
        val ctrlLock = call.argument<Boolean>("ctrlLock") ?: false
        val altLock = call.argument<Boolean>("altLock") ?: false
        if (ctrl == null || alt == null) {
          badArguments(call, result)
        } else {
          terminalView.setModifiers(ctrl, alt, ctrlLock, altLock)
          result.success(null)
        }
      }
      "sendKey" -> {
        val key = call.argument<String>("key")
        if (key == null || !terminalView.sendKey(key)) badArguments(call, result) else result.success(null)
      }
      "sendText" -> {
        val text = call.argument<String>("text")
        if (text == null) badArguments(call, result) else terminalView.sendText(text).also { result.success(null) }
      }
      "setBell" -> {
        val args = call.arguments as? Map<*, *>
        if (args == null) badArguments(call, result) else applyBell(args).also { result.success(null) }
      }
      "setVolumeKeys" -> {
        val on = call.argument<Boolean>("on")
        if (on == null) badArguments(call, result) else terminalView.setVolumeKeysResize(on).also { result.success(null) }
      }
      "submit" -> {
        val text = call.argument<String>("text")
        val enter = call.argument<Boolean>("enter")
        if (text == null || enter == null || text.length > MAX_SUBMIT) {
          badArguments(call, result)
        } else {
          terminalView.submit(text, enter)
          result.success(null)
        }
      }
      "search" -> {
        val text = call.argument<String>("text")
        val step = call.argument<Int>("step")
        if (text == null || step == null || text.length > MAX_SEARCH) badArguments(call, result) else result.success(terminalView.search(text, step))
      }
      "links" -> result.success(mapOf("links" to terminalView.links()))
      "openLink" -> {
        val url = call.argument<String>("url")
        if (url == null || !terminalView.openLink(url)) {
          result.error("cannot_open", "No app on this phone can open that link.", null)
        } else {
          result.success(null)
        }
      }
      "requestNotifications" -> requestNotifications().also { result.success(null) }
      "focus" -> terminalView.focusInput().also { result.success(null) }
      "copy" -> result.success(mapOf("copied" to terminalView.copy()))
      "paste" -> terminalView.paste().also { result.success(null) }
      "selectAll" -> terminalView.selectAll().also { result.success(null) }
      else -> result.notImplemented()
    }
  }

  /** Android 13+ asks before a bell notification can show; the answer is read when a bell rings, so none is kept. */
  private fun requestNotifications() {
    if (Build.VERSION.SDK_INT < Build.VERSION_CODES.TIRAMISU) return
    var owner = terminalView.context
    while (owner is ContextWrapper && owner !is Activity) owner = owner.baseContext
    val activity = owner as? Activity ?: return
    if (activity.checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED) {
      activity.requestPermissions(arrayOf(Manifest.permission.POST_NOTIFICATIONS), REQUEST_NOTIFICATIONS)
    }
  }

  private fun withNumber(call: MethodCall, key: String, result: MethodChannel.Result, apply: (Double) -> Unit) {
    val value = call.argument<Number>(key)
    if (value == null) {
      badArguments(call, result)
    } else {
      apply(value.toDouble())
      result.success(null)
    }
  }

  private fun badArguments(call: MethodCall, result: MethodChannel.Result) =
    result.error("bad_arguments", "The terminal call ${call.method} is missing an argument.", null)

  private companion object {
    const val DEFAULT_FONT_SP = 14f
    const val MAX_SEARCH = 1000
    const val MAX_SUBMIT = 100_000
    const val REQUEST_NOTIFICATIONS = 4721
  }
}

internal class TerminalViewFactory(
  private val messenger: BinaryMessenger
) : PlatformViewFactory(StandardMessageCodec.INSTANCE) {
  override fun create(context: Context, viewId: Int, args: Any?): PlatformView =
    TerminalPlatformView(context, viewId, messenger, args as? Map<*, *> ?: emptyMap<Any, Any>())
}
