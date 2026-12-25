package cloud.paperboat.app.notify

import android.app.BroadcastOptions
import android.app.PendingIntent
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.os.Build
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
    private const val BROADCAST_MS = 8_000L // Android ends a broadcast after 10 seconds, with an error

    /** Registers the open account's server; the address arrives at [PushAddressReceiver]. Call off the main thread. */
    fun register(context: Context) {
        val key = runCatching { JSONObject(CoreHolder.current()!!.call("push.key", "{}")).optString("key") }.getOrDefault("")
        if (key.isEmpty()) return // signed out, offline (the next opening asks again), or a server that wakes no phones
        val intent = Intent("org.unifiedpush.android.distributor.REGISTER").setPackage(context.packageName)
            .putExtra("token", key) // one address per server, and it comes back with the address
            .putExtra("vapid", key)
        // The library checks that the request is the app's own.
        if (Build.VERSION.SDK_INT >= 34) {
            context.sendBroadcast(intent, null, BroadcastOptions.makeBasic().setShareIdentityEnabled(true).toBundle())
        } else {
            context.sendBroadcast(intent.putExtra("pi", PendingIntent.getBroadcast(context, 0, Intent().setPackage(context.packageName), PendingIntent.FLAG_IMMUTABLE)))
        }
    }

    /** The push arrived: main thread, and Android lets the foreground start only from here. */
    internal fun arrived(context: Context, broadcast: BroadcastReceiver.PendingResult?) {
        Notices.listen(context)
        Transfers.checking(context, true)
        val look = thread(name = "push-wake") {
            runCatching {
                CoreHolder.openSaved(context)?.let {
                    NetworkWatcher.start(context)
                    it.call("push.wake", "{}") // until what waits is on its way, which its event has told by then
                }
            }
            CoreHolder.onMain { Transfers.checking(context, false) }
        }
        // Where Android refuses the foreground, a broadcast that is not finished still gives a few seconds.
        thread(name = "push-broadcast") {
            look.join(BROADCAST_MS)
            broadcast?.finish()
        }
    }
}

/** The push itself. Only Play services may send it (its permission in the manifest). */
class PushReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        if (intent.action == "com.google.android.c2dm.intent.RECEIVE") Wake.arrived(context.applicationContext, goAsync())
    }
}

/** The address Play services gave the app, from UnifiedPush's distributor in this app. */
class PushAddressReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        val address = intent.getStringExtra("endpoint") ?: return
        val key = intent.getStringExtra("token") ?: return
        val app = context.applicationContext
        val broadcast: PendingResult? = goAsync() // the app may be closed: until the server has it
        thread(name = "push-address") {
            runCatching { CoreHolder.openSaved(app)?.call("push.address", JSONObject().put("address", address).put("key", key).toString()) }
            broadcast?.finish()
        }
    }
}
