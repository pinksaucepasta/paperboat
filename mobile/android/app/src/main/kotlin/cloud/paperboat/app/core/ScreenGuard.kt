package cloud.paperboat.app.core

import android.app.Activity
import android.os.Build
import android.view.WindowManager

/**
 * Keeps what a screen shows out of screenshots, screen recordings and the recents list while that screen is open
 * (`screen.protect`). "secure" is FLAG_SECURE, as Mullvad's SecureScreen.kt:25 and WireGuard's
 * TunnelEditorFragment.kt:324 while a key is on screen; "recents" hides only the recents thumbnail on Android 13+ and
 * leaves screenshots to the user (a terminal), FLAG_SECURE before that. Keyed, so one screen closing never lifts
 * another's protection. Main thread only.
 */
class ScreenGuard(private val activity: Activity) {
    private val levels = HashMap<String, String>()

    /** Sets [key]'s protection: "secure", "recents" or "off"; false for any other level. */
    fun set(key: String, level: String): Boolean {
        when (level) {
            "off" -> levels.remove(key)
            "secure", "recents" -> levels[key] = level
            else -> return false
        }
        val recents = "recents" in levels.values
        val secure = "secure" in levels.values || (recents && Build.VERSION.SDK_INT < Build.VERSION_CODES.TIRAMISU)
        if (secure) {
            activity.window.addFlags(WindowManager.LayoutParams.FLAG_SECURE)
        } else {
            activity.window.clearFlags(WindowManager.LayoutParams.FLAG_SECURE)
        }
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) activity.setRecentsScreenshotEnabled(!recents)
        return true
    }
}
