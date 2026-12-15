package cloud.paperboat.app.vpn

import android.app.NotificationChannel
import android.app.NotificationManager
import android.content.Context
import android.content.Intent
import android.content.pm.ServiceInfo
import android.net.VpnService
import android.os.Build
import android.os.ParcelFileDescriptor
import androidx.core.content.ContextCompat
import cloud.paperboat.app.R
import cloud.paperboat.app.core.CoreHolder
import cloud.paperboat.app.core.NetworkWatcher
import org.json.JSONObject
import java.util.concurrent.Executors

/**
 * The VPN: one TUN that routes only 100.127.0.0/16 (the device's view of machines) with DNS at 100.127.0.1, so other apps
 * reach machines while the device's own traffic keeps its normal path. This app is excluded from its own VPN, so the
 * core's peer sockets and DNS forwarding never loop through it (the effect of protect(), as in
 * ~/ref/tailscale-android/libtailscale/backend.go:256-269, for every socket at once). Lifecycle follows
 * ~/ref/tailscale-android/android/src/main/java/com/tailscale/ipn/IPNService.kt:48-131: foreground first, stop on revoke.
 */
class PaperboatVpnService : VpnService() {
    private val worker = Executors.newSingleThreadExecutor()
    @Volatile private var foreground = false // a late event must not post the notification again once it is removed
    private val listener: (String) -> Unit = { if (VpnStatus.onEvent(it) && foreground) refresh() }

    override fun onCreate() {
        super.onCreate()
        CoreHolder.addListener(listener)
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        if (intent?.action == ACTION_STOP) {
            worker.execute { shutDown() }
            return START_NOT_STICKY
        }
        // Started by the UI, or by Android for always-on VPN ("android.net.VpnService" action): either way, foreground now.
        VpnStatus.phase = "starting"
        goForeground()
        worker.execute { bringUp() }
        return START_STICKY
    }

    private fun bringUp() {
        emit("starting", null)
        val core = CoreHolder.openSaved(this)
        if (core == null) {
            fail("Open Paperboat and sign in before turning on the VPN.")
            return
        }
        NetworkWatcher.start(this) // reconnecting is shown from the phone's network, also when the UI never started
        VpnStatus.account = runCatching {
            JSONObject(core.call("core.state", "{}")).getJSONObject("account").let { it.optString("email").ifEmpty { it.optString("displayName") } }
        }.getOrDefault("")
        refresh()
        val tun: ParcelFileDescriptor? = try {
            Builder()
                .setSession("Paperboat")
                .setMtu(MTU)
                .addAddress(DEVICE_ADDRESS, 32)
                .addRoute(ROUTE, 16)
                .addDnsServer(GATEWAY)
                .addDisallowedApplication(packageName)
                .setBlocking(false)
                .apply { if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) setMetered(false) }
                .setConfigureIntent(VpnNotification.openApp(this))
                .establish()
        } catch (e: Exception) {
            null
        }
        if (tun == null) {
            fail("Android did not allow the VPN. Turn it on again from Paperboat.")
            return
        }
        try {
            core.startVPN(tun.detachFd().toLong()) // Go owns the fd now and closes it on stop
        } catch (e: Exception) {
            fail(runCatching { JSONObject(e.message ?: "").getString("message") }.getOrDefault("Paperboat could not start the VPN. Turn it off and on again."))
        }
    }

    private fun shutDown() {
        foreground = false
        VpnStatus.reset()
        CoreHolder.current()?.stopVPN()
        emit("off", null) // the core says it only when a tunnel was up; a start that is cancelled still ends in "off"
        stopForeground(STOP_FOREGROUND_REMOVE)
        stopSelf()
    }

    override fun onRevoke() {
        // Another VPN took over, or the user turned it off in Settings.
        worker.execute {
            shutDown()
            emit("off", "Another VPN is on, or the VPN was turned off in Android settings.")
        }
    }

    override fun onDestroy() {
        CoreHolder.removeListener(listener)
        worker.execute { CoreHolder.current()?.stopVPN() } // joins the network stack: off the main thread
        worker.shutdown()
        super.onDestroy()
    }

    private fun fail(message: String) {
        foreground = false
        emit("error", message)
        stopForeground(STOP_FOREGROUND_REMOVE)
        stopSelf()
    }

    private fun emit(state: String, message: String?) {
        val event = JSONObject().put("type", "vpn").put("state", state)
        if (message != null) event.put("message", message)
        CoreHolder.emit(event.toString())
    }

    private fun goForeground() {
        val manager = getSystemService(NotificationManager::class.java)
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            manager.createNotificationChannel(NotificationChannel(VpnNotification.CHANNEL, getString(R.string.vpn_channel), NotificationManager.IMPORTANCE_LOW))
        }
        foreground = true
        val notification = VpnNotification.build(this)
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.UPSIDE_DOWN_CAKE) {
            startForeground(NOTIFICATION_ID, notification, ServiceInfo.FOREGROUND_SERVICE_TYPE_SYSTEM_EXEMPTED)
        } else {
            startForeground(NOTIFICATION_ID, notification)
        }
    }

    /** The same notification again with the current account and connected/reconnecting. */
    private fun refresh() = getSystemService(NotificationManager::class.java).notify(NOTIFICATION_ID, VpnNotification.build(this))

    companion object {
        private const val ACTION_STOP = "cloud.paperboat.app.vpn.STOP"
        private const val NOTIFICATION_ID = 1
        private const val MTU = 1280
        private const val DEVICE_ADDRESS = "100.127.0.2"
        private const val GATEWAY = "100.127.0.1"
        private const val ROUTE = "100.127.0.0"

        fun start(context: Context) = ContextCompat.startForegroundService(context, Intent(context, PaperboatVpnService::class.java))

        /** The one way the VPN is turned off: the app's toggle, the notification's Disconnect and the tile all send this. */
        fun stopIntent(context: Context) = Intent(context, PaperboatVpnService::class.java).setAction(ACTION_STOP)

        fun stop(context: Context) {
            context.startService(stopIntent(context))
        }
    }
}
