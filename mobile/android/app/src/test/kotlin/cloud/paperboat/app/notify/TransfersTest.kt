package cloud.paperboat.app.notify

import android.app.Notification
import android.app.NotificationManager
import android.content.ComponentName
import android.content.Intent
import android.content.pm.ServiceInfo
import android.os.Looper
import cloud.paperboat.app.core.CoreHolder
import cloud.paperboat.app.core.SavedFile
import org.json.JSONObject
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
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
        FilesOpenActivity.opener = null
    }

    /** The core's `transfers` event (CONTRACT.md: what is moving now, over every transfer). */
    private fun moving(active: Int, incoming: Int = 0, sent: Long = 0, size: Long = 100, name: String? = null) =
        Transfers.onProgress(
            context,
            JSONObject().put("active", active).put("incoming", incoming).put("outgoing", active - incoming)
                .put("sent", sent).put("size", size).apply { if (name != null) put("name", name) },
        )

    /** One file's `transfer` event. */
    private fun ended(id: String, state: String, incoming: Boolean = false, message: String? = null) =
        Transfers.onEvent(
            context,
            JSONObject().put("transferId", id).put("name", "$id.pdf").put("state", state).put("incoming", incoming)
                .apply { if (message != null) put("message", message) },
        )

    private fun progress() = shadowOf(manager).getNotification(TransferService.NOTIFICATION_ID)
    private fun result(id: String) = shadowOf(manager).getNotification(id, 10)
    private fun title(n: Notification) = n.extras.getCharSequence(Notification.EXTRA_TITLE).toString()
    private fun text(n: Notification) = n.extras.getCharSequence(Notification.EXTRA_TEXT)?.toString()

    @Test
    fun aTransferStartsTheForegroundServiceAndShowsItsProgress() {
        moving(1, sent = 40, name = "t1.pdf")
        assertEquals(TransferService::class.java.name, shadowOf(context).nextStartedService.component?.className)
        val n = progress()
        assertEquals("Sending t1.pdf", title(n))
        assertEquals("40%", text(n))
        assertEquals(Notices.TRANSFERS, n.channelId)
        assertTrue(n.flags and Notification.FLAG_ONGOING_EVENT != 0)
    }

    @Test
    fun severalTransfersShareOneBarNamedByDirection() {
        moving(2, incoming = 2, sent = 100, size = 400)
        assertEquals("Receiving 2 files", title(progress()))
        assertEquals("25%", text(progress()))
        moving(3, incoming = 1, sent = 100, size = 400)
        assertEquals("Moving 3 files", title(progress()))
        moving(2, incoming = 0, sent = 100, size = 400)
        assertEquals("Sending 2 files", title(progress()))
    }

    @Test
    fun anUnknownSizeShowsAnIndeterminateBar() {
        moving(1, incoming = 1, size = 0, name = "big.iso")
        val n = progress()
        assertEquals("Receiving big.iso", title(n))
        assertTrue(n.extras.getBoolean(Notification.EXTRA_PROGRESS_INDETERMINATE))
    }

    /**
     * Swiped out of the recent apps: the screen and its Flutter engine are gone, and only the process is left, which the
     * foreground service holds. Nothing here has an activity, so what arrives from the core still ends in a notification.
     */
    @Test
    fun aShareGoesOnWithoutTheScreenAndItsLinkOpensFromTheNotification() {
        Notices.listen(context)
        val service = Robolectric.buildService(TransferService::class.java, Intent(context, TransferService::class.java))
        moving(1, sent = 40, name = "photos")
        service.create().startCommand(0, 1)
        service.get().onTaskRemoved(Intent())
        assertFalse("the service ends with the task", shadowOf(service.get()).isStoppedBySelf)
        val flags = context.packageManager.getServiceInfo(ComponentName(context, TransferService::class.java), 0).flags
        assertEquals("stopWithTask", 0, flags and ServiceInfo.FLAG_STOP_WITH_TASK)

        val url = "https://quiet-river-7.tunnel.example.test"
        val done = JSONObject().put("type", "transfer").put("transferId", "t1").put("name", "photos").put("state", "done")
            .put("share", true).put("link", JSONObject().put("id", "prv_01").put("url", url))
        CoreHolder.emit(done.toString())
        CoreHolder.emit(JSONObject().put("type", "transfers").put("active", 0).toString())
        shadowOf(Looper.getMainLooper()).idle()
        val n = result("t1")
        assertEquals("The link to photos is ready", title(n))
        assertEquals(url, text(n))
        val tap = shadowOf(n.contentIntent).savedIntent
        assertEquals(Intent.ACTION_VIEW, tap.action)
        assertEquals(url, tap.dataString)
        assertTrue("the service outlives the share", shadowOf(service.get()).isStoppedBySelf)
    }

    @Test
    fun aShareWithoutItsLinkSaysWhy() {
        Transfers.onEvent(
            context,
            JSONObject().put("transferId", "t1").put("name", "photos").put("state", "failed").put("share", true)
                .put("message", "The files arrived, but there is no link yet."),
        )
        assertEquals("Could not share photos", title(result("t1")))
        assertEquals("The files arrived, but there is no link yet.", text(result("t1")))
    }

    @Test
    fun nothingMovingEndsTheProgress() {
        moving(1, name = "t1.pdf")
        moving(0, size = 0)
        assertNull(progress())
    }

    @Test
    fun aFileReceivedInTheBackgroundIsAnnouncedOnceItIsSavedAndOpens() {
        ended("t1", "done", incoming = true)
        assertNull(result("t1"))
        val file = SavedFile("content://media/external/downloads/7", "a.pdf", "a (1).pdf", "Downloads/Paperboat", 3, 0, "application/pdf")
        Transfers.saved(context, file)
        val n = result(file.uri)
        assertEquals("Received a (1).pdf", title(n))
        assertEquals("Saved to Downloads/Paperboat", text(n))
        assertEquals(Notices.FILES, n.channelId)
        val tap = shadowOf(n.contentIntent).savedIntent
        assertEquals(FilesOpenActivity::class.java.name, tap.component?.className)
        Robolectric.buildActivity(FilesOpenActivity::class.java, tap).create()
        val view = shadowOf(context).nextStartedActivity
        assertEquals(Intent.ACTION_VIEW, view.action)
        assertEquals(file.uri, view.dataString)
    }

    @Test
    fun aSavedFileThatCouldRunSomethingShowsFilesInstead() {
        var shown = 0
        FilesOpenActivity.opener = { shown++ }
        val app = SavedFile("content://media/external/downloads/8", "x.apk", "x.apk", "Downloads/Paperboat", 3, 0, "application/vnd.android.package-archive")
        Transfers.saved(context, app)
        Robolectric.buildActivity(FilesOpenActivity::class.java, shadowOf(result(app.uri).contentIntent).savedIntent).create()
        assertEquals(1, shown)
    }

    @Test
    fun aFileThatCouldNotBeSavedSaysWhy() {
        Transfers.unsaved(context, "Choose a folder again.")
        assertEquals("Received files are only in Paperboat", title(result("unsaved")))
        assertEquals("Choose a folder again.", text(result("unsaved")))
    }

    @Test
    fun aTappedFileNotificationShowsFilesNowOrOnceTheAppIsUp() {
        var shown = 0
        FilesOpenActivity.opener = { shown++ }
        Robolectric.buildActivity(FilesOpenActivity::class.java).create()
        assertEquals(1, shown)
        FilesOpenActivity.opener = null
        Robolectric.buildActivity(FilesOpenActivity::class.java).create()
        FilesOpenActivity.opener = { shown++ }
        assertEquals(2, shown)
        FilesOpenActivity.opener = { shown++ } // asked for once
        assertEquals(2, shown)
    }

    @Test
    fun aFailureSaysWhyAndACancelOrProgressSaysNothing() {
        ended("t1", "failed", message = "The machine went offline. Tap Retry.")
        assertEquals("Could not send t1.pdf", title(result("t1")))
        assertEquals("The machine went offline. Tap Retry.", text(result("t1")))
        ended("t2", "cancelled")
        ended("t3", "sending")
        assertNull(result("t2"))
        assertNull(result("t3"))
    }

    @Test
    fun resultsTheScreenShowsAreNotRepeated() {
        Notices.appVisible = true
        ended("t1", "done")
        assertNull(result("t1"))
    }

    /** After Android 15's dataSync time limit a new foreground start would crash: it waits until the app is opened. */
    @Test
    @Config(sdk = [35])
    fun afterTheTimeLimitTheServiceIsNotStartedAgainUntilTheAppIsOpened() {
        val service = Robolectric.buildService(TransferService::class.java).create().get()
        service.onTimeout(1, android.content.pm.ServiceInfo.FOREGROUND_SERVICE_TYPE_DATA_SYNC)
        moving(1, name = "t1.pdf")
        assertNull(shadowOf(context).nextStartedService)
        assertEquals("Sending t1.pdf", title(progress())) // still shown, as an ordinary notification
        Notices.appVisible = true
        moving(1, sent = 10, name = "t1.pdf")
        assertEquals(TransferService::class.java.name, shadowOf(context).nextStartedService.component?.className)
    }
}
