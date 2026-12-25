package cloud.paperboat.app.notify

import android.app.Notification
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.net.Uri
import android.os.SystemClock
import androidx.core.app.NotificationCompat
import cloud.paperboat.app.R
import cloud.paperboat.app.core.SavedFile
import cloud.paperboat.app.core.SavedFiles
import cloud.paperboat.app.core.SignInBrowser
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

    /** Pushes that started the app and whose files are not known yet: that too needs the foreground. */
    private var checking = 0

    val busy get() = now.optInt("active") > 0

    /** Nothing moves or is about to, and what arrived is in the save folder. */
    val ended get() = checking == 0 && !busy && !SavedFiles.busy

    /** `transfers`: start, update or end the foreground and its progress notification. */
    fun onProgress(context: Context, event: JSONObject) {
        val changed = event.optInt("active") != now.optInt("active")
        now = event
        if (ended) return finish(context)
        if (!busy) return // [savesEnded] ends it
        TransferService.start(context)
        TransferService.progressed()
        show(context, force = changed)
    }

    /** [Wake] looks for files ([on]), or has: what it found is in [now] by then. */
    internal fun checking(context: Context, on: Boolean) {
        checking += if (on) 1 else -1
        if (on) TransferService.start(context) else if (ended) finish(context)
    }

    internal fun savesEnded(context: Context) {
        if (ended) finish(context)
    }

    /** `transfer`: a file that arrived, was sent, or failed while the app was away. */
    fun onEvent(context: Context, event: JSONObject) {
        val id = event.optString("transferId").ifEmpty { return }
        val state = event.optString("state")
        if (state != "done" && state != "failed" || Notices.appVisible) return
        if (state == "done" && event.optBoolean("incoming")) return // told once it is saved: [saved], [unsaved]
        val name = event.optString("name").ifEmpty { context.getString(R.string.transfer_a_file) }
        val link = event.optJSONObject("link")?.optString("url").orEmpty()
        if (link.isNotEmpty()) {
            // The browser opens it, as a tap on it in the app does; the app's list of tunnels has it too.
            val open = PendingIntent.getActivity(context, 0, SignInBrowser.open(Uri.parse(link), signIn = false), PendingIntent.FLAG_IMMUTABLE)
            return post(context, id, context.getString(R.string.transfer_link_ready, name), link, true, open)
        }
        if (event.optBoolean("share")) {
            return post(context, id, context.getString(R.string.transfer_share_failed, name), event.optString("message"), false, FilesOpenActivity.intent(context))
        }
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
            active <= 0 -> context.getString(if (checking > 0) R.string.transfer_checking else R.string.transfers_channel)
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
            .setContentIntent(FilesOpenActivity.intent(context))
            .setOngoing(true)
            .setOnlyAlertOnce(true)
            .setSilent(true)
            .setCategory(NotificationCompat.CATEGORY_PROGRESS)
            .build()
    }

    private fun result(context: Context, id: String, name: String, incoming: Boolean, done: Boolean, message: String) {
        val title = context.getString(
            when {
                done -> R.string.transfer_sent
                incoming -> R.string.transfer_receive_failed
                else -> R.string.transfer_send_failed
            },
            name,
        )
        post(context, id, title, message.ifEmpty { null }, done, FilesOpenActivity.intent(context))
    }

    /** A received file or folder is in the save folder: a tap opens a file, and shows Files for a folder. */
    internal fun saved(context: Context, file: SavedFile) {
        val name = if (!file.isFolder) file.name else context.resources.getQuantityString(R.plurals.transfer_folder, file.files, file.name, file.files)
        post(
            context, file.uri, context.getString(R.string.transfer_received, name), context.getString(R.string.transfer_saved, file.folder), true,
            if (file.isFolder) FilesOpenActivity.intent(context) else FilesOpenActivity.intent(context, Uri.parse(file.uri), file.mime),
        )
    }

    /** Received files are only in the app, and why: a tap shows the Inbox, which has the fix. */
    internal fun unsaved(context: Context, why: String) =
        post(context, "unsaved", context.getString(R.string.transfer_unsaved), why, false, FilesOpenActivity.intent(context))

    private fun post(context: Context, tag: String, title: String, text: String?, good: Boolean, tap: PendingIntent) {
        val notification = NotificationCompat.Builder(context, Notices.FILES)
            .setSmallIcon(R.drawable.ic_notification)
            .setContentTitle(title)
            .setContentText(text)
            .setStyle(text?.let { NotificationCompat.BigTextStyle().bigText(it) })
            .setContentIntent(tap)
            .setAutoCancel(true)
            .setCategory(if (good) NotificationCompat.CATEGORY_STATUS else NotificationCompat.CATEGORY_ERROR)
            .build()
        context.getSystemService(NotificationManager::class.java).notify(tag, RESULT_ID, notification) // tagged per transfer or file
    }

    /** Tests: forget every transfer. */
    internal fun reset() {
        now = JSONObject()
        checking = 0
        shownAt = 0
        TransferService.reset()
    }

    private const val RESULT_ID = 10
}
