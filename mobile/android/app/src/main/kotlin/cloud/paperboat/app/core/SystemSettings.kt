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
     * Brings the app back once the sign-in page was approved in the browser, as Tailscale does when its login finishes
     * (tailscale-android MainActivity.kt login(): relaunch the activity with NEW_TASK|CLEAR_TOP, ACTION_MAIN,
     * CATEGORY_LAUNCHER). Android 10+ lets an app start an activity from the background only when it has an activity in
     * the foreground task: the sign-in page must therefore be a Custom Tab (CONTRACT.md `browser.open` `inApp`), not
     * another app's task. MainActivity is singleTop, so the running instance receives it in onNewIntent.
     */
    fun focus(activity: Activity) {
        activity.startActivity(
            Intent(activity, activity.javaClass)
                .setAction(Intent.ACTION_MAIN)
                .addCategory(Intent.CATEGORY_LAUNCHER)
                .addFlags(Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_CLEAR_TOP),
        )
    }
}
