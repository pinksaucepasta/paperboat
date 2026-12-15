package cloud.paperboat.app.vpn

import android.app.Notification
import android.app.PendingIntent
import cloud.paperboat.app.MainActivity
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class VpnNotificationTest {
    private val context = RuntimeEnvironment.getApplication()

    @After
    fun clean() {
        VpnStatus.reset()
        VpnStatus.online = true
    }

    private fun text(n: Notification) = n.extras.getCharSequence(Notification.EXTRA_TEXT).toString()
    private fun title(n: Notification) = n.extras.getCharSequence(Notification.EXTRA_TITLE).toString()

    @Test
    fun saysTheVpnIsOnForWhichAccountAndConnected() {
        VpnStatus.phase = "on"
        VpnStatus.account = "ada@example.test"
        val n = VpnNotification.build(context)
        assertEquals("Paperboat VPN is on", title(n))
        assertEquals("ada@example.test · Connected", text(n))
        assertTrue(n.flags and Notification.FLAG_ONGOING_EVENT != 0)
    }

    @Test
    fun saysReconnectingWhileThePhoneHasNoNetwork() {
        VpnStatus.phase = "on"
        VpnStatus.account = "ada@example.test"
        VpnStatus.online = false
        assertEquals("ada@example.test · Reconnecting", text(VpnNotification.build(context)))
    }

    @Test
    fun startingIsNamedAndAnUnknownAccountIsLeftOut() {
        VpnStatus.phase = "starting"
        val n = VpnNotification.build(context)
        assertEquals("Paperboat VPN is turning on", title(n))
        assertEquals("Connecting", text(n))
    }

    @Test
    fun disconnectSendsTheSameStopTheAppUses() {
        val n = VpnNotification.build(context)
        assertEquals(1, n.actions.size)
        assertEquals("Disconnect", n.actions[0].title.toString())
        val sent = shadowOf(n.actions[0].actionIntent)
        assertTrue(sent.isService)
        assertTrue(sent.savedIntent.filterEquals(PaperboatVpnService.stopIntent(context)))
    }

    @Test
    fun tappingTheNotificationOpensTheApp() {
        val sent = shadowOf(VpnNotification.build(context).contentIntent)
        assertTrue(sent.isActivity)
        assertEquals(MainActivity::class.java.name, sent.savedIntent.component?.className)
    }

    @Test
    fun theNotificationIsNotMutable() {
        val n = VpnNotification.build(context)
        assertTrue(n.contentIntent.let { shadowOf(it).flags and PendingIntent.FLAG_IMMUTABLE != 0 })
        assertTrue(shadowOf(n.actions[0].actionIntent).flags and PendingIntent.FLAG_IMMUTABLE != 0)
    }

    @Test
    fun eventsDriveTheStatusAndOthersAreIgnored() {
        assertTrue(VpnStatus.onEvent("""{"type":"vpn","state":"on"}"""))
        assertTrue(VpnStatus.running)
        assertTrue(VpnStatus.onEvent("""{"type":"network","online":false}"""))
        assertFalse(VpnStatus.online)
        assertFalse(VpnStatus.onEvent("""{"type":"terminal","state":"attached"}"""))
        assertFalse(VpnStatus.onEvent("not json"))
        VpnStatus.onEvent("""{"type":"vpn","state":"stopping"}""")
        assertFalse(VpnStatus.running)
    }
}
