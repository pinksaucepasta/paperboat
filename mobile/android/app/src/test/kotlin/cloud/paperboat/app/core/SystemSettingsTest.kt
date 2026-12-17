package cloud.paperboat.app.core

import android.app.Activity
import android.content.Intent
import android.provider.Settings
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config

class ProbeActivity : Activity()

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class SystemSettingsTest {
    private val activity = Robolectric.buildActivity(ProbeActivity::class.java).setup().get()

    private fun started(): Intent = shadowOf(activity).nextStartedActivity

    @Test
    fun focusRelaunchesTheRunningActivityAtTheFrontLikeTailscaleAfterLogin() {
        SystemSettings.focus(activity)
        val intent = started()
        assertEquals(ProbeActivity::class.java.name, intent.component?.className)
        assertEquals(Intent.ACTION_MAIN, intent.action)
        assertTrue(intent.hasCategory(Intent.CATEGORY_LAUNCHER))
        val both = Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_CLEAR_TOP
        assertEquals(both, intent.flags and both)
    }

    @Test
    fun eachPageOpensItsAndroidSettingsScreenForThisApp() {
        val expected = mapOf(
            "app" to Settings.ACTION_APPLICATION_DETAILS_SETTINGS,
            "notifications" to Settings.ACTION_APP_NOTIFICATION_SETTINGS,
            "battery" to Settings.ACTION_IGNORE_BATTERY_OPTIMIZATION_SETTINGS,
            "vpn" to Settings.ACTION_VPN_SETTINGS,
        )
        for ((page, action) in expected) {
            SystemSettings.open(activity, page)
            assertEquals(page, action, started().action)
        }
        SystemSettings.open(activity, "notifications")
        assertEquals(activity.packageName, started().getStringExtra(Settings.EXTRA_APP_PACKAGE))
    }

    @Test(expected = IllegalArgumentException::class)
    fun anUnknownPageIsRefused() = SystemSettings.open(activity, "wifi")

    @Test
    fun permissionsReportsBothStatesAsBooleans() {
        val state = SystemSettings.permissions(activity)
        assertNotNull(state["notifications"])
        assertTrue(state["batteryUnrestricted"] is Boolean)
    }
}
