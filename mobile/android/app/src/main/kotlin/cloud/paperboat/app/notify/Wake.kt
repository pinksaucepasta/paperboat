package cloud.paperboat.app.notify

import android.app.BroadcastOptions
import android.app.PendingIntent
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.os.Build
import android.os.Handler
import android.os.Looper
import cloud.paperboat.app.core.CoreHolder
import cloud.paperboat.app.core.NetworkWatcher
import kotlin.concurrent.thread
import org.json.JSONObject

/**
 * Files sent to this phone while the app is closed: the server sends an empty push through Google Play services
 * (server/internal/phonewake), Android starts the process, and [TransferService] keeps it until the files are here.
 * UnifiedPush's embedded distributor registers with Play services by the server's key alone, without a Firebase project,
 * so every server can do it. On a phone without Play services nothing is registered: its files come when the app is opened.
 */
object Wake {
    internal const val BROADCAST_MS = 8_000L // Android ends a broadcast after 10 seconds, with an error

    /** What a failed registration waits before the next try; after the last, the next opening of the app asks. */
    private val RETRY_MS = longArrayOf(30_000, 120_000, 600_000)
    private var failed = 0

    /** The open server's push key: "" signed out, offline, or a server that wakes no phones. Tests set it. */
    internal var key: () -> String = {
        runCatching { JSONObject(CoreHolder.current()!!.call("push.key", "{}")).optString("key") }.getOrDefault("")
    }

    /**
     * Registers the open account's server; the address arrives at [PushAddressReceiver]. [fresh] first drops what Play
     * services holds for the key, so an address the push service no longer knows is not given again: the distributor
     * answers UNREGISTERED, and [PushAddressReceiver] registers then. Call off the main thread.
     */
    fun register(context: Context, fresh: Boolean = false) {
        val key = key()
        if (key.isEmpty()) return // the next opening asks again
        val action = "org.unifiedpush.android.distributor." + if (fresh) "UNREGISTER" else "REGISTER"
        val intent = Intent(action).setPackage(context.packageName)
            .putExtra("token", key) // one address per server, and it comes back with the address
            .putExtra("vapid", key)
        // The library checks that the request is the app's own.
        if (Build.VERSION.SDK_INT >= 34) {
            context.sendBroadcast(intent, null, BroadcastOptions.makeBasic().setShareIdentityEnabled(true).toBundle())
        } else {
            context.sendBroadcast(intent.putExtra("pi", PendingIntent.getBroadcast(context, 0, Intent().setPackage(context.packageName), PendingIntent.FLAG_IMMUTABLE)))
        }
    }

    /** Play services could not register the app: try again, a few times. */
    internal fun refused(context: Context) {
        val wait = RETRY_MS.getOrNull(failed++) ?: return
        Handler(Looper.getMainLooper()).postDelayed({ thread(name = "push-register") { register(context) } }, wait)
    }

    internal fun registered() {
        failed = 0
    }

    /** Runs [work] off the main thread and keeps [broadcast] open for it, as long as Android lets a broadcast be. */
    internal fun during(broadcast: BroadcastReceiver.PendingResult?, work: () -> Unit) {
        val running = thread(name = "push") { runCatching(work) }
        thread(name = "push-broadcast") {
            running.join(BROADCAST_MS)
            broadcast?.finish()
        }
    }

    /** The push arrived: main thread, and Android lets the foreground start only from here. */
    internal fun arrived(context: Context, broadcast: BroadcastReceiver.PendingResult?) {
        Notices.listen(context)
        Transfers.checking(context, true)
        // Where Android refuses the foreground, a broadcast that is not finished still gives a few seconds.
        during(broadcast) {
            runCatching {
                CoreHolder.openSaved(context)?.let {
                    NetworkWatcher.start(context)
                    it.call("push.wake", "{}") // until what waits is on its way, which its event has told by then
                }
            }
            CoreHolder.onMain { Transfers.checking(context, false) }
        }
    }
}

/** The push itself. Only Play services may send it (its permission in the manifest). */
class PushReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        if (intent.action == "com.google.android.c2dm.intent.RECEIVE") Wake.arrived(context.applicationContext, goAsync())
    }
}

/** The address Play services gave the app, or what became of the asking, from UnifiedPush's distributor in this app. */
class PushAddressReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        val app = context.applicationContext
        when (intent.action) {
            "org.unifiedpush.android.connector.UNREGISTERED" -> Wake.during(goAsync()) { Wake.register(app) }
            "org.unifiedpush.android.connector.REGISTRATION_FAILED" -> Wake.refused(app)
            else -> {
                val address = intent.getStringExtra("endpoint") ?: return
                val key = intent.getStringExtra("token") ?: return
                Wake.registered()
                // The app may be closed: the broadcast stays open until the server has it.
                Wake.during(goAsync()) {
                    CoreHolder.openSaved(app)?.call("push.address", JSONObject().put("address", address).put("key", key).toString())
                }
            }
        }
    }
}

/** The app was updated: it registers again, so a phone whose app is not opened after that can still be woken. */
class UpdatedReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        if (intent.action != Intent.ACTION_MY_PACKAGE_REPLACED) return
        val app = context.applicationContext
        Wake.during(goAsync()) {
            CoreHolder.openSaved(app)?.let {
                NetworkWatcher.start(app)
                Wake.register(app)
            }
        }
    }
}
