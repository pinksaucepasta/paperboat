package cloud.paperboat.app.notify

import android.app.Activity
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.net.Uri
import android.os.Bundle
import cloud.paperboat.app.core.safeToOpen

/**
 * What a file notification starts: a saved file opens in its viewer; else it tells the app to show Files, then brings the app forward and is gone. Not exported,
 * and no extra on the exported MainActivity's intent: another app must not pick the app's screen (TerminalOpenActivity
 * does the same for a terminal).
 */
class FilesOpenActivity : Activity() {
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        if (openFile()) return finish()
        request()
        packageManager.getLaunchIntentForPackage(packageName)?.let { startActivity(it.addFlags(Intent.FLAG_ACTIVITY_REORDER_TO_FRONT)) }
        finish()
    }

    /** A saved file's notification opens the file; one Android has no app for, or that is gone, shows Files. */
    private fun openFile(): Boolean {
        val file = intent.data ?: return false
        val type = intent.type.orEmpty()
        if (!safeToOpen(type)) return false
        val view = Intent(Intent.ACTION_VIEW).setDataAndType(file, type).addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
        return runCatching { startActivity(view) }.isSuccess
    }

    /** Main thread only. */
    companion object {
        /** The running app's way to show Files; null while it is not up. */
        var opener: (() -> Unit)? = null
            set(value) {
                field = value
                if (value != null && wanted) request()
            }
        private var wanted = false

        private fun request() {
            wanted = opener == null
            opener?.invoke()
        }

        fun intent(context: Context, file: Uri? = null, type: String? = null): PendingIntent = PendingIntent.getActivity(
            context, 0, Intent(context, FilesOpenActivity::class.java).setDataAndType(file, type), PendingIntent.FLAG_IMMUTABLE,
        )
    }
}
