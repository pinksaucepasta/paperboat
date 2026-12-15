package cloud.paperboat.app.vpn

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.content.pm.ServiceInfo
import android.net.VpnService
import android.os.Build
import android.os.ParcelFileDescriptor
import androidx.core.app.NotificationCompat
import androidx.core.content.ContextCompat
import cloud.paperboat.app.MainActivity
import cloud.paperboat.app.R
import cloud.paperboat.app.core.CoreHolder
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

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        if (intent?.action == ACTION_STOP) {
            worker.execute { shutDown() }
            return START_NOT_STICKY
        }
        // Started by the UI, or by Android for always-on VPN ("android.net.VpnService" action): either way, foreground now.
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
                .setConfigureIntent(openApp())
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
        CoreHolder.current()?.stopVPN()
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
        worker.execute { CoreHolder.current()?.stopVPN() } // joins the network stack: off the main thread
        worker.shutdown()
        super.onDestroy()
    }

    private fun fail(message: String) {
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
            manager.createNotificationChannel(NotificationChannel(CHANNEL, getString(R.string.vpn_channel), NotificationManager.IMPORTANCE_LOW))
        }
        val stop = PendingIntent.getService(this, 1, Intent(this, PaperboatVpnService::class.java).setAction(ACTION_STOP), PendingIntent.FLAG_IMMUTABLE)
        val notification: Notification = NotificationCompat.Builder(this, CHANNEL)
            .setSmallIcon(R.drawable.ic_notification)
            .setContentTitle(getString(R.string.vpn_on_title))
            .setContentText(getString(R.string.vpn_on_text))
            .setContentIntent(openApp())
            .addAction(0, getString(R.string.vpn_turn_off), stop)
            .setOngoing(true)
            .setCategory(NotificationCompat.CATEGORY_SERVICE)
            .build()
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.UPSIDE_DOWN_CAKE) {
            startForeground(NOTIFICATION_ID, notification, ServiceInfo.FOREGROUND_SERVICE_TYPE_SYSTEM_EXEMPTED)
        } else {
            startForeground(NOTIFICATION_ID, notification)
        }
    }

    private fun openApp(): PendingIntent =
        PendingIntent.getActivity(this, 0, Intent(this, MainActivity::class.java), PendingIntent.FLAG_IMMUTABLE)

    companion object {
        private const val ACTION_STOP = "cloud.paperboat.app.vpn.STOP"
        private const val CHANNEL = "vpn"
        private const val NOTIFICATION_ID = 1
        private const val MTU = 1280
        private const val DEVICE_ADDRESS = "100.127.0.2"
        private const val GATEWAY = "100.127.0.1"
        private const val ROUTE = "100.127.0.0"

        fun start(context: Context) = ContextCompat.startForegroundService(context, Intent(context, PaperboatVpnService::class.java))

        fun stop(context: Context) {
            context.startService(Intent(context, PaperboatVpnService::class.java).setAction(ACTION_STOP))
        }
    }
}
