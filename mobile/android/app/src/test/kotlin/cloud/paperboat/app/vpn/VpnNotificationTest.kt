package cloud.paperboat.app.vpn

import android.app.Notification
import android.app.PendingIntent
import android.content.Intent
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
import org.robolectric.shadows.ShadowVpnService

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
    fun saysTheVpnIsOnForTheWorkspaceWithoutRepeatingConnected() {
        VpnStatus.phase = "on"
        VpnStatus.workspace = "Acme Team"
        val n = VpnNotification.build(context)
        assertEquals("Paperboat VPN is on", title(n))
        assertEquals("Acme Team", text(n))
        assertTrue(n.flags and Notification.FLAG_ONGOING_EVENT != 0)
    }

    @Test
    fun saysReconnectingWhileThePhoneHasNoNetwork() {
        VpnStatus.phase = "on"
        VpnStatus.workspace = "Personal"
        VpnStatus.online = false
        assertEquals("Personal · Reconnecting", text(VpnNotification.build(context)))
    }

    @Test
    fun anExitNodeThatCarriesNothingIsNamedWithOneTapToStopUsingIt() {
        fun vpn(exit: String) = assertTrue(VpnStatus.onEvent("""{"type":"vpn","state":"on"$exit}"""))
        VpnStatus.workspace = "Personal"
        vpn(""","exit":{"id":"m1","alias":"homelab","state":"active"}""")
        assertEquals("Paperboat VPN is on", title(VpnNotification.build(context)))

        vpn(""","exit":{"id":"m1","alias":"homelab","state":"offline"}""")
        val n = VpnNotification.build(context)
        assertEquals("Internet traffic is blocked", title(n))
        assertEquals("Exit node homelab is offline.", text(n))
        assertEquals(listOf("Stop using it", "Disconnect"), n.actions.map { it.title.toString() })
        val sent = shadowOf(n.actions[0].actionIntent)
        assertTrue(sent.isService)
        assertTrue(sent.savedIntent.filterEquals(PaperboatVpnService.stopExitIntent(context)))

        vpn(""","exit":{"id":"m1","alias":"homelab","state":"not_allowed"}""")
        assertEquals("You can’t use exit node homelab any more.", text(VpnNotification.build(context)))
        VpnStatus.online = false
        assertEquals("Personal · Reconnecting", text(VpnNotification.build(context)))
        VpnStatus.online = true

        vpn(""","exit":{"id":"m1","alias":"homelab","state":"active"}""")
        assertEquals("Personal", text(VpnNotification.build(context)))
        vpn(""","exit":{"id":"m1","alias":"homelab","state":"offline"}""")
        vpn("") // none chosen any more
        assertEquals("Paperboat VPN is on", title(VpnNotification.build(context)))
        assertEquals(1, VpnNotification.build(context).actions.size)
    }

    @Test
    fun startingIsNamedAndAnUnknownWorkspaceIsLeftOut() {
        VpnStatus.phase = "starting"
        val n = VpnNotification.build(context)
        assertEquals("Paperboat VPN is turning on", title(n))
        assertEquals("Connecting", text(n))
    }

    @Test
    fun aWorkspaceSwitchChangesTheNameTheNotificationShows() {
        VpnStatus.phase = "on"
        VpnStatus.workspace = "Personal"
        assertEquals("Personal", text(VpnNotification.build(context)))
        assertTrue(VpnStatus.onEvent("""{"type":"workspace","id":"w2","name":"Acme Team"}"""))
        assertEquals("Acme Team", text(VpnNotification.build(context)))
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
    fun offSaysSoAndConnectStartsTheVpnWhenAndroidAllowsIt() {
        ShadowVpnService.setPrepareResult(null) // consent given: Robolectric's default is a consent dialog
        val n = VpnNotification.buildOff(context)
        assertEquals("Paperboat VPN is off", title(n))
        assertFalse(n.flags and Notification.FLAG_ONGOING_EVENT != 0)
        assertTrue(n.flags and Notification.FLAG_AUTO_CANCEL != 0)
        assertEquals("Connect", n.actions.single().title.toString())
        val connect = shadowOf(n.actions.single().actionIntent)
        assertTrue(connect.isForegroundService)
        assertEquals(PaperboatVpnService::class.java.name, connect.savedIntent.component?.className)
        assertEquals(null, connect.savedIntent.action)
    }

    @Test
    fun withoutVpnConsentConnectOpensTheApp() {
        ShadowVpnService.setPrepareResult(Intent("android.net.vpn.SETUP_VPN"))
        try {
            val connect = shadowOf(VpnNotification.buildOff(context).actions.single().actionIntent)
            assertTrue(connect.isActivity)
            assertEquals(MainActivity::class.java.name, connect.savedIntent.component?.className)
        } finally {
            ShadowVpnService.setPrepareResult(null)
        }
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
