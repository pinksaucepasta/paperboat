package cloud.paperboat.app.core

import android.content.ContentProvider
import android.content.ContentValues
import android.database.MatrixCursor
import android.net.Uri
import android.os.Environment
import android.os.ParcelFileDescriptor
import androidx.core.content.FileProvider
import java.io.File
import org.json.JSONArray
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertThrows
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config
import org.robolectric.shadows.ShadowEnvironment

/** Saving to Downloads through [Media]. */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class SavedFilesTest {
    private val context = RuntimeEnvironment.getApplication()
    private val inbox = File(context.filesDir, "Inbox/one").apply { mkdirs() }
    private val save = DeviceSave(context)
    private val saved = SavedFiles(context, save)

    @Suppress("DEPRECATION")
    private val downloads = File(Environment.getExternalStoragePublicDirectory(Environment.DIRECTORY_DOWNLOADS), "Paperboat")

    private lateinit var media: Media

    @Before
    fun newStorage() { media = useNewStorage() }

    private fun received(name: String, text: String, at: Long = 1_700_000_000_000) =
        File(inbox, name).apply { writeText(text); setLastModified(at) }

    /** `inbox.list` as the app sees it: the core's answer is the files in the folder. */
    private fun list(): JSONObject {
        val files = inbox.listFiles { f -> inApp(inbox, f.name) != null }.orEmpty().map { JSONObject().put("id", it.name).put("name", it.name) }
        return saved.addTo(JSONObject().put("files", JSONArray(files)), inbox)
    }

    private fun rows() = list().getJSONArray("files").let { all -> (0 until all.length()).map(all::getJSONObject) }
    private fun names() = rows().map { it.getString("name") }

    @Test
    fun receivedFilesLeaveTheAppForTheSaveFolderAndStayInTheInboxList() {
        received("before.txt", "from an earlier day")
        received("notes.txt", "one", at = 1_700_000_100_000)
        assertEquals(listOf("before.txt", "notes.txt"), saved.sweep().map { it.name })
        assertEquals("one", File(downloads, "notes.txt").readText())
        assertFalse(File(inbox, "notes.txt").exists())
        assertEquals(listOf("notes.txt", "before.txt"), names())
        assertEquals("Downloads/Paperboat", rows()[0].getString("folder"))
        assertEquals("2023-11-14T22:15:00Z", rows()[0].getString("receivedAt"))
        assertTrue("nothing is saved twice", saved.sweep().isEmpty())
    }

    @Test
    fun oneNameTwiceKeepsBothFilesAndEachRowIsItsOwn() {
        received("notes.txt", "one")
        saved.sweep()
        received("notes.txt", "two", at = 1_700_000_100_000)
        saved.sweep()
        assertEquals(listOf("notes (2).txt", "notes.txt"), names())
        val (second, first) = rows().map { it.getString("id") }
        assertEquals("a file told of before it was saved is found by that name", second, saved.find(inbox, "notes.txt")?.uri)
        saved.delete(inbox, saved.find(inbox, first)!!)
        assertEquals(listOf("two"), downloads.listFiles().orEmpty().map { it.readText() })
        assertEquals(listOf("notes (2).txt"), names())
    }

    @Test
    fun aFolderOutOfReachKeepsTheFilesInTheAppUntilOneIsChosen() {
        save.choose(Uri.parse("content://gone.example.documents/tree/card%3APhotos"))
        received("a.txt", "a")
        received("b.txt", "b")
        assertTrue(saved.sweep().isEmpty())
        val why = list().getJSONObject("unsaved")
        assertEquals("folder" to 2, why.getString("fix") to why.getInt("count"))
        assertTrue(why.getString("message").contains("Choose a folder again"))
        assertEquals("a", File(inbox, "a.txt").readText())
        save.reset()
        assertEquals(2, saved.sweep().size)
        assertFalse(list().has("unsaved"))
        assertEquals("a", File(downloads, "a.txt").readText())
    }

    @Test
    fun aFileDeletedInTheFilesAppLeavesTheList() {
        received("a.txt", "a")
        saved.sweep()
        File(downloads, "a.txt").delete()
        assertTrue(names().isEmpty())
        assertNull(saved.find(inbox, "a.txt"))
    }

    @Test
    fun aSavedFileInAFolderOutOfReachStaysListedAndItsDeleteSaysWhatIsLeft() {
        val far = SavedFile("content://gone.example.documents/tree/card%3A/document/card%3Aa.txt", "a.txt", "a.txt", "Photos", 1, 0, "text/plain")
        File(inbox, ".paperboat-saved.json").writeText(
            JSONArray().put(
                JSONObject().put("uri", far.uri).put("was", far.was).put("name", far.name).put("folder", far.folder)
                    .put("size", far.size).put("receivedAt", far.receivedAt).put("mime", far.mime),
            ).toString(),
        )
        assertEquals(listOf("a.txt"), names())
        val error = assertThrows(SaveError::class.java) { saved.delete(inbox, far) }
        assertTrue(error.message!!.contains("Delete it in the Files app"))
        assertTrue(names().isEmpty())
    }

    @Test
    fun signingOutForgetsTheListAndLeavesTheFiles() {
        received("a.txt", "a")
        saved.sweep()
        inbox.deleteRecursively() // cli/appcore/accounts.go
        inbox.mkdirs()
        assertTrue(names().isEmpty())
        assertTrue(File(downloads, "a.txt").isFile)
    }

    @Test
    fun savesThroughMediaStore() {
        received("photo.jpg", "one")
        saved.sweep()
        received("photo.jpg", "two", at = 1_700_000_100_000)
        saved.sweep()
        assertEquals(listOf("photo (2).jpg", "photo.jpg"), names())
        assertTrue("shown to other apps", media.rows.values.none { it.getAsInteger("is_pending") == 1 })
        assertEquals("Download/Paperboat", media.rows.values.first().getAsString("relative_path"))
        saved.delete(inbox, saved.find(inbox, rows()[0].getString("id"))!!)
        assertEquals(listOf("photo.jpg"), names())
        media.rows.clear() // deleted in the Files app
        assertTrue(names().isEmpty())
    }

    /** MediaStore's Downloads, as far as saving uses it. */
    class Media : ContentProvider() {
        val rows = LinkedHashMap<Long, ContentValues>()

        private var last = 0L

        override fun onCreate() = true

        /** Where a row's file lies, as on a phone. */
        private fun fileOf(row: ContentValues) =
            File(Environment.getExternalStorageDirectory(), "${row.getAsString("relative_path")}/${row.getAsString("_display_name")}")

        /** A row whose file was removed by path is gone; a pending one has none yet. */
        private fun there(row: ContentValues) = row.getAsInteger("is_pending") == 1 || fileOf(row).exists()

        override fun insert(uri: Uri, values: ContentValues?): Uri {
            val id = ++last
            val row = ContentValues(values!!)
            val dir = File(Environment.getExternalStorageDirectory(), row.getAsString("relative_path")).apply { mkdirs() }
            row.put("_display_name", DeviceSave.freeName(dir, row.getAsString("_display_name")))
            rows[id] = row
            fileOf(row).createNewFile() // takes the name
            return Uri.withAppendedPath(uri, "$id")
        }

        /** One row, or for the collection every published one; MediaStore ends a row's folder with a slash. */
        override fun query(uri: Uri, projection: Array<String>?, selection: String?, args: Array<String>?, order: String?): MatrixCursor {
            val columns = projection ?: arrayOf("_display_name")
            val found = uri.lastPathSegment!!.toLongOrNull()?.let { listOfNotNull(rows[it]?.takeIf(::there)) }
                ?: rows.values.filter { it.getAsInteger("is_pending") != 1 && there(it) }
            return MatrixCursor(columns).apply {
                for (row in found) addRow(columns.map {
                    when (it) {
                        "relative_path" -> "${row.getAsString(it)}/"
                        "_size" -> fileOf(row).length()
                        else -> row.getAsString(it)
                    }
                })
            }
        }

        override fun update(uri: Uri, values: ContentValues?, selection: String?, args: Array<String>?): Int {
            rows.getValue(uri.lastPathSegment!!.toLong()).putAll(values)
            return 1
        }

        override fun delete(uri: Uri, selection: String?, args: Array<String>?): Int {
            val row = rows.remove(uri.lastPathSegment!!.toLong()) ?: return 0
            fileOf(row).delete()
            return 1
        }

        override fun openFile(uri: Uri, mode: String): ParcelFileDescriptor =
            ParcelFileDescriptor.open(fileOf(rows.getValue(uri.lastPathSegment!!.toLong())), ParcelFileDescriptor.parseMode(mode))

        override fun getType(uri: Uri): String? = null
    }
}

/** As on a phone, Downloads is in the storage folder; every test has its own, and FileProvider keeps the first it saw. */
@Suppress("DEPRECATION")
internal fun useNewStorage(): SavedFilesTest.Media {
    ShadowEnvironment.setExternalStorageDirectory(Environment.getExternalStoragePublicDirectory(null).toPath())
    val cache = FileProvider::class.java.getDeclaredField("sCache").apply { isAccessible = true }
    (cache.get(null) as MutableMap<*, *>).clear()
    return Robolectric.buildContentProvider(SavedFilesTest.Media::class.java).create("media").get()
}
