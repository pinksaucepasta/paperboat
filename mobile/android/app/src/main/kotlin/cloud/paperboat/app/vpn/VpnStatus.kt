package cloud.paperboat.app.vpn

import org.json.JSONObject

/**
 * What the VPN notification and the Quick Settings tile show: the VPN phase, the signed-in account and whether the phone
 * has a network. One copy for the process, fed by the core's "vpn" and "network" events (CONTRACT.md); tailscale-android
 * keeps the same in static fields of QuickToggleService (QuickToggleService.java:15-45, set from App.kt:213).
 */
object VpnStatus {
    @Volatile var phase = "off" // off | starting | on | stopping | error, as the "vpn" event's state
    @Volatile var online = true // the phone's own (non-VPN) network, from the "network" event
    @Volatile var account = ""

    val running get() = phase == "starting" || phase == "on"

    /** True when [line] was a "vpn" or "network" event, so a view of this status should redraw. */
    fun onEvent(line: String): Boolean {
        val event = runCatching { JSONObject(line) }.getOrNull() ?: return false
        when (event.optString("type")) {
            "vpn" -> phase = event.optString("state", "off")
            "network" -> online = event.optBoolean("online", true)
            else -> return false
        }
        return true
    }

    fun reset() {
        phase = "off"
        account = ""
    }
}
