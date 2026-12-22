package cloud.paperboat.app.vpn

import android.app.NotificationManager
import android.content.Context
import android.content.Intent
import android.content.pm.ServiceInfo
import android.net.VpnService
import android.os.Build
import android.os.Handler
import android.os.Looper
import android.os.ParcelFileDescriptor
import androidx.core.content.ContextCompat
import cloud.paperboat.app.core.CoreHolder
import cloud.paperboat.app.core.NetworkWatcher
import cloud.paperboat.app.notify.Notices
import org.json.JSONObject
import java.util.concurrent.Executors

/**
 * The VPN: one TUN that routes only 100.127.0.0/16 (the device's view of machines) with DNS at 100.127.0.1, so other apps
 * reach machines while the device's own traffic keeps its normal path; with an exit node chosen it takes every public
 * address too (the core's vpn.routes). This app is excluded from its own VPN, so the
 * core's peer sockets and DNS forwarding never loop through it (the effect of protect(), as in
 * ~/ref/tailscale-android/libtailscale/backend.go:256-269, for every socket at once). Lifecycle follows
 * ~/ref/tailscale-android/android/src/main/java/com/tailscale/ipn/IPNService.kt:48-131: foreground first, stop on revoke.
 * A start that cannot finish (signed out, Android refused) says why in a notice (Notices), never only by vanishing.
 */
class PaperboatVpnService : VpnService() {
    private val worker = Executors.newSingleThreadExecutor()
    @Volatile private var foreground = false // a late event must not post the notification again once it is removed
    private var holding = false // in the foreground for a sign-in only (main thread)
    private val listener: (String) -> Unit = { line ->
        if (VpnStatus.onEvent(line) && foreground) {
            if (VpnStatus.phase == "off" || VpnStatus.phase == "error") worker.execute { stoppedByCore() } else refresh()
        }
        // Another exit node, or none: the TUN is made again with its routes; Android swaps them without a gap.
        if (foreground && exitChanged(line)) worker.execute { if (foreground) bringUp() }
        // The server revoked this device: nothing the VPN serves answers any more (the account notice says why).
        if (foreground && revoked(line)) worker.execute { if (foreground) shutDown(quiet = true) }
    }

    override fun onCreate() {
        super.onCreate()
        Notices.listen(this)
        CoreHolder.addListener(listener)
        instance = this
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        when (intent?.action) {
            ACTION_HOLD -> hold()
            ACTION_RELEASE -> if (unheld()) endHold()
        }
        // A hold or release must not undo the running VPN's restart after a kill (always-on).
        if (intent?.action == ACTION_HOLD || intent?.action == ACTION_RELEASE) return if (foreground) START_STICKY else START_NOT_STICKY
        if (intent?.action == ACTION_STOP) {
            val quiet = intent.getBooleanExtra(EXTRA_QUIET, false)
            worker.execute { shutDown(quiet) }
            return START_NOT_STICKY
        }
        if (intent?.action == ACTION_STOP_EXIT) {
            val idle = !foreground && !holding // from a notice that outlived the VPN
            worker.execute {
                runCatching { CoreHolder.openSaved(this)?.call("exit.set", """{"machineId":""}""") }
                if (idle) stopSelf(startId)
            }
            return if (foreground) START_STICKY else START_NOT_STICKY
        }
        // Started by the UI, or by Android for always-on VPN ("android.net.VpnService" action): either way, foreground now.
        VpnStatus.phase = "starting"
        VpnStatus.lockdown = Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q && runCatching { isLockdownEnabled }.getOrDefault(false)
        holding = false // the VPN's own foreground takes over a sign-in hold
        goForeground()
        worker.execute { bringUp() }
        return START_STICKY
    }

    private fun bringUp() {
        emit("starting", null)
        val core = CoreHolder.openSaved(this)
        if (core == null) {
            fail("Open Paperboat and sign in to turn on the VPN.", signedOut = true)
            return
        }
        NetworkWatcher.start(this) // reconnecting is shown from the phone's network, also when the UI never started
        VpnStatus.workspace = runCatching {
            JSONObject(core.call("core.state", "{}")).getJSONObject("workspace").optString("name")
        }.getOrDefault("")
        refresh()
        val tun: ParcelFileDescriptor? = try {
            val routes = JSONObject(core.call("vpn.routes", "{}")).getJSONArray("routes")
            Builder()
                .setSession("Paperboat")
                .setMtu(MTU)
                .addAddress(DEVICE_ADDRESS, 32)
                .apply {
                    if (routes.length() > 1) addAddress(DEVICE_ADDRESS6, 128)
                    for (i in 0 until routes.length()) routes.getString(i).split('/').let { addRoute(it[0], it[1].toInt()) }
                }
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
            val error = runCatching { JSONObject(e.message ?: "") }.getOrNull()
            fail(
                error?.optString("message")?.ifEmpty { null } ?: "Paperboat could not start the VPN. Turn it off and on again.",
                signedOut = error?.optString("code") == "signed_out",
            )
        }
    }

    /** Turns the VPN off; unless [quiet] (signed out: the account notice says why), a VPN that was on says it is off. */
    private fun shutDown(quiet: Boolean = false) {
        val wasOn = foreground
        foreground = false
        VpnStatus.reset()
        CoreHolder.current()?.stopVPN()
        emit("off", null) // the core says it only when a tunnel was up; a start that is cancelled still ends in "off"
        stopForeground(STOP_FOREGROUND_REMOVE)
        VpnStatus.lockdown = false // read again at the next start
        val manager = getSystemService(NotificationManager::class.java)
        if (wasOn && !quiet) manager.notify(VpnNotification.ID, VpnNotification.buildOff(this)) else if (quiet) manager.cancel(VpnNotification.ID)
        stopSelf()
    }

    override fun onRevoke() {
        // Another VPN took over, or the user turned it off in Settings.
        VpnStatus.lockdown = false
        worker.execute {
            shutDown()
            emit("off", "Another VPN is on, or the VPN was turned off in Android settings.")
        }
    }

    override fun onDestroy() {
        if (instance === this) instance = null
        CoreHolder.removeListener(listener)
        worker.execute { CoreHolder.current()?.stopVPN() } // joins the network stack: off the main thread
        worker.shutdown()
        super.onDestroy()
    }

    /**
     * The core turned the VPN off by itself (a workspace switch it could not finish, sign-out): the service and its
     * notification go too. A start in progress (whose StopVPN also says "off") has finished by now on this worker.
     */
    private fun stoppedByCore() {
        if (!foreground) return
        val state = runCatching { JSONObject(CoreHolder.current()!!.call("vpn.state", "{}")).optString("state") }.getOrNull()
        if (state != "on") shutDown()
    }

    private fun fail(message: String, signedOut: Boolean = false) {
        foreground = false
        emit("error", message)
        if (signedOut) Notices.signedOut(this, message) else Notices.vpnFailed(this, message)
        VpnStatus.lockdown = false // read again at the next start
        stopForeground(STOP_FOREGROUND_REMOVE)
        stopSelf()
    }

    private fun emit(state: String, message: String?) {
        val event = JSONObject().put("type", "vpn").put("state", state)
        if (message != null) event.put("message", message)
        CoreHolder.emit(event.toString())
    }

    private fun goForeground() {
        Notices.channels(this)
        foreground = true
        val notification = VpnNotification.build(this)
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.UPSIDE_DOWN_CAKE) {
            startForeground(VpnNotification.ID, notification, ServiceInfo.FOREGROUND_SERVICE_TYPE_SYSTEM_EXEMPTED)
        } else {
            startForeground(VpnNotification.ID, notification)
        }
    }

    /**
     * Holds the process in the foreground while the user signs in in the browser, so Android neither freezes it nor
     * cuts its network before the approval arrives (tailscale-android App.kt:620-635 starts its VPN service
     * foreground-only for this, IPNService.kt:62-67). With VPN consent the type is systemExempted, as there; before
     * consent Android 14+ refuses systemExempted (it needs the ACTIVATE_VPN app-op or an exact-alarm permission), where
     * Tailscale only catches the refusal (IPNService.kt:150-156): the closest allowed type is shortService, about 3
     * minutes, which covers the usual approval.
     */
    private fun hold() {
        if (foreground) return // the VPN is on: already in the foreground
        Notices.channels(this)
        try {
            val notification = VpnNotification.buildSigningIn(this)
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.UPSIDE_DOWN_CAKE) {
                val consent = runCatching { VpnService.prepare(this) == null }.getOrDefault(false)
                startForeground(VpnNotification.ID, notification, holdType(consent))
            } else {
                startForeground(VpnNotification.ID, notification)
            }
            holding = true
        } catch (e: RuntimeException) { // refused anyway: sign-in still works while the app is open
            stopSelf()
            return
        }
        if (unheld()) endHold() // the sign-in ended before this start arrived
    }

    /** Sign-in ended (or the shortService time ran out): the hold goes, unless the VPN came on meanwhile. */
    private fun endHold() {
        if (!holding) {
            if (!foreground) stopSelf()
            return
        }
        holding = false
        if (foreground) return
        stopForeground(STOP_FOREGROUND_REMOVE)
        stopSelf()
    }

    // shortService ends with onTimeout(int); the two-argument one (Android 15+, timed types) ends a hold the same way.
    // Either must stop within seconds, whatever sign-in still waits for.
    override fun onTimeout(startId: Int) = timedOut()

    override fun onTimeout(startId: Int, fgsType: Int) = timedOut()

    /** Every waiting sign-in loses its hold; their later releases carry the old generation and change nothing. */
    private fun timedOut() {
        synchronized(Companion) {
            holds = 0
            generation++
        }
        endHold()
    }

    /** The same notification again with the current workspace and what is wrong (starting, reconnecting). */
    private fun refresh() = getSystemService(NotificationManager::class.java).notify(VpnNotification.ID, VpnNotification.build(this))

    companion object {
        private const val ACTION_STOP = "cloud.paperboat.app.vpn.STOP"
        private const val ACTION_STOP_EXIT = "cloud.paperboat.app.vpn.STOP_EXIT"
        private const val EXTRA_QUIET = "quiet"
        private const val ACTION_HOLD = "cloud.paperboat.app.vpn.HOLD"
        private const val ACTION_RELEASE = "cloud.paperboat.app.vpn.RELEASE"
        // Sign-ins waiting (a cancel and a quick retry overlap) and the generation they hold in: a timeout starts a new
        // one, so a wait that outlived its timed-out hold cannot release a newer sign-in's. Guarded by Companion.
        private var holds = 0
        private var generation = 0
        @Volatile private var instance: PaperboatVpnService? = null
        private val main = Handler(Looper.getMainLooper())
        private const val MTU = 1280
        private const val DEVICE_ADDRESS = "100.127.0.2"
        private const val GATEWAY = "100.127.0.1"
        private const val DEVICE_ADDRESS6 = "fd64:7f00::2" // so that IPv6 can be routed here, and refused, too

        fun start(context: Context) = ContextCompat.startForegroundService(context, Intent(context, PaperboatVpnService::class.java))

        /** The one way the VPN is turned off: the app's toggle, the notification's Disconnect and the tile all send this. */
        fun stopIntent(context: Context) = Intent(context, PaperboatVpnService::class.java).setAction(ACTION_STOP)

        fun stopExitIntent(context: Context) = Intent(context, PaperboatVpnService::class.java).setAction(ACTION_STOP_EXIT)

        /** [quiet]: signing out, so no "VPN is off · Connect" notification is left behind. */
        fun stop(context: Context, quiet: Boolean = false) {
            context.startService(stopIntent(context).putExtra(EXTRA_QUIET, quiet))
        }

        /**
         * Keeps the process in the foreground while a sign-in waits for the browser; each hold ends with one [release].
         * Called while the app is still in front (signIn.start), as Tailscale starts it before the browser opens.
         */
        fun hold(context: Context): Int {
            val (first, token) = synchronized(Companion) { (++holds == 1) to generation }
            if (first) {
                runCatching {
                    ContextCompat.startForegroundService(context, Intent(context, PaperboatVpnService::class.java).setAction(ACTION_HOLD))
                }
            }
            return token
        }

        private fun unheld() = synchronized(Companion) { holds == 0 }

        /** Ends the hold [hold] returned [token] for; one from before a timeout changes nothing. */
        fun release(context: Context, token: Int) {
            val last = synchronized(Companion) {
                if (token != generation || holds == 0) return
                --holds == 0
            }
            if (!last) return
            // The running service directly: a start from the background may be refused, and the hold must end.
            val service = instance
            if (service != null) {
                main.post { if (unheld()) service.endHold() }
            } else {
                runCatching { context.startService(Intent(context, PaperboatVpnService::class.java).setAction(ACTION_RELEASE)) }
            }
        }

        /** systemExempted needs VPN consent on Android 14+; without it, shortService is the type Android allows. */
        fun holdType(consent: Boolean): Int =
            if (consent) ServiceInfo.FOREGROUND_SERVICE_TYPE_SYSTEM_EXEMPTED else ServiceInfo.FOREGROUND_SERVICE_TYPE_SHORT_SERVICE

        fun exitChanged(line: String): Boolean = runCatching { JSONObject(line).optString("type") == "exit" }.getOrDefault(false)

        /** A `session` event that says this device is signed out (CONTRACT.md §1 Events). */
        fun revoked(line: String): Boolean = runCatching {
            JSONObject(line).let { it.optString("type") == "session" && !it.optBoolean("signedIn", true) }
        }.getOrDefault(false)
    }
}
