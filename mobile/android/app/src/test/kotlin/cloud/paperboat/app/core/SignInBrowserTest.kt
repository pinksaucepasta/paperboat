package cloud.paperboat.app.core

import android.app.Activity
import android.content.Intent
import android.net.Uri
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class SignInBrowserTest {
    private val page = Uri.parse("https://sign-in.example.test/device?code=ABCD")

    @Test
    fun theSignInPageOpensInACustomTabInThisAppsTask() {
        val intent = SignInBrowser.open(page, signIn = true)
        assertEquals(Intent.ACTION_VIEW, intent.action)
        assertTrue(intent.extras!!.containsKey("android.support.customtabs.extra.SESSION"))
        assertEquals(0, intent.flags and Intent.FLAG_ACTIVITY_NEW_TASK) // stays in this task, so the app can come back over it
    }

    @Test
    fun otherLinksOpenInTheBrowser() {
        assertNull(SignInBrowser.open(page, signIn = false).extras)
    }

    @Test
    fun approvalBringsTheAppBackOverThePage() {
        val activity = Robolectric.buildActivity(Activity::class.java).setup().get()
        val intent = SignInBrowser.backToApp(activity)
        assertEquals(Activity::class.java.name, intent.component?.className)
        assertTrue(intent.flags and Intent.FLAG_ACTIVITY_CLEAR_TOP != 0)
        assertTrue(intent.flags and Intent.FLAG_ACTIVITY_SINGLE_TOP != 0)
        assertFalse(intent.flags and Intent.FLAG_ACTIVITY_NEW_TASK != 0)
    }
}
