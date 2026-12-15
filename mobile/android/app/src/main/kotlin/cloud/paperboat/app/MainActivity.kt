package cloud.paperboat.app

import cloud.paperboat.app.terminal.TerminalPlugin
import cloud.paperboat.app.terminal.TerminalRegistry
import cloud.paperboat.app.terminal.TerminalSink
import io.flutter.embedding.android.FlutterActivity
import io.flutter.embedding.engine.FlutterEngine

// Placeholder from the terminal/scaffold writer: the coordinator replaces this file and calls
// TerminalPlugin.register(flutterEngine) from it. The demo terminal "demo" echoes typed keys.
class MainActivity : FlutterActivity() {
    override fun configureFlutterEngine(flutterEngine: FlutterEngine) {
        super.configureFlutterEngine(flutterEngine)
        TerminalPlugin.register(flutterEngine)
        val demo = TerminalRegistry.model("demo")
        demo.sink = object : TerminalSink {
            override fun write(data: ByteArray) =
                demo.feed(String(data, Charsets.UTF_8).replace("\r", "\r\n").toByteArray())

            override fun resize(cols: Int, rows: Int) = Unit
        }
        demo.feed(DEMO.toByteArray())
    }

    private companion object {
        const val DEMO = "\u001b[1;38;2;66;117;248mPaperboat\u001b[0m terminal (libghostty-vt)\r\n" +
            "\u001b[31mred\u001b[0m \u001b[32mgreen\u001b[0m \u001b[33myellow\u001b[0m " +
            "\u001b[34mblue\u001b[0m \u001b[35mmagenta\u001b[0m \u001b[36mcyan\u001b[0m\r\n" +
            "\u001b[1mbold\u001b[0m \u001b[3mitalic\u001b[0m \u001b[4munderline\u001b[0m " +
            "\u001b[9mstrike\u001b[0m \u001b[7minverse\u001b[0m\r\n" +
            "box: ┌──┐ wide: 日本語 emoji: 🚀\r\n" +
            "type here: keys echo locally\r\n$ "
    }
}
