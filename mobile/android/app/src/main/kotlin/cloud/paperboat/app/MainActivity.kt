package cloud.paperboat.app

import android.content.Intent
import android.net.Uri
import android.os.Build
import android.os.Bundle
import cloud.paperboat.app.core.CoreHolder
import cloud.paperboat.app.core.CorePlugin
import cloud.paperboat.app.core.NetworkWatcher
import cloud.paperboat.app.notify.Notices
import cloud.paperboat.app.terminal.TerminalPlugin
import io.flutter.embedding.android.FlutterActivity
import io.flutter.embedding.engine.FlutterEngine

/** Hosts the Flutter UI, the core bridge and the native terminal; receives shared files and server links. */
class MainActivity : FlutterActivity() {
    private var core: CorePlugin? = null

    // The activity is exported (launcher, share sheet): another app's intent must not pick the first screen.
    override fun getInitialRoute(): String = "/"

    override fun configureFlutterEngine(flutterEngine: FlutterEngine) {
        super.configureFlutterEngine(flutterEngine)
        core = CorePlugin(this, flutterEngine)
        TerminalPlugin.register(flutterEngine)
    }

    override fun cleanUpFlutterEngine(flutterEngine: FlutterEngine) {
        core?.dispose()
        core = null
        TerminalPlugin.unregister()
        super.cleanUpFlutterEngine(flutterEngine)
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        if (savedInstanceState == null) shared(intent)
    }

    // Back in the foreground the phone may be on another network than the last report said: read it again, so the
    // offline line, the peer paths and the terminals follow the network the phone is on now (unchanged: nothing).
    override fun onResume() {
        super.onResume()
        NetworkWatcher.refresh()
    }

    // While the screen shows, transfer results are not repeated as notifications.
    override fun onStart() {
        super.onStart()
        Notices.appVisible = true
        CoreHolder.foreground(true) // a core the VPN or a push opened thinks it is off screen
        Notices.cancelAccount(this) // the app shows sign-in itself
    }

    override fun onStop() {
        Notices.appVisible = false
        super.onStop()
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        shared(intent)
    }

    @Deprecated("FlutterActivity is not a ComponentActivity; results arrive here")
    override fun onActivityResult(requestCode: Int, resultCode: Int, data: Intent?) {
        if (core?.onActivityResult(requestCode, resultCode, data) != true) {
            @Suppress("DEPRECATION")
            super.onActivityResult(requestCode, resultCode, data)
        }
    }

    override fun onRequestPermissionsResult(requestCode: Int, permissions: Array<String>, grantResults: IntArray) {
        if (core?.onPermissionResult(requestCode) != true) super.onRequestPermissionsResult(requestCode, permissions, grantResults)
    }

    private fun shared(intent: Intent?) {
        if (intent == null || intent.flags and Intent.FLAG_ACTIVITY_LAUNCHED_FROM_HISTORY != 0) return
        if (intent.action == Intent.ACTION_VIEW) {
            // Anyone can make such a link: the app only shows the address and asks, and the core checks it.
            val link = intent.data?.takeIf { it.scheme == "paperboat" && it.host == "server" } ?: return
            runCatching { link.getQueryParameter("address") }.getOrNull()?.trim()?.takeIf { it.length in 1..300 }?.let { core?.onServerLink(it) }
            return
        }
        val uris: List<Uri> = runCatching {
            when (intent.action) {
                Intent.ACTION_SEND -> listOfNotNull(stream(intent))
                Intent.ACTION_SEND_MULTIPLE -> streams(intent)
                else -> emptyList()
            }
        }.getOrDefault(emptyList())
        if (uris.isNotEmpty()) core?.onShared(uris)
    }

    @Suppress("DEPRECATION")
    private fun stream(intent: Intent): Uri? =
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) intent.getParcelableExtra(Intent.EXTRA_STREAM, Uri::class.java) else intent.getParcelableExtra(Intent.EXTRA_STREAM)

    @Suppress("DEPRECATION")
    private fun streams(intent: Intent): List<Uri> =
        (if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) intent.getParcelableArrayListExtra(Intent.EXTRA_STREAM, Uri::class.java) else intent.getParcelableArrayListExtra(Intent.EXTRA_STREAM)).orEmpty()
}
