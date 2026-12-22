package cloud.paperboat.app.notify

import android.app.Activity
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.os.Bundle

/**
 * What a file notification starts: it tells the app to show Files, then brings the app forward and is gone. Not exported,
 * and no extra on the exported MainActivity's intent: another app must not pick the app's screen (TerminalOpenActivity
 * does the same for a terminal).
 */
class FilesOpenActivity : Activity() {
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        request()
        packageManager.getLaunchIntentForPackage(packageName)?.let { startActivity(it.addFlags(Intent.FLAG_ACTIVITY_REORDER_TO_FRONT)) }
        finish()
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

        fun intent(context: Context): PendingIntent =
            PendingIntent.getActivity(context, 0, Intent(context, FilesOpenActivity::class.java), PendingIntent.FLAG_IMMUTABLE)
    }
}
