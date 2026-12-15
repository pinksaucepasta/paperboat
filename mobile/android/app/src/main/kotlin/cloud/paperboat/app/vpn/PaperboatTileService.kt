package cloud.paperboat.app.vpn

import android.app.PendingIntent
import android.content.Intent
import android.net.VpnService
import android.os.Build
import android.service.quicksettings.Tile
import android.service.quicksettings.TileService
import cloud.paperboat.app.R
import cloud.paperboat.app.core.CoreHolder

/**
 * The Quick Settings tile: shows the VPN and turns it on or off. As tailscale-android's QuickToggleService
 * (android/src/main/java/com/tailscale/ipn/QuickToggleService.java:36-98): the tile follows the core's events while it is
 * showing, a tap stops the VPN the way the notification and the app do, and a start that needs the app (Android's VPN
 * permission, an error to read) opens it instead (QuickToggleService.java:114-124).
 */
class PaperboatTileService : TileService() {
    private val listener: (String) -> Unit = { if (VpnStatus.onEvent(it)) refresh() }

    override fun onStartListening() {
        CoreHolder.addListener(listener)
        refresh()
    }

    override fun onStopListening() {
        CoreHolder.removeListener(listener)
    }

    @Suppress("DEPRECATION") // unlockAndRun is still the way before Android 14, as in tailscale-android
    override fun onClick() = unlockAndRun {
        when {
            VpnStatus.running -> PaperboatVpnService.stop(this)
            VpnStatus.phase == "error" || VpnService.prepare(this) != null -> openApp()
            else -> PaperboatVpnService.start(this)
        }
    }

    private fun refresh() {
        val tile = qsTile ?: return
        tile.label = getString(R.string.vpn_tile_label)
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) tile.subtitle = VpnNotification.status(this)
        tile.state = if (VpnStatus.running) Tile.STATE_ACTIVE else Tile.STATE_INACTIVE
        tile.updateTile()
    }

    @Suppress("DEPRECATION")
    private fun openApp() {
        val launch = packageManager.getLaunchIntentForPackage(packageName) ?: return
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.UPSIDE_DOWN_CAKE) {
            startActivityAndCollapse(PendingIntent.getActivity(this, 0, launch, PendingIntent.FLAG_IMMUTABLE))
        } else {
            startActivityAndCollapse(launch.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK))
        }
    }
}
