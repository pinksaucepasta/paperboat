package cloud.paperboat.app.vpn

import android.app.Notification
import android.app.NotificationManager
import android.content.Intent
import android.content.pm.ServiceInfo
import android.net.VpnService
import android.os.Looper
import cloud.paperboat.app.notify.Notices
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class PaperboatVpnServiceTest {
    private val context = RuntimeEnvironment.getApplication()

    /** Tailscale's login hold (App.kt:620-635): foreground while the browser is in front, gone when sign-in ends. */
    @Test
    fun aSignInHoldsTheProcessInTheForegroundUntilItEnds() {
        val app = shadowOf(context)
        PaperboatVpnService.hold(context)
        val controller = Robolectric.buildService(PaperboatVpnService::class.java, app.nextStartedService).create()
        controller.startCommand(0, 1)
        val service = shadowOf(controller.get())
        assertEquals("Signing in to Paperboat", service.lastForegroundNotification.extras.getCharSequence(Notification.EXTRA_TITLE).toString())
        assertFalse(service.isForegroundStopped)

        PaperboatVpnService.release(context)
        controller.withIntent(app.nextStartedService).startCommand(0, 2)
        assertTrue(service.isForegroundStopped)
        assertTrue(service.isStoppedBySelf)
    }

    @Test
    fun withoutVpnConsentTheHoldIsAShortService() {
        assertEquals(ServiceInfo.FOREGROUND_SERVICE_TYPE_SYSTEM_EXEMPTED, PaperboatVpnService.holdType(consent = true))
        assertEquals(ServiceInfo.FOREGROUND_SERVICE_TYPE_SHORT_SERVICE, PaperboatVpnService.holdType(consent = false))
    }

    /** A stop for a VPN that was not on (sign-out, a second tap) leaves no "VPN is off" notification behind. */
    @Test
    fun aStopWhenTheVpnWasNotOnPostsNothing() {
        val controller = Robolectric.buildService(PaperboatVpnService::class.java, PaperboatVpnService.stopIntent(context)).create()
        controller.startCommand(0, 1)
        val manager = shadowOf(context.getSystemService(NotificationManager::class.java))
        val deadline = System.currentTimeMillis() + 2_000
        while (!shadowOf(controller.get()).isStoppedBySelf && System.currentTimeMillis() < deadline) {
            Thread.sleep(20)
            shadowOf(Looper.getMainLooper()).idle()
        }
        assertTrue(shadowOf(controller.get()).isStoppedBySelf)
        assertNull(manager.getNotification(VpnNotification.ID))
    }

    /** Always-on VPN starts the service with Android's VpnService action, here before the app ever signed in. */
    @Test
    fun anAlwaysOnStartWhileSignedOutSaysWhyInsteadOfVanishing() {
        val controller = Robolectric.buildService(PaperboatVpnService::class.java, Intent(VpnService.SERVICE_INTERFACE)).create()
        controller.startCommand(0, 1)
        val manager = shadowOf(context.getSystemService(NotificationManager::class.java))
        val deadline = System.currentTimeMillis() + 10_000
        while (manager.getNotification(Notices.ID_ACCOUNT) == null && System.currentTimeMillis() < deadline) {
            Thread.sleep(20) // bringUp runs on the service's worker
            shadowOf(Looper.getMainLooper()).idle()
        }
        val notice = manager.getNotification(Notices.ID_ACCOUNT)
        assertNotNull("no account notice", notice)
        assertEquals(Notices.ACCOUNT, notice.channelId)
        assertEquals("Paperboat is signed out", notice.extras.getCharSequence(Notification.EXTRA_TITLE).toString())
        assertTrue(shadowOf(notice.contentIntent).isActivity)
        assertTrue(shadowOf(controller.get()).isStoppedBySelf)
    }
}
