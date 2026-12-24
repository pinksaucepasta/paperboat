package cloud.paperboat.app.core

import android.net.Uri
import android.os.Environment
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertThrows
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config
import java.io.File

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34]) // Robolectric has no SDK 36 (the target) yet
class DeviceSaveTest {
    private val context = RuntimeEnvironment.getApplication()

    @Before
    fun newStorage() = useNewStorage()

    private fun received(name: String, text: String) = File(context.filesDir, "Inbox").apply { mkdirs() }.resolve(name).apply { writeText(text) }

    @Test
    @Config(sdk = [28])
    fun aReceivedFileIsCopiedToDownloadsAndATakenNameGetsANumber() {
        val save = DeviceSave(context)
        val first = save.save(received("notes.txt", "one"))
        assertEquals("notes.txt" to "Downloads/Paperboat", first.name to first.folder)
        assertEquals("notes (2).txt", save.save(received("notes.txt", "two")).name)
        @Suppress("DEPRECATION")
        val dir = File(Environment.getExternalStoragePublicDirectory(Environment.DIRECTORY_DOWNLOADS), "Paperboat")
        assertEquals("one", File(dir, "notes.txt").readText())
        assertEquals("two", File(dir, "notes (2).txt").readText())
    }

    @Test
    @Config(sdk = [28])
    fun aFileThatLeftTheInboxSaysSoAndLeavesNothingBehind() {
        val gone = received("gone.txt", "x").apply { delete() }
        val error = assertThrows(SaveError::class.java) { DeviceSave(context).save(gone) }
        assertEquals(DeviceSave.GONE, error.message)
        @Suppress("DEPRECATION")
        val dir = File(Environment.getExternalStoragePublicDirectory(Environment.DIRECTORY_DOWNLOADS), "Paperboat")
        assertFalse(File(dir, "gone.txt").exists())
    }

    @Test
    fun aNameWithoutExtensionIsNumberedToo() {
        val dir = File(context.cacheDir, "names").apply { mkdirs() }
        File(dir, "README").writeText("")
        assertEquals("README (2)", DeviceSave.freeName(dir, "README"))
        assertEquals("a.tar.gz", DeviceSave.freeName(dir, "a.tar.gz"))
    }

    @Test
    @Config(sdk = [34])
    fun aChosenFolderIsKeptAndResetGivesItBack() {
        val tree = Uri.parse("content://com.android.externalstorage.documents/tree/primary%3APaperboat")
        val save = DeviceSave(context)
        save.choose(tree)
        assertEquals("Paperboat", DeviceSave(context).folderName())
        assertTrue(context.contentResolver.persistedUriPermissions.any { it.uri == tree })
        save.reset()
        assertNull(DeviceSave(context).folderName())
        assertTrue(context.contentResolver.persistedUriPermissions.none { it.uri == tree })
    }
}
