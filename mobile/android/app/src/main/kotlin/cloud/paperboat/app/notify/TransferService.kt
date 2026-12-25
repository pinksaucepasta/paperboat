package cloud.paperboat.app.notify

import android.app.Service
import android.content.Context
import android.content.Intent
import android.content.pm.ServiceInfo
import android.os.Build
import android.os.IBinder
import android.os.PowerManager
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
        try {
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
                startForeground(NOTIFICATION_ID, notification, ServiceInfo.FOREGROUND_SERVICE_TYPE_DATA_SYNC)
            } else {
                startForeground(NOTIFICATION_ID, notification)
            }
        } catch (e: RuntimeException) { // Android 15 after the dataSync time limit, until the app is opened again
            timedOut = true
            stopSelf()
            return START_NOT_STICKY
        }
        running = this
        stayAwake()
        if (Transfers.ended) finish()
        return START_NOT_STICKY
    }

    /**
     * Android 15 ends dataSync work after 6 hours a day (a send waiting for an offline machine counts): the transfers
     * carry on as long as the process lives, with an ordinary progress notification, until the app is opened again.
     */
    override fun onTimeout(startId: Int, fgsType: Int) {
        timedOut = true
        finish()
    }

    /**
     * Keeps the processor on while bytes move and the screen is off, or an app Android just woke would sleep again before
     * its files are here. It ends by itself a minute after the last progress: a send that waits for its machine holds nothing.
     */
    internal fun stayAwake() = awake.acquire(60_000)

    private val awake by lazy {
        getSystemService(PowerManager::class.java).newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, "paperboat:transfers").apply { setReferenceCounted(false) }
    }

    override fun onDestroy() {
        if (awake.isHeld) awake.release()
        if (running === this) running = null
        super.onDestroy()
    }

    companion object {
        const val NOTIFICATION_ID = 4
        private var running: TransferService? = null
        private var requested = false
        private var timedOut = false

        /**
         * Asks for the foreground once. Android 12+ refuses it to a transfer the core started while the app was in
         * the background; the progress then stays an ordinary notification.
         */
        fun start(context: Context) {
            if (running != null || requested || (timedOut && !Notices.appVisible)) return
            timedOut = false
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
            timedOut = false
        }

        /** Bytes moved. */
        fun progressed() = running?.stayAwake()

        fun finish() {
            val service = running ?: return
            running = null
            service.stopForeground(Service.STOP_FOREGROUND_REMOVE)
            service.stopSelf()
        }
    }
}
