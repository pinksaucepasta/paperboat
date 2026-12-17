package cloud.paperboat.app.notify

import android.app.Service
import android.content.Context
import android.content.Intent
import android.content.pm.ServiceInfo
import android.os.Build
import android.os.IBinder
import androidx.core.content.ContextCompat

/**
 * Keeps the process in the foreground (type dataSync) while [Transfers] has files on their way, so Android neither
 * freezes nor kills it when the app goes to the background with the VPN off; LocalSend runs its transfers the same
 * way. It holds no state: [Transfers] says when to start and stop, all on the main thread.
 */
class TransferService : Service() {
    override fun onBind(intent: Intent?): IBinder? = null

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        requested = false
        // Every startForegroundService must end in startForeground, even when the transfers ended meanwhile.
        val notification = Transfers.progress(this)
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            startForeground(NOTIFICATION_ID, notification, ServiceInfo.FOREGROUND_SERVICE_TYPE_DATA_SYNC)
        } else {
            startForeground(NOTIFICATION_ID, notification)
        }
        running = this
        if (!Transfers.busy) finish()
        return START_NOT_STICKY
    }

    /** Android 15 ends dataSync work after 6 hours a day: the transfers carry on as long as the process lives. */
    override fun onTimeout(startId: Int, fgsType: Int) = finish()

    override fun onDestroy() {
        if (running === this) running = null
        super.onDestroy()
    }

    companion object {
        const val NOTIFICATION_ID = 4
        private var running: TransferService? = null
        private var requested = false

        /**
         * Asks for the foreground once. Android 12+ refuses it to a transfer the core started while the app was in
         * the background; the progress then stays an ordinary notification.
         */
        fun start(context: Context) {
            if (running != null || requested) return
            requested = try {
                ContextCompat.startForegroundService(context, Intent(context, TransferService::class.java))
                true
            } catch (e: IllegalStateException) {
                false // ForegroundServiceStartNotAllowedException
            }
        }

        /** Tests: forget a service that never ran. */
        internal fun reset() {
            running = null
            requested = false
        }

        fun finish() {
            val service = running ?: return
            running = null
            service.stopForeground(Service.STOP_FOREGROUND_REMOVE)
            service.stopSelf()
        }
    }
}
