package cloud.paperboat.app.terminal

import android.Manifest
import android.app.Notification
import android.app.NotificationManager
import cloud.paperboat.app.notify.Notices
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class TerminalNoticesTest {
  private val context = RuntimeEnvironment.getApplication()
  private val manager = context.getSystemService(NotificationManager::class.java)

  @Before
  fun allow() = shadowOf(context).grantPermissions(Manifest.permission.POST_NOTIFICATIONS)

  private fun tell(vararg terminals: String) =
    Notices.onEvent(context, JSONObject("""{"type":"terminal.attention","terminals":[${terminals.joinToString()}]}"""))

  private fun terminal(state: String, since: Int, words: String = "") =
    """{"id":"t1","since":$since,"machineId":"m1","machine":"nas","name":"api","workspace":"acme","state":"$state"$words}"""

  private fun shown(): Notification? = shadowOf(manager).getNotification("attention:t1", 0)
  private fun Notification.says(key: String) = extras.getCharSequence(key).toString()

  @Test
  fun aTerminalThatNeedsThePersonIsToldOnceAndGoesWhenItWasSeen() {
    tell(terminal("needs_you", 1, ""","program":"Claude","message":"Run the tests?""""))
    val n = shown()!!
    assertEquals("Claude needs you", n.says(Notification.EXTRA_TITLE))
    assertEquals("api · nas", n.says(Notification.EXTRA_TEXT))
    assertEquals("api · nas\nRun the tests?", n.says(Notification.EXTRA_BIG_TEXT))
    val opens = shadowOf(n.contentIntent).savedIntent
    assertEquals(listOf("m1", "t1"), listOf("machineId", "id").map(opens::getStringExtra))

    manager.cancel("attention:t1", 0) // swiped away
    tell(terminal("needs_you", 1))
    assertNull("told again for the same", shown())
    // Its machine did not answer: the notice is general.
    tell(terminal("done", 2))
    assertEquals("A terminal is done", shown()!!.says(Notification.EXTRA_TITLE))
    tell()
    assertNull("seen elsewhere", shown())
  }

  @Test
  fun aTapWhileTheAppIsNotUpWaitsForIt() {
    tell(terminal("needs_you", 1))
    Robolectric.buildActivity(AttentionOpenActivity::class.java, shadowOf(shown()!!.contentIntent).savedIntent).create()
    val opened = mutableListOf<Map<String, String>>()
    AttentionOpenActivity.opener = { opened += it }
    AttentionOpenActivity.opener = null
    AttentionOpenActivity.opener = { opened += it }
    AttentionOpenActivity.opener = null
    assertEquals(listOf(mapOf("machineId" to "m1", "id" to "t1", "name" to "api", "workspace" to "acme")), opened)
  }
}
