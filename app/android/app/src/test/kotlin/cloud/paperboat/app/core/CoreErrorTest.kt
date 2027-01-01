package cloud.paperboat.app.core

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config

// A core error and the core's answer to an unexpected Android exception (platformFailure) are one JSON shape: its
// reference reaches Dart as a field, never parsed out of the sentence.
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class CoreErrorTest {
    @Test
    fun coreJsonCarriesItsReference() {
        val reference = "support_01234567-89ab-4def-8123-456789abcdef"
        val parsed = parseCoreError("""{"code":"internal","message":"Picking a file failed. Support reference: $reference.","reference":"$reference"}""")
        assertEquals(Triple("internal", "Picking a file failed. Support reference: $reference.", reference), parsed)
    }

    @Test
    fun emptyReferenceIsNone() {
        assertEquals(Triple("refused", "Choose a file.", null), parseCoreError("""{"code":"refused","message":"Choose a file.","reference":""}"""))
    }

    @Test
    fun aPlainSentenceIsNotACoreError() {
        assertNull(parseCoreError("core not started"))
    }
}
