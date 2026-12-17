package cloud.paperboat.app.vpn

import org.json.JSONObject

/**
 * What the VPN notification and the Quick Settings tile show: the VPN phase, the current workspace and whether the phone
 * has a network. One copy for the process, fed by the core's "vpn", "network" and "workspace" events (CONTRACT.md); tailscale-android
 * keeps the same in static fields of QuickToggleService (QuickToggleService.java:15-45, set from App.kt:213).
 */
object VpnStatus {
    @Volatile var phase = "off" // off | starting | on | stopping | error, as the "vpn" event's state
    @Volatile var online = true // the phone's own (non-VPN) network, from the "network" event
    @Volatile var workspace = "" // the name the app shows for the current workspace: Personal, or the team
    @Volatile var lockdown = false // always-on with "Block connections without VPN": the phone has no internet while off

    val running get() = phase == "starting" || phase == "on"

    /** True when [line] was a "vpn", "network" or "workspace" event, so a view of this status should redraw. */
    fun onEvent(line: String): Boolean {
        val event = runCatching { JSONObject(line) }.getOrNull() ?: return false
        when (event.optString("type")) {
            "vpn" -> phase = event.optString("state", "off")
            "network" -> online = event.optBoolean("online", true)
            "workspace" -> workspace = event.optString("name")
            else -> return false
        }
        return true
    }

    fun reset() {
        phase = "off"
        workspace = ""
    }
}
