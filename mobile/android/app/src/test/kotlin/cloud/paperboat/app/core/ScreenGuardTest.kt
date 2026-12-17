package cloud.paperboat.app.core

import android.app.Activity
import android.view.WindowManager
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config

@RunWith(RobolectricTestRunner::class)
class ScreenGuardTest {
    private val activity = Robolectric.buildActivity(Activity::class.java).setup().get()
    private val guard = ScreenGuard(activity)
    private val secure get() = activity.window.attributes.flags and WindowManager.LayoutParams.FLAG_SECURE != 0

    @Test
    @Config(sdk = [34])
    fun oneScreenClosingKeepsAnothersProtection() {
        assertTrue(guard.set("code", "secure"))
        assertTrue(guard.set("other", "secure"))
        guard.set("code", "off")
        assertTrue(secure)
        guard.set("other", "off")
        assertFalse(secure)
    }

    @Test
    @Config(sdk = [34])
    fun recentsLeavesScreenshotsAloneOnAndroid13() {
        guard.set("terminal", "recents")
        assertFalse(secure)
    }

    @Test
    @Config(sdk = [32])
    fun recentsIsSecureBeforeAndroid13() {
        guard.set("terminal", "recents")
        assertTrue(secure)
        guard.set("terminal", "off")
        assertFalse(secure)
    }

    @Test
    @Config(sdk = [34])
    fun anUnknownLevelIsRefusedAndChangesNothing() {
        assertFalse(guard.set("x", "maybe"))
        assertEquals(false, secure)
    }
}
