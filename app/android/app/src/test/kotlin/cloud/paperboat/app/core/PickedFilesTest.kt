package cloud.paperboat.app.core

import android.content.ContentProvider
import android.content.ContentValues
import android.content.Intent
import android.database.Cursor
import android.database.MatrixCursor
import android.net.Uri
import android.os.ParcelFileDescriptor
import android.provider.DocumentsContract
import android.provider.DocumentsContract.Document
import org.json.JSONArray
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertThrows
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config
import java.io.File

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34]) // Robolectric has no SDK 36 (the target) yet
class PickedFilesTest {
    private val context = RuntimeEnvironment.getApplication()
    private val picked = PickedFiles(context)
    private val root = File(context.cacheDir, "disk/photos").apply { mkdirs() }

    @Before
    fun storage() {
        Disk.root = root.parentFile!!
        Robolectric.buildContentProvider(Disk::class.java).create(AUTHORITY)
    }

    private val tree = DocumentsContract.buildTreeDocumentUri(AUTHORITY, "photos")

    private fun rows(list: JSONArray) = (0 until list.length()).map(list::getJSONObject).associateBy { it.getString("path") }

    @Test
    fun aPickedFolderIsListedWithItsEmptyFoldersAndEveryFileOpens() {
        File(root, "2025/empty").mkdirs()
        File(root, "2025/one.jpg").writeText("one")
        File(root, ".hidden").writeText("h")
        val file = picked.describe(tree)!!
        assertEquals(listOf("photos", true, -1L), listOf(file["name"], file["folder"], file["size"]))
        val sent = JSONArray(picked.detach(listOf(file))).getJSONObject(0)
        assertEquals("photos", sent.getString("name"))
        assertTrue("a folder has no descriptor", !sent.has("fd"))
        val rows = rows(sent.getJSONArray("folder"))
        assertEquals(setOf("2025", "2025/empty", "2025/one.jpg", ".hidden"), rows.keys)
        assertEquals("", rows["2025"]!!.getString("uri"))
        val one: JSONObject = rows["2025/one.jpg"]!!
        assertEquals(3L, one.getLong("size"))
        val opened = picked.open(Uri.parse(one.getString("uri")))
        assertEquals("one", ParcelFileDescriptor.AutoCloseInputStream(opened).use { it.readBytes().decodeToString() })
    }

    /** A folder's files are opened one at a time, long after a swipe out of the recent apps ended the screen that picked it. */
    @Test
    fun aPickedFolderStaysReadableWithoutTheScreenUntilTheNextStart() {
        val save = Uri.parse("content://$AUTHORITY/tree/save")
        val both = Intent.FLAG_GRANT_READ_URI_PERMISSION or Intent.FLAG_GRANT_WRITE_URI_PERMISSION
        context.contentResolver.takePersistableUriPermission(save, both)
        picked.keep(tree)
        fun kept() = context.contentResolver.persistedUriPermissions.map { it.uri }.toSet()
        assertEquals(setOf(tree, save), kept())
        PickedFiles(context).release()
        assertEquals("the save folder stays", setOf(save), kept())
    }

    @Test
    fun aFolderAndroidDoesNotOpenSaysWhatToDo() {
        Disk.closed = true
        val shared = DocumentsContract.buildDocumentUri(AUTHORITY, "photos")
        val error = assertThrows(SaveError::class.java) { picked.list(shared) }
        assertTrue(error.message!!.contains("Choose it with Send files"))
    }

    /** A documents app over a folder: ids are paths below it. */
    class Disk : ContentProvider() {
        override fun onCreate() = true.also { closed = false }
        override fun getType(uri: Uri) = if (File(root, DocumentsContract.getDocumentId(uri)).isDirectory) Document.MIME_TYPE_DIR else "image/jpeg"
        override fun query(uri: Uri, projection: Array<String>?, selection: String?, args: Array<String>?, order: String?): Cursor {
            if (closed) throw SecurityException("no access")
            val file = File(root, DocumentsContract.getDocumentId(uri))
            val found = if (uri.lastPathSegment == "children") file.listFiles()!!.toList() else listOf(file)
            return MatrixCursor(projection).apply {
                for (one in found) addRow(projection!!.map { column ->
                    when (column) {
                        Document.COLUMN_DOCUMENT_ID -> one.relativeTo(root).path
                        Document.COLUMN_DISPLAY_NAME -> one.name
                        Document.COLUMN_MIME_TYPE -> if (one.isDirectory) Document.MIME_TYPE_DIR else "image/jpeg"
                        else -> if (one.isDirectory) null else one.length()
                    }
                })
            }
        }
        override fun openFile(uri: Uri, mode: String): ParcelFileDescriptor =
            ParcelFileDescriptor.open(File(root, DocumentsContract.getDocumentId(uri)), ParcelFileDescriptor.MODE_READ_ONLY)
        override fun insert(uri: Uri, values: ContentValues?) = null
        override fun delete(uri: Uri, selection: String?, args: Array<String>?) = 0
        override fun update(uri: Uri, values: ContentValues?, selection: String?, args: Array<String>?) = 0

        companion object {
            lateinit var root: File
            var closed = false
        }
    }

    private companion object {
        const val AUTHORITY = "cloud.paperboat.test.documents"
    }
}
