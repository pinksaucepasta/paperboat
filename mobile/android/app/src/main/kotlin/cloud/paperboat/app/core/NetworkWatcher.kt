package cloud.paperboat.app.core

import android.content.Context
import android.net.ConnectivityManager
import android.net.LinkProperties
import android.net.Network
import android.net.NetworkCapabilities
import android.net.NetworkRequest
import android.os.Build

/**
 * Tells the core when the device's real (non-VPN) network changes: its DNS servers, for names outside the local domain,
 * its interface and handle, so the peer engines rebind to it (direct and relay paths), and a nudge to reconnect
 * terminals at once. Copied from tailscale-android's NetworkChangeCallback
 * (~/ref/tailscale-android/android/src/main/java/com/tailscale/ipn/NetworkChangeCallback.kt:81-146): the non-VPN
 * networks are tracked from the callbacks themselves, so a handover (Wi-Fi lost before mobile data is the default)
 * never leaves the app "offline" while a network is up.
 */
object NetworkWatcher {
    @Volatile private var manager: ConnectivityManager? = null
    private val networks = LinkedHashSet<Network>() // guarded by this; non-VPN networks with internet, newest last

    @Synchronized
    fun start(context: Context) {
        if (manager != null) return
        val manager = context.getSystemService(ConnectivityManager::class.java)
        this.manager = manager
        val request = NetworkRequest.Builder()
            .addCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET)
            .addCapability(NetworkCapabilities.NET_CAPABILITY_NOT_VPN)
            .build()
        manager.registerNetworkCallback(request, object : ConnectivityManager.NetworkCallback() {
            override fun onAvailable(network: Network) = changed(manager) { networks.add(network) }
            override fun onCapabilitiesChanged(network: Network, capabilities: NetworkCapabilities) = changed(manager) {}
            override fun onLinkPropertiesChanged(network: Network, properties: LinkProperties) = changed(manager) {}
            override fun onLost(network: Network) = changed(manager) { networks.remove(network) }
        })
        report(manager)
    }

    /** Reads the network again when the app returns to the foreground: a state left from a handover is not kept. */
    fun refresh() {
        manager?.let { changed(it) {} }
    }

    @Volatile private var lastDns = ""

    @Synchronized
    private fun changed(manager: ConnectivityManager, update: () -> Unit) {
        update()
        report(manager)
    }

    // The device's default network when it is a real one: the app is excluded from its own VPN (PaperboatVpnService
    // addDisallowedApplication), so for this process that is the network its sockets use, and a second Wi-Fi or a
    // hotspot in the background cannot hand the core its DNS servers. Mid-handover there may be no default for a
    // moment; the newest network the callbacks still hold stands in. Link-local and loopback servers are skipped.
    @Synchronized
    private fun report(manager: ConnectivityManager) {
        val network = manager.activeNetwork
            ?.takeIf { manager.getNetworkCapabilities(it)?.hasCapability(NetworkCapabilities.NET_CAPABILITY_NOT_VPN) == true }
            ?: networks.lastOrNull()
        val properties = network?.let { manager.getLinkProperties(it) }
        val dns = properties?.dnsServers.orEmpty()
            .filterNot { it.isLinkLocalAddress || it.isLoopbackAddress }
            .mapNotNull { it.hostAddress }
            .distinct()
            .joinToString(",")
        if (dns.isNotEmpty()) lastDns = dns // a network going away keeps the last good servers instead of none
        // Set only in Private DNS "hostname" (strict) mode, where the VPN's DNS is never asked (API 28+).
        val privateDns = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) properties?.privateDnsServerName.orEmpty() else ""
        CoreHolder.current()?.networkChanged(lastDns, privateDns, properties?.interfaceName.orEmpty(), network?.networkHandle ?: 0L)
        CoreHolder.emit("""{"type":"network","online":${network != null}}""")
    }
}
