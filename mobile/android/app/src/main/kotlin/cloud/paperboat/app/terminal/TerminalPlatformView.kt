package cloud.paperboat.app.terminal

import android.content.Context
import android.view.View
import io.flutter.plugin.common.BinaryMessenger
import io.flutter.plugin.common.MethodCall
import io.flutter.plugin.common.MethodChannel
import io.flutter.plugin.common.StandardMessageCodec
import io.flutter.plugin.platform.PlatformView
import io.flutter.plugin.platform.PlatformViewFactory

/**
 * Flutter `AndroidView(viewType: "paperboat/terminal", creationParams: {handle, fontSize, dark})`.
 * View-local calls arrive on `paperboat/terminal/<viewId>`: setFontSize {size}, setDark {dark},
 * focus, copy -> {copied}, paste, selectAll. Pinch zoom is reported back on the same channel as
 * the method `event` with {type: "fontSize", size}.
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
    val dark = params["dark"] as? Boolean ?: true
    terminalView = TerminalView(context, TerminalRegistry.model(handle), fontSize, dark) { size ->
      channel.invokeMethod("event", mapOf("type" to "fontSize", "size" to size.toDouble()))
    }
    channel.setMethodCallHandler(this)
  }

  override fun getView(): View = terminalView

  override fun dispose() {
    channel.setMethodCallHandler(null)
  }

  override fun onMethodCall(call: MethodCall, result: MethodChannel.Result) {
    when (call.method) {
      "setFontSize" -> withNumber(call, "size", result) { terminalView.setFontSize(it.toFloat()) }
      "setDark" -> {
        val dark = call.argument<Boolean>("dark")
        if (dark == null) badArguments(call, result) else terminalView.setDark(dark).also { result.success(null) }
      }
      "focus" -> terminalView.focusInput().also { result.success(null) }
      "copy" -> result.success(mapOf("copied" to terminalView.copy()))
      "paste" -> terminalView.paste().also { result.success(null) }
      "selectAll" -> terminalView.selectAll().also { result.success(null) }
      else -> result.notImplemented()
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
  }
}

internal class TerminalViewFactory(
  private val messenger: BinaryMessenger
) : PlatformViewFactory(StandardMessageCodec.INSTANCE) {
  override fun create(context: Context, viewId: Int, args: Any?): PlatformView =
    TerminalPlatformView(context, viewId, messenger, args as? Map<*, *> ?: emptyMap<Any, Any>())
}
