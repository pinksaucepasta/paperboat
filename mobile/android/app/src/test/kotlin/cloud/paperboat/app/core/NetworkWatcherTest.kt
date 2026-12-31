package cloud.paperboat.app.core

import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class NetworkWatcherTest {
    @Test
    fun aUiThatAttachesLaterCanBeToldTheNetwork() {
        NetworkWatcher.start(RuntimeEnvironment.getApplication())
        val until = System.currentTimeMillis() + 5_000
        while (NetworkWatcher.current == null && System.currentTimeMillis() < until) Thread.sleep(10)
        assertTrue(NetworkWatcher.current.orEmpty().startsWith("""{"type":"network","online":"""))
    }
}
