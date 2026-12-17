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
 * Files on their way, from the core's `transfer` events (CONTRACT.md §1 Events): while any is moving, [TransferService]
 * keeps the process in the foreground with one progress notification, so a send or download survives the app going
 * to the background (LocalSend's dataSync foreground service); each result the screen is not showing becomes a
 * notification of its own, as tailscale-android's files channel. Main thread only (CoreHolder delivers events there).
 */
object Transfers {
    private class Item(val name: String, val incoming: Boolean, val sent: Long, val size: Long)

    private val active = LinkedHashMap<String, Item>()
    private var shownAt = 0L

    val busy get() = active.isNotEmpty()

    fun onEvent(context: Context, event: JSONObject) {
        val id = event.optString("transferId").ifEmpty { return }
        val name = event.optString("name").ifEmpty { context.getString(R.string.transfer_a_file) }
        val incoming = event.optBoolean("incoming")
        when (val state = event.optString("state")) {
            "preparing", "sending", "waiting" -> {
                val first = active.put(id, Item(name, incoming, event.optLong("sent"), event.optLong("size"))) == null
                TransferService.start(context)
                show(context, force = first)
            }
            "done", "failed", "cancelled" -> {
                active.remove(id)
                if (state != "cancelled" && !Notices.appVisible) result(context, id, name, incoming, state == "done", event.optString("message"))
                if (busy) show(context, force = true) else finish(context)
            }
        }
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

    /** "Sending report.pdf" or "Moving 3 files", with the bytes of all of them as one bar. */
    fun progress(context: Context): Notification {
        val items = active.values
        val one = items.singleOrNull()
        val title = when {
            items.isEmpty() -> context.getString(R.string.transfers_channel)
            one == null -> context.getString(R.string.transfer_many, items.size)
            one.incoming -> context.getString(R.string.transfer_receiving, one.name)
            else -> context.getString(R.string.transfer_sending, one.name)
        }
        val size = items.sumOf { it.size.coerceAtLeast(0L) }
        val sent = items.sumOf { it.sent.coerceIn(0L, it.size.coerceAtLeast(0L)) }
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
        active.clear()
        shownAt = 0
        TransferService.reset()
    }

    private const val RESULT_ID = 10
}
