package cloud.paperboat.app.notify

import android.app.Notification
import android.app.NotificationManager
import android.provider.Settings
import cloud.paperboat.app.vpn.VpnNotification
import cloud.paperboat.app.vpn.VpnStatus
import org.json.JSONObject
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class NoticesTest {
    private val context = RuntimeEnvironment.getApplication()
    private val manager = context.getSystemService(NotificationManager::class.java)

    @After
    fun clean() {
        VpnStatus.reset()
        VpnStatus.lockdown = false
        Notices.appVisible = false
    }

    private fun text(n: Notification) = n.extras.getCharSequence(Notification.EXTRA_TEXT).toString()
    private fun title(n: Notification) = n.extras.getCharSequence(Notification.EXTRA_TITLE).toString()

    @Test
    fun everyKindHasItsOwnChannel() {
        Notices.channels(context)
        val importance = listOf(Notices.VPN, Notices.TRANSFERS, Notices.FILES, Notices.ACCOUNT, Notices.HEALTH)
            .associateWith { manager.getNotificationChannel(it)?.importance }
        assertEquals(NotificationManager.IMPORTANCE_LOW, importance[Notices.VPN])
        assertEquals(NotificationManager.IMPORTANCE_LOW, importance[Notices.TRANSFERS])
        assertEquals(NotificationManager.IMPORTANCE_DEFAULT, importance[Notices.FILES])
        assertEquals(NotificationManager.IMPORTANCE_HIGH, importance[Notices.ACCOUNT])
        assertEquals(NotificationManager.IMPORTANCE_HIGH, importance[Notices.HEALTH])
    }

    @Test
    fun underLockdownTheNoticeSaysTheInternetIsBlockedAndOpensVpnSettings() {
        VpnStatus.lockdown = true
        Notices.signedOut(context, "Sign in to use Paperboat.")
        val n = shadowOf(manager).getNotification(Notices.ID_ACCOUNT)
        assertEquals(Notices.ACCOUNT, n.channelId)
        assertEquals("Paperboat is signed out", title(n))
        assertTrue(text(n).startsWith("Sign in to use Paperboat. Android blocks this phone's internet"))
        assertEquals("VPN settings", n.actions.single().title.toString())
        assertEquals(Settings.ACTION_VPN_SETTINGS, shadowOf(n.actions.single().actionIntent).savedIntent.action)
    }

    @Test
    fun withoutLockdownTheNoticeOnlySaysWhy() {
        Notices.vpnFailed(context, "Android did not allow the VPN.")
        val n = shadowOf(manager).getNotification(Notices.ID_HEALTH)
        assertEquals(Notices.HEALTH, n.channelId)
        assertEquals("Android did not allow the VPN.", text(n))
        assertNull(n.actions)
        assertTrue(shadowOf(n.contentIntent).isActivity)
    }

    @Test
    fun aRevokedSignInWhileTheVpnIsOnPostsTheAccountNoticeAndTheVpnComingOnClearsIt() {
        Notices.appVisible = true
        VpnStatus.phase = "on"
        Notices.onEvent(context, JSONObject("""{"type":"session","signedIn":false,"message":"An admin signed this phone out."}"""))
        assertEquals("An admin signed this phone out.", text(shadowOf(manager).getNotification(Notices.ID_ACCOUNT)))
        Notices.onEvent(context, JSONObject("""{"type":"vpn","state":"on"}"""))
        assertNull(shadowOf(manager).getNotification(Notices.ID_ACCOUNT))
    }

    /** As the menu bar app: once per loss, for a node seen working, and gone when it is back or left. */
    @Test
    fun theExitNodeInUseGoingAwayIsToldOncePerLoss() {
        fun vpn(state: String?, id: String = "m1") {
            val exit = if (state == null) "" else ""","exit":{"id":"$id","alias":"homelab","state":"$state"}"""
            Notices.onEvent(context, JSONObject("""{"type":"vpn","state":"on"$exit}"""))
        }
        fun notice(): Notification? = shadowOf(manager).getNotification(Notices.ID_EXIT)
        VpnStatus.lockdown = true // the VPN is on: nothing to say of it
        vpn("offline")
        assertNull("offline from the start", notice())
        vpn("active")
        vpn("offline")
        val n = notice()!!
        assertEquals(Notices.HEALTH, n.channelId)
        assertEquals("Internet traffic is blocked", title(n))
        assertEquals("Exit node homelab is offline.", text(n))
        assertEquals("Stop using it", n.actions.single().title.toString())
        manager.cancel(Notices.ID_EXIT) // swiped away
        vpn("offline")
        vpn("not_allowed")
        assertNull("told again for the same loss", notice())
        vpn("active")
        vpn("offline")
        assertNotNull("lost again", notice())
        vpn("active")
        assertNull("back", notice())
        vpn("offline", id = "m2")
        assertNull("another one chosen while offline", notice())
        vpn("active")
        vpn("not_allowed")
        assertNotNull(notice())
        vpn(null)
        assertNull("no exit node any more", notice())
    }

    @Test
    fun aRevokedSignInRemovesTheVpnOffNotificationWhoseConnectCannotWork() {
        manager.notify(VpnNotification.ID, VpnNotification.buildOff(context))
        Notices.onEvent(context, JSONObject("""{"type":"session","signedIn":false}"""))
        assertNull(shadowOf(manager).getNotification(VpnNotification.ID))
    }

    @Test
    fun aRevokedSignInTheScreenShowsWithTheVpnOffIsNotRepeated() {
        Notices.appVisible = true
        Notices.onEvent(context, JSONObject("""{"type":"session","signedIn":false,"message":"Signed out."}"""))
        assertNull(shadowOf(manager).getNotification(Notices.ID_ACCOUNT))
        Notices.appVisible = false
        Notices.onEvent(context, JSONObject("""{"type":"session","signedIn":false}"""))
        assertNotNull(shadowOf(manager).getNotification(Notices.ID_ACCOUNT))
    }
}
