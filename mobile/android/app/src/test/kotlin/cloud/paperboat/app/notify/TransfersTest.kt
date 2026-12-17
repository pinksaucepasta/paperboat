package cloud.paperboat.app.notify

import android.app.Notification
import android.app.NotificationManager
import org.json.JSONObject
import org.junit.After
import org.junit.Assert.assertEquals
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
class TransfersTest {
    private val context = RuntimeEnvironment.getApplication()
    private val manager = context.getSystemService(NotificationManager::class.java)

    @After
    fun clean() {
        Transfers.reset()
        Notices.appVisible = false
    }

    private fun event(id: String, state: String, sent: Long = 0, size: Long = 100, incoming: Boolean = false, message: String? = null) =
        Transfers.onEvent(
            context,
            JSONObject().put("transferId", id).put("name", "$id.pdf").put("state", state).put("sent", sent).put("size", size)
                .put("incoming", incoming).apply { if (message != null) put("message", message) },
        )

    private fun progress() = shadowOf(manager).getNotification(TransferService.NOTIFICATION_ID)
    private fun result(id: String) = shadowOf(manager).getNotification(id, 10)
    private fun title(n: Notification) = n.extras.getCharSequence(Notification.EXTRA_TITLE).toString()
    private fun text(n: Notification) = n.extras.getCharSequence(Notification.EXTRA_TEXT)?.toString()

    @Test
    fun aTransferStartsTheForegroundServiceAndShowsItsProgress() {
        event("t1", "sending", sent = 40)
        assertEquals(TransferService::class.java.name, shadowOf(context).nextStartedService.component?.className)
        val n = progress()
        assertEquals("Sending t1.pdf", title(n))
        assertEquals("40%", text(n))
        assertEquals(Notices.TRANSFERS, n.channelId)
        assertTrue(n.flags and Notification.FLAG_ONGOING_EVENT != 0)
    }

    @Test
    fun severalTransfersShareOneBar() {
        event("t1", "sending", sent = 50, size = 100)
        event("t2", "sending", sent = 50, size = 300, incoming = true)
        assertEquals("Moving 2 files", title(progress()))
        assertEquals("25%", text(progress()))
    }

    @Test
    fun aFileReceivedInTheBackgroundIsAnnouncedAndTheProgressGoes() {
        event("t1", "sending", incoming = true)
        event("t1", "done", sent = 100, incoming = true)
        val n = result("t1")
        assertEquals("Received t1.pdf", title(n))
        assertEquals(Notices.FILES, n.channelId)
        assertNull(progress())
    }

    @Test
    fun aFailureSaysWhyAndACancelSaysNothing() {
        event("t1", "sending")
        event("t1", "failed", message = "The machine went offline. Tap Retry.")
        assertEquals("Could not send t1.pdf", title(result("t1")))
        assertEquals("The machine went offline. Tap Retry.", text(result("t1")))
        event("t2", "sending")
        event("t2", "cancelled")
        assertNull(result("t2"))
    }

    /** After Android 15's dataSync time limit a new foreground start would crash: it waits until the app is opened. */
    @Test
    @Config(sdk = [35])
    fun afterTheTimeLimitTheServiceIsNotStartedAgainUntilTheAppIsOpened() {
        val service = Robolectric.buildService(TransferService::class.java).create().get()
        service.onTimeout(1, android.content.pm.ServiceInfo.FOREGROUND_SERVICE_TYPE_DATA_SYNC)
        event("t1", "sending")
        assertNull(shadowOf(context).nextStartedService)
        assertEquals("Sending t1.pdf", title(progress())) // still shown, as an ordinary notification
        Notices.appVisible = true
        event("t1", "sending", sent = 10)
        assertEquals(TransferService::class.java.name, shadowOf(context).nextStartedService.component?.className)
    }

    @Test
    fun resultsTheScreenShowsAreNotRepeated() {
        Notices.appVisible = true
        event("t1", "sending")
        event("t1", "done", sent = 100)
        assertNull(result("t1"))
    }
}
