package cloud.paperboat.app.core

import org.junit.Assert.assertEquals
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder

class StoredReportsTest {
    @get:Rule val cache = TemporaryFolder()

    @Test
    fun aStoredCrashStaysOnlyWhileReportsAreAllowed() {
        val crash = cache.newFolder("sentry", "outbox").resolve("crash").apply { writeText("x") }
        val other = cache.newFile("other")
        CoreHolder.dropStoredReports(cache.root, allowed = true)
        assertEquals(true, crash.exists())
        CoreHolder.dropStoredReports(cache.root, allowed = false)
        assertEquals(listOf(false, true), listOf(crash.exists(), other.exists()))
    }
}
