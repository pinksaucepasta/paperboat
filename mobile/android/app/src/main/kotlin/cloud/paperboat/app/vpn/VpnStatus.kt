package cloud.paperboat.app.vpn

import android.content.Context
import cloud.paperboat.app.R
import org.json.JSONObject

/** The chosen exit node, from the core's "vpn" event (CONTRACT.md VpnState.exit). */
data class VpnExit(val id: String, val alias: String, val state: String) {
    /** Offline or not allowed any more: the core refuses all internet traffic, never sends it directly. */
    val blocked get() = state != "active"

    fun why(context: Context): String =
        context.getString(if (state == "offline") R.string.vpn_exit_offline else R.string.vpn_exit_not_allowed, alias)

    companion object {
        fun of(event: JSONObject): VpnExit? =
            event.optJSONObject("exit")?.let { VpnExit(it.optString("id"), it.optString("alias"), it.optString("state")) }
    }
}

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

    @Volatile var exit: VpnExit? = null // the exit node all internet traffic goes through while the VPN is on

    val running get() = phase == "starting" || phase == "on"

    /** True when [line] was a "vpn", "network" or "workspace" event, so a view of this status should redraw. */
    fun onEvent(line: String): Boolean {
        val event = runCatching { JSONObject(line) }.getOrNull() ?: return false
        when (event.optString("type")) {
            "vpn" -> {
                phase = event.optString("state", "off")
                if (phase == "on") exit = VpnExit.of(event) // "starting" is the service's own event and names none
            }
            "network" -> online = event.optBoolean("online", true)
            "workspace" -> workspace = event.optString("name")
            else -> return false
        }
        return true
    }

    fun reset() {
        phase = "off"
        workspace = ""
        exit = null
    }
}
