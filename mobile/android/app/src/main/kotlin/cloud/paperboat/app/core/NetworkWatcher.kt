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
 * and a nudge to reconnect terminals at once. Copied from tailscale-android's NetworkChangeCallback
 * (~/ref/tailscale-android/android/src/main/java/com/tailscale/ipn/NetworkChangeCallback.kt:95-149), reduced to the
 * device's default network.
 */
object NetworkWatcher {
    @Volatile private var started = false

    @Synchronized
    fun start(context: Context) {
        if (started) return
        started = true
        val manager = context.getSystemService(ConnectivityManager::class.java)
        val request = NetworkRequest.Builder()
            .addCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET)
            .addCapability(NetworkCapabilities.NET_CAPABILITY_NOT_VPN)
            .build()
        manager.registerNetworkCallback(request, object : ConnectivityManager.NetworkCallback() {
            override fun onAvailable(network: Network) = report(manager)
            override fun onLinkPropertiesChanged(network: Network, properties: LinkProperties) = report(manager)
            override fun onLost(network: Network) = report(manager)
        })
        report(manager)
    }

    @Volatile private var lastDns = ""

    // Only the device's default network: the app is excluded from its own VPN (PaperboatVpnService
    // addDisallowedApplication), so for this process that is the real network, not ours, and a second Wi-Fi or a
    // hotspot in the background cannot hand the core its DNS servers. Link-local and loopback servers are skipped.
    private fun report(manager: ConnectivityManager) {
        val network = manager.activeNetwork
            ?.takeIf { manager.getNetworkCapabilities(it)?.hasCapability(NetworkCapabilities.NET_CAPABILITY_NOT_VPN) == true }
        val dns = network?.let { manager.getLinkProperties(it)?.dnsServers }.orEmpty()
            .filterNot { it.isLinkLocalAddress || it.isLoopbackAddress }
            .mapNotNull { it.hostAddress }
            .distinct()
            .joinToString(",")
        if (dns.isNotEmpty()) lastDns = dns // a network going away keeps the last good servers instead of none
        // Set only in Private DNS "hostname" (strict) mode, where the VPN's DNS is never asked (API 28+).
        val privateDns = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) {
            network?.let { manager.getLinkProperties(it)?.privateDnsServerName }.orEmpty()
        } else ""
        CoreHolder.current()?.networkChanged(lastDns, privateDns)
        CoreHolder.emit("""{"type":"network","online":${network != null}}""")
    }
}
