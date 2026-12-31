package cloud.paperboat.app.notify

import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.provider.Settings
import androidx.core.app.NotificationCompat
import cloud.paperboat.app.R
import cloud.paperboat.app.core.CoreHolder
import cloud.paperboat.app.core.SavedFiles
import cloud.paperboat.app.terminal.TerminalNotices
import cloud.paperboat.app.vpn.VpnExit
import cloud.paperboat.app.vpn.VpnNotification
import cloud.paperboat.app.vpn.VpnStatus
import org.json.JSONObject

/**
 * The app's notification channels and the notices that need the user: the account (signed out, sign-in revoked) and
 * the VPN's health (it could not start). One channel per kind, so each can be muted on its own, as tailscale-android's
 * status, files, health and key-expiry channels (android/src/main/java/com/tailscale/ipn/App.kt:118-141); a VPN that
 * cannot start posts a notice instead of vanishing, as its StartVPNWorker.java:57-75.
 */
object Notices {
    const val VPN = "vpn"
    const val TRANSFERS = "transfers"
    const val FILES = "files"
    const val ACCOUNT = "account"
    const val HEALTH = "health"
    const val ID_ACCOUNT = 2
    const val ID_HEALTH = 3
    const val ID_EXIT = 5 // 4 is TransferService.NOTIFICATION_ID

    /** Whether the app's screen is showing: results it already shows are not repeated as notifications. */
    @Volatile var appVisible = false

    // A notification Android refuses must neither crash the app nor keep the event from the screen's listener.
    private val listener: (String) -> Unit = { line -> runCatching { onEvent(app, JSONObject(line)) } }
    private lateinit var app: Context
    private var exitUsed = "" // the exit node seen carrying traffic; "" once its loss was told

    /**
     * Starts following the core's events for the life of the process (the UI and the VPN service both call it; the
     * second call changes nothing): transfers become notifications, a revoked sign-in becomes the account notice.
     */
    fun listen(context: Context) {
        app = context.applicationContext
        channels(app)
        CoreHolder.addListener(listener)
        SavedFiles.start(app, announce = false) // what a killed process or a missing folder left in the app
    }

    internal fun onEvent(app: Context, event: JSONObject) {
        when (event.optString("type")) {
            "transfers" -> Transfers.onProgress(app, event)
            "transfer" -> Transfers.onEvent(app, event)
            "terminal.attention" -> TerminalNotices.show(app, event.getJSONArray("terminals"))
            "inbox" -> SavedFiles.start(app, announce = true)
            // The screen goes to sign-in by itself; with the VPN on or the app in the background, only this tells why.
            "session" -> if (!event.optBoolean("signedIn", true)) {
                // Its Connect cannot work signed out; a running VPN's own notification goes with the service.
                if (!VpnStatus.running) app.getSystemService(NotificationManager::class.java).cancel(VpnNotification.ID)
                if (VpnStatus.running || !appVisible) {
                    signedOut(app, event.optString("message").ifEmpty { app.getString(R.string.notice_signed_out_text) })
                }
            }
            "vpn" -> {
                val on = event.optString("state") == "on"
                if (on) clear(app)
                exitNotice(app, if (on) VpnExit.of(event) else null)
            }
        }
    }

    fun channels(context: Context) {
        fun channel(id: String, name: Int, about: Int, importance: Int) =
            NotificationChannel(id, context.getString(name), importance).apply { description = context.getString(about) }
        context.getSystemService(NotificationManager::class.java).createNotificationChannels(
            listOf(
                channel(VPN, R.string.vpn_channel, R.string.vpn_channel_about, NotificationManager.IMPORTANCE_LOW),
                channel(TRANSFERS, R.string.transfers_channel, R.string.transfers_channel_about, NotificationManager.IMPORTANCE_LOW),
                channel(FILES, R.string.files_channel, R.string.files_channel_about, NotificationManager.IMPORTANCE_DEFAULT),
                channel(ACCOUNT, R.string.account_channel, R.string.account_channel_about, NotificationManager.IMPORTANCE_HIGH),
                channel(HEALTH, R.string.health_channel, R.string.health_channel_about, NotificationManager.IMPORTANCE_HIGH),
            ),
        )
    }

    /** Signed out (never signed in, or the server revoked this device): the VPN cannot be on until the user signs in. */
    fun signedOut(context: Context, message: String) =
        post(context, ID_ACCOUNT, ACCOUNT, context.getString(R.string.notice_signed_out_title), message)

    /** Signed in while the browser is in front and Android kept the app from coming back: tapping returns to it. */
    fun signedIn(context: Context) {
        channels(context)
        val notification = NotificationCompat.Builder(context, ACCOUNT)
            .setSmallIcon(R.drawable.ic_notification)
            .setContentTitle(context.getString(R.string.notice_signed_in_title))
            .setContentText(context.getString(R.string.notice_signed_in_text))
            .setContentIntent(VpnNotification.openApp(context))
            .setAutoCancel(true)
            .setCategory(NotificationCompat.CATEGORY_STATUS)
            .build()
        context.getSystemService(NotificationManager::class.java).notify(ID_ACCOUNT, notification)
    }

    /** The VPN could not start or stopped on its own: [message] says why and what to do. */
    fun vpnFailed(context: Context, message: String) =
        post(context, ID_HEALTH, HEALTH, context.getString(R.string.notice_vpn_failed_title), message)

    /**
     * The exit node in use carries nothing any more: one notice per loss, as the menu bar app's (cli/cmd/pb/tray_feed.go
     * exitLost), and none for one found that way at the start or chosen so. It goes when the node is back or left.
     */
    private fun exitNotice(context: Context, exit: VpnExit?) {
        if (exit == null || !exit.blocked) {
            if (exit != null) exitUsed = exit.id
            context.getSystemService(NotificationManager::class.java).cancel(ID_EXIT)
            return
        }
        val news = exitUsed == exit.id
        exitUsed = ""
        if (news) post(context, ID_EXIT, HEALTH, context.getString(R.string.vpn_blocked_title), exit.why(context), stopExit = true)
    }

    fun cancelAccount(context: Context) = context.getSystemService(NotificationManager::class.java).cancel(ID_ACCOUNT)

    /** Both notices are answered once the VPN is on again. */
    fun clear(context: Context) {
        val manager = context.getSystemService(NotificationManager::class.java)
        manager.cancel(ID_ACCOUNT)
        manager.cancel(ID_HEALTH)
    }

    /**
     * Under always-on lockdown ("Block connections without VPN") Android cuts the phone's internet while the VPN is off,
     * so the notice says so and offers Android's VPN settings, where lockdown is turned off (WireGuard reads the same
     * mode, tunnel/.../GoBackend.java:194-204).
     */
    private fun post(context: Context, id: Int, channel: String, title: String, message: String, stopExit: Boolean = false) {
        channels(context)
        val lockdown = VpnStatus.lockdown && !stopExit // the VPN is on then
        val text = if (lockdown) "$message ${context.getString(R.string.notice_lockdown)}" else message
        val builder = NotificationCompat.Builder(context, channel)
            .setSmallIcon(R.drawable.ic_notification)
            .setContentTitle(title)
            .setContentText(text)
            .setStyle(NotificationCompat.BigTextStyle().bigText(text))
            .setContentIntent(VpnNotification.openApp(context))
            .setAutoCancel(true)
            .setCategory(NotificationCompat.CATEGORY_ERROR)
            .setPriority(NotificationCompat.PRIORITY_HIGH)
        if (stopExit) builder.addAction(0, context.getString(R.string.vpn_exit_stop), VpnNotification.stopExit(context))
        if (lockdown) {
            val settings = Intent(Settings.ACTION_VPN_SETTINGS).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
            builder.addAction(
                0,
                context.getString(R.string.notice_vpn_settings),
                PendingIntent.getActivity(context, id, settings, PendingIntent.FLAG_IMMUTABLE),
            )
        }
        context.getSystemService(NotificationManager::class.java).notify(id, builder.build())
    }
}
