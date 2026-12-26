package cloud.paperboat.app.core

import android.content.Context
import android.net.ConnectivityManager
import android.net.LinkProperties
import android.net.Network
import android.net.NetworkCapabilities
import android.net.NetworkRequest
import android.os.Build
import java.net.Inet6Address
import java.util.concurrent.Executors

/**
 * Tells the core when the device's real (non-VPN) network changes: its DNS servers, for names outside the local domain,
 * and its interface and handle, so the peer engines rebind to it (direct and relay paths) and terminals reconnect.
 * Copied from tailscale-android's NetworkChangeCallback
 * (~/ref/tailscale-android/android/src/main/java/com/tailscale/ipn/NetworkChangeCallback.kt:81-180): the non-VPN
 * networks are tracked from the callbacks themselves, so a handover (Wi-Fi lost before mobile data is the default)
 * never leaves the app "offline" while a network is up. Only a change is reported: callbacks that change nothing
 * (signal strength, bandwidth) and returns to the foreground on the same network leave live terminals alone.
 */
object NetworkWatcher {
    @Volatile private var manager: ConnectivityManager? = null
    private val networks = LinkedHashSet<Network>() // guarded by itself; non-VPN networks with internet, newest last

    // One thread reports, in order and off the main thread: the core waits there for the peer engines (up to ~2 s).
    private val worker = Executors.newSingleThreadExecutor { Thread(it, "paperboat-network").apply { isDaemon = true } }
    private var lastDns = "" // worker only
    private var reported: List<Any>? = null // worker only: the state the core was last given

    /** The last `network` event, for a UI that attaches after it was sent; null before the first report. */
    @Volatile
    var current: String? = null
        private set

    @Synchronized
    fun start(context: Context) {
        if (manager != null) {
            refresh() // a core opened after the first report is told now
            return
        }
        val manager = context.getSystemService(ConnectivityManager::class.java)
        this.manager = manager
        val request = NetworkRequest.Builder()
            .addCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET)
            .addCapability(NetworkCapabilities.NET_CAPABILITY_NOT_VPN)
            .build()
        manager.registerNetworkCallback(request, object : ConnectivityManager.NetworkCallback() {
            override fun onAvailable(network: Network) {
                synchronized(networks) { networks.remove(network); networks.add(network) }
                refresh()
            }
            override fun onCapabilitiesChanged(network: Network, capabilities: NetworkCapabilities) = refresh()
            override fun onLinkPropertiesChanged(network: Network, properties: LinkProperties) = refresh()
            override fun onLost(network: Network) {
                synchronized(networks) { networks.remove(network) }
                refresh()
            }
        })
        refresh()
    }

    /**
     * A core opened after an account switch, a sign-out or a server change was told nothing yet, and nothing changed
     * to tell it: it would forward DNS to no server and keep its peer engines on no network, and never know Private
     * DNS. It gets the state now, changed or not.
     */
    fun coreReopened() {
        val manager = manager ?: return
        worker.execute {
            reported = null
            report(manager)
        }
    }

    /** Reads the network again: on each callback, and when the app returns to the foreground. */
    fun refresh() {
        val manager = manager ?: return
        worker.execute { report(manager) }
    }

    // The device's default network when it is a real one: the app is excluded from its own VPN (PaperboatVpnService
    // addDisallowedApplication), so for this process that is the network its sockets use, and a second Wi-Fi or a
    // hotspot in the background cannot hand the core its DNS servers. Mid-handover there may be no default for a
    // moment; the newest validated network the callbacks still hold stands in. Loopback servers are skipped, and
    // link-local ones without their interface; the core knows interfaces by number only.
    private fun report(manager: ConnectivityManager) {
        val network = manager.activeNetwork
            ?.takeIf { manager.getNetworkCapabilities(it)?.hasCapability(NetworkCapabilities.NET_CAPABILITY_NOT_VPN) == true }
            ?: standIn(manager)
        val properties = network?.let { manager.getLinkProperties(it) }
        val dns = properties?.dnsServers.orEmpty()
            .filterNot { it.isLoopbackAddress || it.isLinkLocalAddress && ((it as? Inet6Address)?.scopeId ?: 0) == 0 }
            .mapNotNull { if (it is Inet6Address && it.scopeId != 0) "${it.hostAddress?.substringBefore('%')}%${it.scopeId}" else it.hostAddress }
            .distinct()
            .joinToString(",")
        if (dns.isNotEmpty()) lastDns = dns // a network going away keeps the last good servers instead of none
        // Set only in Private DNS "hostname" (strict) mode, where the VPN's DNS is never asked (API 28+).
        val privateDns = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) properties?.privateDnsServerName.orEmpty() else ""
        val iface = properties?.interfaceName.orEmpty()
        val handle = network?.networkHandle ?: 0L
        // The addresses are part of the state: a new address on the same network still moves the engine's sockets.
        val state = listOf(handle, iface, lastDns, privateDns, properties?.linkAddresses.orEmpty().map { it.toString() })
        if (state == reported) return
        val core = CoreHolder.current()
        core?.networkChanged(lastDns, privateDns, iface, handle)
        reported = if (core != null) state else null
        val event = """{"type":"network","online":${network != null}}"""
        current = event
        CoreHolder.emit(event)
    }

    private fun standIn(manager: ConnectivityManager): Network? {
        val held = synchronized(networks) { networks.toList() }
        return held.lastOrNull {
            manager.getNetworkCapabilities(it)?.hasCapability(NetworkCapabilities.NET_CAPABILITY_VALIDATED) == true
        } ?: held.lastOrNull()
    }
}
