package cloud.paperboat.app.notify

import android.app.NotificationManager
import android.content.Intent
import android.content.pm.PackageManager
import android.os.Looper
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.json.JSONObject
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class WakeTest {
    private val context = RuntimeEnvironment.getApplication()
    private val manager = context.getSystemService(NotificationManager::class.java)

    @After
    fun clean() = Transfers.reset()

    @Test
    fun aPushHoldsTheForegroundUntilTheFilesAreHere() {
        Transfers.checking(context, true)
        Transfers.checking(context, true) // a second push while the first still looks
        assertEquals(TransferService::class.java.name, shadowOf(context).nextStartedService.component?.className)
        val service = Robolectric.buildService(TransferService::class.java).create().startCommand(0, 1)
        assertFalse("ended before it looked for files", shadowOf(service.get()).isStoppedBySelf)

        Transfers.checking(context, false)
        assertFalse("ended while the second push looked", shadowOf(service.get()).isStoppedBySelf)

        Transfers.onProgress(context, JSONObject().put("active", 1).put("incoming", 1).put("size", 10))
        Transfers.checking(context, false)
        assertFalse("ended with a file on its way", shadowOf(service.get()).isStoppedBySelf)

        Transfers.onProgress(context, JSONObject().put("active", 0))
        assertTrue(shadowOf(service.get()).isStoppedBySelf)
        assertNull(shadowOf(manager).getNotification(TransferService.NOTIFICATION_ID))
    }

    @Test
    fun aPushThatFindsNothingEndsByItself() {
        val service = Robolectric.buildService(TransferService::class.java)
        Transfers.checking(context, true)
        service.create().startCommand(0, 1)
        Transfers.checking(context, false)
        shadowOf(Looper.getMainLooper()).idle()
        assertTrue(shadowOf(service.get()).isStoppedBySelf)
    }

    private fun asked() = shadowOf(context).broadcastIntents.mapNotNull { it.action?.substringAfter(".distributor.", "") }.filter { it.isNotEmpty() }

    /** A fresh registration drops Play services' copy first and registers when the distributor says it did. */
    @Test
    fun anAddressTheServerLostIsAskedForAnew() {
        val kept = Wake.key
        Wake.key = { "server-key" }
        try {
            Wake.register(context, fresh = true)
            assertEquals(listOf("UNREGISTER"), asked())
            PushAddressReceiver().onReceive(context, Intent("org.unifiedpush.android.connector.UNREGISTERED").putExtra("token", "server-key"))
            val deadline = System.currentTimeMillis() + 5_000
            while (asked().size < 2 && System.currentTimeMillis() < deadline) Thread.sleep(20)
            assertEquals(listOf("UNREGISTER", "REGISTER"), asked())
        } finally {
            Wake.key = kept
        }
    }

    /** A phone whose app is not opened after an update is still told to register. */
    @Test
    fun anUpdateOfTheAppIsHeard() {
        val heard = context.packageManager.queryBroadcastReceivers(Intent(Intent.ACTION_MY_PACKAGE_REPLACED).setPackage(context.packageName), 0)
        assertTrue(heard.any { it.activityInfo.name == UpdatedReceiver::class.java.name })
    }

    /** Anyone could start the app otherwise. */
    @Test
    fun onlyPlayServicesMaySendThePush() {
        val receivers = context.packageManager.getPackageInfo(context.packageName, PackageManager.GET_RECEIVERS).receivers!!
        assertEquals("com.google.android.c2dm.permission.SEND", receivers.single { it.name == PushReceiver::class.java.name }.permission)
        assertFalse(receivers.single { it.name == PushAddressReceiver::class.java.name }.exported)
    }
}
