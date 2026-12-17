package cloud.paperboat.app.core

import android.app.Activity
import android.content.ActivityNotFoundException
import android.content.Context
import android.content.Intent
import android.net.Uri
import android.os.PowerManager
import android.provider.Settings
import androidx.core.app.NotificationManagerCompat

/**
 * What the Permissions page reads from Android and the Android settings pages it opens (CONTRACT.md `permissions.status`,
 * `settings.open`), and `app.focus`. Prior art for the same rows: Pangolin MainActivity.kt:995-1045, ConnectBot
 * SettingsScreen.kt:378-387, Tailscale PermissionsView.kt.
 */
object SystemSettings {
    fun permissions(context: Context): Map<String, Any?> = mapOf(
        "notifications" to NotificationManagerCompat.from(context).areNotificationsEnabled(),
        "batteryUnrestricted" to context.getSystemService(PowerManager::class.java)?.isIgnoringBatteryOptimizations(context.packageName),
    )

    /** Opens [page]; a phone without that page opens Android's main settings instead. */
    fun open(activity: Activity, page: String) {
        val packageName = activity.packageName
        val intent = when (page) {
            "app" -> Intent(Settings.ACTION_APPLICATION_DETAILS_SETTINGS, Uri.fromParts("package", packageName, null))
            "notifications" -> Intent(Settings.ACTION_APP_NOTIFICATION_SETTINGS).putExtra(Settings.EXTRA_APP_PACKAGE, packageName)
            "battery" -> Intent(Settings.ACTION_IGNORE_BATTERY_OPTIMIZATION_SETTINGS)
            "vpn" -> Intent(Settings.ACTION_VPN_SETTINGS)
            else -> throw IllegalArgumentException("unknown settings page")
        }
        try {
            activity.startActivity(intent)
        } catch (_: ActivityNotFoundException) {
            activity.startActivity(Intent(Settings.ACTION_SETTINGS))
        }
    }

    /**
     * Brings the existing task to the front once the sign-in page was approved in the browser. Android 10+ may refuse an
     * activity start from the background; the sign-in has finished either way, so the app is signed in when it is opened.
     */
    fun focus(activity: Activity) {
        activity.startActivity(Intent(activity, activity.javaClass).addFlags(Intent.FLAG_ACTIVITY_REORDER_TO_FRONT))
    }
}
