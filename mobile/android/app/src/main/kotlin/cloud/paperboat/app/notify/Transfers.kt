package cloud.paperboat.app.notify

import android.app.Notification
import android.app.NotificationManager
import android.content.Context
import android.os.SystemClock
import androidx.core.app.NotificationCompat
import cloud.paperboat.app.R
import cloud.paperboat.app.vpn.VpnNotification
import org.json.JSONObject

/**
 * Files on their way (CONTRACT.md §1 Events). The core's `transfers` event (what is moving now, over every send,
 * download and background receive) alone drives [TransferService], which keeps the process in the foreground with one
 * progress notification, so a transfer survives the app going to the background (LocalSend's dataSync foreground
 * service). Each `transfer` that ends while the screen is not showing becomes a notification of its own, as
 * tailscale-android's files channel. Main thread only (CoreHolder delivers events there).
 */
object Transfers {
    /** The last `transfers` event. */
    private var now = JSONObject()
    private var shownAt = 0L

    val busy get() = now.optInt("active") > 0

    /** `transfers`: start, update or end the foreground and its progress notification. */
    fun onProgress(context: Context, event: JSONObject) {
        val changed = event.optInt("active") != now.optInt("active")
        now = event
        if (!busy) return finish(context)
        TransferService.start(context)
        show(context, force = changed)
    }

    /** `transfer`: a file that arrived, was sent, or failed while the app was away. */
    fun onEvent(context: Context, event: JSONObject) {
        val id = event.optString("transferId").ifEmpty { return }
        val state = event.optString("state")
        if (state != "done" && state != "failed" || Notices.appVisible) return
        val name = event.optString("name").ifEmpty { context.getString(R.string.transfer_a_file) }
        result(context, id, name, event.optBoolean("incoming"), state == "done", event.optString("message"))
    }

    /** The progress notification, at most once a second (Android drops faster updates) unless the set changed. */
    private fun show(context: Context, force: Boolean) {
        val now = SystemClock.elapsedRealtime()
        if (!force && now - shownAt < 1000) return
        shownAt = now
        context.getSystemService(NotificationManager::class.java).notify(TransferService.NOTIFICATION_ID, progress(context))
    }

    private fun finish(context: Context) {
        TransferService.finish()
        context.getSystemService(NotificationManager::class.java).cancel(TransferService.NOTIFICATION_ID)
    }

    /** "Sending report.pdf", "Receiving 3 files" or "Moving 3 files", with the bytes of all of them as one bar. */
    fun progress(context: Context): Notification {
        val active = now.optInt("active")
        val incoming = now.optInt("incoming")
        val name = now.optString("name")
        val title = when {
            active <= 0 -> context.getString(R.string.transfers_channel)
            active == 1 && name.isNotEmpty() ->
                context.getString(if (incoming == 1) R.string.transfer_receiving else R.string.transfer_sending, name)
            incoming == 0 -> context.getString(R.string.transfer_sending_many, active)
            incoming == active -> context.getString(R.string.transfer_receiving_many, active)
            else -> context.getString(R.string.transfer_many, active)
        }
        val size = now.optLong("size").coerceAtLeast(0L)
        val sent = now.optLong("sent").coerceIn(0L, size)
        val percent = if (size > 0) (sent * 100 / size).toInt() else 0
        return NotificationCompat.Builder(context, Notices.TRANSFERS)
            .setSmallIcon(R.drawable.ic_notification)
            .setContentTitle(title)
            .setContentText(if (size > 0) context.getString(R.string.transfer_percent, percent) else null)
            .setProgress(100, percent, size <= 0)
            .setContentIntent(VpnNotification.openApp(context))
            .setOngoing(true)
            .setOnlyAlertOnce(true)
            .setSilent(true)
            .setCategory(NotificationCompat.CATEGORY_PROGRESS)
            .build()
    }

    private fun result(context: Context, id: String, name: String, incoming: Boolean, done: Boolean, message: String) {
        val title = context.getString(
            when {
                done && incoming -> R.string.transfer_received
                done -> R.string.transfer_sent
                incoming -> R.string.transfer_receive_failed
                else -> R.string.transfer_send_failed
            },
            name,
        )
        val text = message.ifEmpty { if (done && incoming) context.getString(R.string.transfer_in_inbox) else null }
        val notification = NotificationCompat.Builder(context, Notices.FILES)
            .setSmallIcon(R.drawable.ic_notification)
            .setContentTitle(title)
            .setContentText(text)
            .setStyle(text?.let { NotificationCompat.BigTextStyle().bigText(it) })
            .setContentIntent(VpnNotification.openApp(context))
            .setAutoCancel(true)
            .setCategory(if (done) NotificationCompat.CATEGORY_STATUS else NotificationCompat.CATEGORY_ERROR)
            .build()
        context.getSystemService(NotificationManager::class.java).notify(id, RESULT_ID, notification) // tagged per transfer
    }

    /** Tests: forget every transfer. */
    internal fun reset() {
        now = JSONObject()
        shownAt = 0
        TransferService.reset()
    }

    private const val RESULT_ID = 10
}
