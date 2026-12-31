package cloud.paperboat.app.core

import android.content.Context
import android.net.Uri
import android.os.Build
import android.os.Handler
import android.os.Looper
import android.provider.Settings
import cloud.paperboat.app.notify.Notices
import cloud.paperboat.app.notify.Wake
import cloud.paperboat.app.terminal.TerminalRegistry
import cloud.paperboat.app.terminal.TerminalSink
import cloud.paperboat.core.mobile.Core
import cloud.paperboat.core.mobile.Mobile
import cloud.paperboat.core.mobile.Platform
import java.io.File
import java.net.NetworkInterface
import java.util.Collections
import java.util.concurrent.CopyOnWriteArraySet
import kotlin.concurrent.thread
import org.json.JSONArray
import org.json.JSONObject

/**
 * The one Go core of the app process, shared by the Flutter UI and the VPN service (both run in this process, so the
 * VPN keeps the core alive while the UI is gone, like tailscale-android's App + IPNService).
 */
object CoreHolder {
    @Volatile private var core: Core? = null
    private lateinit var secrets: KeystoreSecrets
    private lateinit var picked: PickedFiles
    private lateinit var appContext: Context
    private val main = Handler(Looper.getMainLooper())
    private val listeners = CopyOnWriteArraySet<(String) -> Unit>()

    /** Opens the core once; later calls return the same instance. [serverUrl] comes from the build configuration. */
    @Synchronized
    fun open(context: Context, serverUrl: String, reportingDsn: String, release: String): Core {
        core?.let { return it }
        val app = context.applicationContext
        appContext = app
        app.getSharedPreferences(PREFS, Context.MODE_PRIVATE).edit()
            .putString(SERVER_URL, serverUrl).putString(REPORTING_DSN, reportingDsn).putString(RELEASE, release).apply()
        Mobile.startErrorReporting(reportingDsn, release, app.filesDir.absolutePath)
        secrets = KeystoreSecrets(app)
        if (!::picked.isInitialized) picked = PickedFiles(app).also { it.release() }
        val opened = Mobile.new_(app.filesDir.absolutePath, serverUrl, deviceName(app), platform)
        dropStoredReports(app.cacheDir, opened.reportsAllowed())
        val version = app.packageManager.getPackageInfo(app.packageName, 0).versionName ?: ""
        opened.setDevice("${Build.MANUFACTURER} ${Build.MODEL}".trim(), Build.VERSION.RELEASE, version)
        core = opened
        return opened
    }

    /** The core, reopened with the last server address when the VPN service starts without the UI (always-on VPN). */
    fun openSaved(context: Context): Core? {
        core?.let { return it }
        val prefs = context.applicationContext.getSharedPreferences(PREFS, Context.MODE_PRIVATE)
        val url = prefs.getString(SERVER_URL, null) ?: return null
        val opened = open(context, url, prefs.getString(REPORTING_DSN, null) ?: "", prefs.getString(RELEASE, null) ?: "")
        // Opened by the VPN or a push with no screen showing: the core must not count itself as on screen.
        if (!Notices.appVisible) foreground(false)
        return opened
    }

    /** Whether the app is on screen: the core holds the phone online by it (cli/mobile/account_events.go). */
    fun foreground(shown: Boolean) {
        runCatching { core?.call("app.foreground", JSONObject().put("foreground", shown).toString()) }
    }

    /**
     * Sentry keeps a crash it could not send in the cache folder (its AndroidOptionsInitializer) and sends it when it
     * starts next. The app starts it only after the core allowed reports; what is stored while they are not is deleted.
     */
    internal fun dropStoredReports(cacheDir: File, allowed: Boolean) {
        if (!allowed) File(cacheDir, "sentry").deleteRecursively()
    }

    fun current(): Core? = core

    /**
     * Closes the core and opens it again from the saved build values: after the server changed (server.set) or sign-out
     * put it back on the build's, the new core reads the server from its storage (cli/mobile/server.go).
     */
    @Synchronized
    fun reopen(context: Context): Core? {
        core?.close()
        core = null
        return openSaved(context)
    }

    private const val PREFS = "paperboat_app"
    private const val SERVER_URL = "server_url"
    private const val REPORTING_DSN = "reporting_dsn"
    private const val RELEASE = "release"

    fun wipeSecrets() = secrets.wipe()

    /** Event lines for Dart; delivered on the main thread. */
    fun addListener(listener: (String) -> Unit) = listeners.add(listener)
    fun removeListener(listener: (String) -> Unit) = listeners.remove(listener)

    fun emit(line: String) = onMain { listeners.forEach { it(line) } }

    /** Runs [task] on the main thread, after every event sent before. */
    fun onMain(task: () -> Unit) {
        main.post(task)
    }

    private val platform = object : Platform {
        override fun secretGet(ref: String): String = secrets.get(ref)
        override fun secretSet(ref: String, value: String) = secrets.set(ref, value)
        override fun secretDelete(ref: String) = secrets.delete(ref)
        override fun openFile(uri: String): Long = picked.open(Uri.parse(uri)).detachFd().toLong()
        override fun event(json: String) {
            // The server has no address to wake this phone at (cli/mobile/wake.go).
            if (json == """{"type":"push.missing"}""") thread(name = "push-register") { runCatching { Wake.register(appContext) } } else emit(json)
        }
        override fun terminalOutput(handle: String, data: ByteArray) = TerminalRegistry.model(handle).feed(data)
        override fun terminalReset(handle: String) = TerminalRegistry.model(handle).reset()
        override fun terminalHistory(handle: String, data: ByteArray) = TerminalRegistry.model(handle).history(data)

        /**
         * Android denies Go's interface listing to apps, so the core asks here (cli/mobile/interfaces.go); as
         * tailscale-android's App.getInterfacesAsJson (android/src/main/java/com/tailscale/ipn/App.kt:390).
         */
        override fun interfaces(): String {
            val out = JSONArray()
            for (nif in Collections.list(NetworkInterface.getNetworkInterfaces() ?: return "[]")) {
                runCatching {
                    val addrs = JSONArray()
                    for (ia in nif.interfaceAddresses) {
                        val host = ia.address?.hostAddress ?: continue
                        addrs.put(JSONObject().put("ip", host).put("prefixLen", ia.networkPrefixLength.toInt()))
                    }
                    out.put(
                        JSONObject().put("name", nif.name).put("index", nif.index).put("mtu", nif.mtu)
                            .put("up", nif.isUp).put("broadcast", nif.supportsMulticast()).put("loopback", nif.isLoopback)
                            .put("pointToPoint", nif.isPointToPoint).put("multicast", nif.supportsMulticast())
                            .put("addrs", addrs),
                    )
                }
            }
            return out.toString()
        }
    }

    /** Routes a terminal view's typed input and grid size to the core. */
    fun sinkFor(handle: String) = object : TerminalSink {
        override fun write(data: ByteArray) {
            runCatching { core?.terminalWrite(handle, data) }
        }

        override fun resize(cols: Int, rows: Int) {
            runCatching { core?.terminalResize(handle, cols.toLong(), rows.toLong()) }
        }

        override fun fit() {
            runCatching { core?.terminalFit(handle) }
        }

        override fun visible(on: Boolean) {
            runCatching { core?.terminalVisible(handle, on) }
        }
    }

    /** The name the console shows for this device: the user's device name, else the model. */
    private fun deviceName(context: Context): String {
        val named = runCatching { Settings.Global.getString(context.contentResolver, Settings.Global.DEVICE_NAME) }.getOrNull()
        return (named?.trim()?.takeIf { it.isNotEmpty() } ?: "${Build.MANUFACTURER} ${Build.MODEL}".trim()).take(60)
    }
}
