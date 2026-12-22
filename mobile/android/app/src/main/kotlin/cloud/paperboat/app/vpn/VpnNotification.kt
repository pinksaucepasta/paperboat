package cloud.paperboat.app.vpn

import android.app.Notification
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.net.VpnService
import androidx.core.app.NotificationCompat
import cloud.paperboat.app.MainActivity
import cloud.paperboat.app.R
import cloud.paperboat.app.notify.Notices

/**
 * The ongoing notification of the VPN service, which Android requires of a foreground service: says the VPN is on, for
 * which workspace, and what is wrong (starting, reconnecting); tapping it opens the app; "Disconnect" stops the VPN through the
 * service's own stop action (the one the app's toggle uses). While the exit node carries nothing it says that instead,
 * and "Stop using it" gives the phone its own internet back. As tailscale-android's App.buildStatusNotification
 * (android/src/main/java/com/tailscale/ipn/App.kt:719-767).
 */
object VpnNotification {
    /** The one VPN notification: the service's while on, the "off" one after (the next start replaces it). */
    const val ID = 1

    fun build(context: Context): Notification {
        // Without a network nothing is known of the exit node: that says "Reconnecting".
        val blocked = VpnStatus.exit?.takeIf { it.blocked && VpnStatus.phase == "on" && VpnStatus.online }
        val title = when {
            blocked != null -> R.string.vpn_blocked_title
            VpnStatus.phase == "starting" -> R.string.vpn_starting_title
            else -> R.string.vpn_on_title
        }
        val workspace = VpnStatus.workspace
        // The title already says the VPN is on, so "Connected" is not repeated; only a state that needs saying is.
        val status = if (VpnStatus.phase == "on" && VpnStatus.online) "" else status(context)
        return NotificationCompat.Builder(context, Notices.VPN)
            .setSmallIcon(R.drawable.ic_notification)
            .setContentTitle(context.getString(title))
            .setContentText(
                when {
                    blocked != null -> blocked.why(context)
                    workspace.isEmpty() -> status.ifEmpty { null }
                    status.isEmpty() -> workspace
                    else -> context.getString(R.string.vpn_workspace_status, workspace, status)
                },
            )
            .setContentIntent(openApp(context))
            .apply { if (blocked != null) addAction(0, context.getString(R.string.vpn_exit_stop), stopExit(context)) }
            .addAction(0, context.getString(R.string.vpn_disconnect), stop(context))
            .setOngoing(true)
            .setOnlyAlertOnce(true)
            .setCategory(NotificationCompat.CATEGORY_SERVICE)
            .build()
    }

    /** "Connected", or "Reconnecting" while the phone has no network (the core resumes by itself when it is back). */
    fun status(context: Context): String = context.getString(
        when {
            VpnStatus.phase == "starting" -> R.string.vpn_status_connecting
            VpnStatus.phase == "on" && VpnStatus.online -> R.string.vpn_status_connected
            VpnStatus.phase == "on" -> R.string.vpn_status_reconnecting
            VpnStatus.phase == "stopping" -> R.string.vpn_status_turning_off
            VpnStatus.phase == "error" -> R.string.vpn_status_error
            else -> R.string.vpn_status_off
        },
    )

    /**
     * After the VPN went off (Disconnect, the app, another VPN, the core): says so and offers Connect, silent and
     * dismissible, as tailscale-android's "Not connected" (App.kt:208-210, 718-767). Connect starts the service
     * directly while Android's VPN consent stands, else opens the app to ask for it (as the tile).
     */
    fun buildOff(context: Context): Notification {
        val connect = if (VpnService.prepare(context) == null) {
            PendingIntent.getForegroundService(context, 2, Intent(context, PaperboatVpnService::class.java), PendingIntent.FLAG_IMMUTABLE)
        } else {
            openApp(context)
        }
        return NotificationCompat.Builder(context, Notices.VPN)
            .setSmallIcon(R.drawable.ic_notification)
            .setContentTitle(context.getString(R.string.vpn_off_title))
            .setContentIntent(openApp(context))
            .addAction(0, context.getString(R.string.vpn_connect), connect)
            .setAutoCancel(true)
            .setOnlyAlertOnce(true)
            .setSilent(true)
            .setCategory(NotificationCompat.CATEGORY_STATUS)
            .build()
    }

    /** While a sign-in waits for the browser (PaperboatVpnService.hold): says why Paperboat is running. */
    fun buildSigningIn(context: Context): Notification = NotificationCompat.Builder(context, Notices.VPN)
        .setSmallIcon(R.drawable.ic_notification)
        .setContentTitle(context.getString(R.string.signing_in_title))
        .setContentText(context.getString(R.string.signing_in_text))
        .setContentIntent(openApp(context))
        .setOngoing(true)
        .setSilent(true)
        .setCategory(NotificationCompat.CATEGORY_PROGRESS)
        .build()

    fun openApp(context: Context): PendingIntent =
        PendingIntent.getActivity(context, 0, Intent(context, MainActivity::class.java), PendingIntent.FLAG_IMMUTABLE)

    /** The phone's internet traffic no longer goes through the exit node; the VPN stays on. */
    fun stopExit(context: Context): PendingIntent =
        PendingIntent.getService(context, 3, PaperboatVpnService.stopExitIntent(context), PendingIntent.FLAG_IMMUTABLE)

    private fun stop(context: Context): PendingIntent =
        PendingIntent.getService(context, 1, PaperboatVpnService.stopIntent(context), PendingIntent.FLAG_IMMUTABLE)
}
