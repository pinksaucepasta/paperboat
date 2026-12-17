package cloud.paperboat.app.vpn

import android.app.Notification
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import androidx.core.app.NotificationCompat
import cloud.paperboat.app.MainActivity
import cloud.paperboat.app.R
import cloud.paperboat.app.notify.Notices

/**
 * The ongoing notification of the VPN service, which Android requires of a foreground service: says the VPN is on, for
 * which workspace, and what is wrong (starting, reconnecting); tapping it opens the app; "Disconnect" stops the VPN through the
 * service's own stop action (the one the app's toggle uses). As tailscale-android's App.buildStatusNotification
 * (android/src/main/java/com/tailscale/ipn/App.kt:719-767).
 */
object VpnNotification {
    fun build(context: Context): Notification {
        val title = if (VpnStatus.phase == "starting") R.string.vpn_starting_title else R.string.vpn_on_title
        val workspace = VpnStatus.workspace
        // The title already says the VPN is on, so "Connected" is not repeated; only a state that needs saying is.
        val status = if (VpnStatus.phase == "on" && VpnStatus.online) "" else status(context)
        return NotificationCompat.Builder(context, Notices.VPN)
            .setSmallIcon(R.drawable.ic_notification)
            .setContentTitle(context.getString(title))
            .setContentText(
                when {
                    workspace.isEmpty() -> status.ifEmpty { null }
                    status.isEmpty() -> workspace
                    else -> context.getString(R.string.vpn_workspace_status, workspace, status)
                },
            )
            .setContentIntent(openApp(context))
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

    fun openApp(context: Context): PendingIntent =
        PendingIntent.getActivity(context, 0, Intent(context, MainActivity::class.java), PendingIntent.FLAG_IMMUTABLE)

    private fun stop(context: Context): PendingIntent =
        PendingIntent.getService(context, 1, PaperboatVpnService.stopIntent(context), PendingIntent.FLAG_IMMUTABLE)
}
