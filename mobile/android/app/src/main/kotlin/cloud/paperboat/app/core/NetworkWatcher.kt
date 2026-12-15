package cloud.paperboat.app.core

import android.content.Context
import android.net.ConnectivityManager
import android.net.LinkProperties
import android.net.Network
import android.net.NetworkCapabilities
import android.net.NetworkRequest

/**
 * Tells the core when the phone's real (non-VPN) network changes: its DNS servers, for names outside the local domain,
 * and a nudge to reconnect terminals at once. Copied from tailscale-android's NetworkChangeCallback
 * (~/ref/tailscale-android/android/src/main/java/com/tailscale/ipn/NetworkChangeCallback.kt:95-149), reduced to the
 * default non-VPN network.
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

    private fun report(manager: ConnectivityManager) {
        val dns = manager.allNetworks
            .filter { manager.getNetworkCapabilities(it)?.let { c -> c.hasCapability(NetworkCapabilities.NET_CAPABILITY_NOT_VPN) && c.hasCapability(NetworkCapabilities.NET_CAPABILITY_VALIDATED) } == true }
            .flatMap { manager.getLinkProperties(it)?.dnsServers.orEmpty() }
            .mapNotNull { it.hostAddress?.substringBefore('%') }
            .distinct()
        val online = dns.isNotEmpty() || manager.activeNetwork != null
        CoreHolder.current()?.networkChanged(dns.joinToString(","))
        CoreHolder.emit("""{"type":"network","online":$online}""")
    }
}
