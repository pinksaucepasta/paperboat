package cloud.paperboat.app.core

import android.net.Uri
import android.os.Environment
import java.io.File
import java.nio.file.Files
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

/** Received folders, on Android 9's plain Downloads folder unless a test says otherwise. */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [28])
class SavedFolderTest {
    private val context = RuntimeEnvironment.getApplication()
    private val inbox = File(context.filesDir, "Inbox/one").apply { mkdirs() }
    private val save = DeviceSave(context)
    private val saved = SavedFiles(context, save)
    private val items = InboxItems(context, saved, save, inbox)

    @Suppress("DEPRECATION")
    private val downloads = File(Environment.getExternalStoragePublicDirectory(Environment.DIRECTORY_DOWNLOADS), "Paperboat")

    @Before
    fun newStorage() = useNewStorage()

    private fun received(name: String, vararg files: Pair<String, String>, at: Long = 1_700_000_000_000): File {
        val dir = File(inbox, name).apply { mkdirs() }
        for ((path, text) in files) File(dir, path).apply { parentFile!!.mkdirs() }.writeText(text)
        dir.setLastModified(at)
        return dir
    }

    private fun photos() = received("photos", "a.jpg" to "one", "2025/b.jpg" to "three", "2025/.hidden" to "h").also { File(it, "empty").mkdirs() }

    private fun rows(reply: JSONObject) = reply.getJSONArray("files").let { all -> (0 until all.length()).map(all::getJSONObject) }
    private fun names(reply: JSONObject) = rows(reply).map { it.getString("name") }
    private fun list() = rows(saved.addTo(JSONObject().put("files", JSONArray()), inbox))
    private fun paths(tree: JSONArray) = (0 until tree.length()).map { tree.getJSONObject(it).getString("path") }.toSet()

    @Test
    fun aReceivedFolderIsSavedAsAFolderAndListedOneLevelAtATime() {
        val dir = photos()
        val entry = saved.sweep().single()
        assertEquals(listOf("photos", true, 3, 3, 9L), listOf(entry.name, entry.isFolder, entry.items, entry.files, entry.size))
        assertFalse(dir.exists())
        assertEquals("three", File(downloads, "photos/2025/b.jpg").readText())
        assertTrue(File(downloads, "photos/empty").isDirectory)
        val row = list().single()
        assertEquals(entry.uri to 3, row.getString("id") to row.getInt("items"))
        assertTrue(row.getBoolean("isFolder"))
        assertEquals(listOf("2025", "empty", "a.jpg"), names(saved.folder(inbox, entry.uri)!!))
        val inside = rows(saved.folder(inbox, "${entry.uri}/2025")!!)
        assertEquals(listOf("${entry.uri}/2025/.hidden", "${entry.uri}/2025/b.jpg"), inside.map { it.getString("id") })
        assertEquals("a folder told of before it was saved is found by that name", "2025/b.jpg", saved.locate(inbox, "photos/2025/b.jpg")?.path)
        assertNull(saved.locate(inbox, "${entry.uri}/nothing"))
        assertNull("a file is no folder", saved.folder(inbox, "${entry.uri}/a.jpg"))
        assertNull("an id never leaves the Inbox", inApp(inbox, "photos/../../one"))
    }

    @Test
    fun hiddenFilesAreNormalFilesAndOnlyPaperboatsOwnNamesAreLeftAlone() {
        File(inbox, ".env").writeText("A=1")
        File(inbox, ".saved.json").writeText("{}")
        File(inbox, ".paperboat-delivery-0123456789abcdef").writeText("half")
        received(".git", "HEAD" to "ref")
        assertEquals(setOf(".env", ".git", ".saved.json"), saved.sweep().map { it.name }.toSet())
        assertEquals("A=1", File(downloads, ".env").readText())
        assertEquals("ref", File(downloads, ".git/HEAD").readText())
        assertEquals("half", File(inbox, ".paperboat-delivery-0123456789abcdef").readText())
        assertNull(inApp(inbox, ".paperboat-saved.json"))
        for (own in listOf(
            ".paperboat-ids.key",
            "..paperboat-ids.key12345",
            ".paperboat-transfer-self_0123456789abcdef.lock",
            ".self_0123456789abcdef.publish",
            ".pb-folder-0123456789abcdef",
        )) {
            File(inbox, own).writeText("own")
            assertNull(own, inApp(inbox, own))
        }
        assertEquals(listOf("HEAD"), names(saved.folder(inbox, saved.find(inbox, ".git")!!.uri)!!))
    }

    @Test
    fun aTakenFolderNameGetsANumberAtItsEnd() {
        assertEquals("v1.2 (2)", DeviceSave.freeFolderName("v1.2") { it == "v1.2" })
        photos()
        saved.sweep()
        received("photos", "c.jpg" to "c", at = 1_700_000_100_000)
        assertEquals("photos (2)", saved.sweep().single().name)
        assertEquals("c", File(downloads, "photos (2)/c.jpg").readText())
    }

    @Test
    fun deletingASavedFolderTakesOnlyWhatIsNoted() {
        photos()
        val entry = saved.sweep().single()
        File(downloads, "photos/2025/mine.txt").writeText("mine")
        val year = saved.locate(inbox, "${entry.uri}/2025")!!
        saved.delete(inbox, year.entry, year.path)
        assertFalse(File(downloads, "photos/2025/b.jpg").exists())
        assertEquals(listOf("empty", "a.jpg"), names(saved.folder(inbox, entry.uri)!!))
        assertEquals(2, list().single().getInt("items"))
        saved.delete(inbox, saved.find(inbox, entry.uri)!!)
        assertFalse(File(downloads, "photos/a.jpg").exists())
        assertFalse(File(downloads, "photos/empty").exists())
        assertEquals("mine", File(downloads, "photos/2025/mine.txt").readText())
        assertTrue(list().isEmpty())
        assertTrue("its notes go with it", inbox.list().orEmpty().none { it.startsWith(".paperboat-saved-") })
    }

    @Test
    fun aSaveThatFailsPartWayLeavesNothing() {
        val dir = received("photos", "a.jpg" to "one", "sub/b.jpg" to "two")
        val source = walk(dir)
        File(dir, "sub/b.jpg").delete()
        val error = assertThrows(SaveError::class.java) { save.saveFolder(dir, source = source) }
        assertEquals(DeviceSave.GONE, error.message)
        assertFalse(File(downloads, "photos").exists())
        assertEquals("one", File(dir, "a.jpg").readText())
    }

    @Test
    fun aSaveThatWasKilledIsUndoneAndDoneAgain() {
        val dir = photos()
        save.saveFolder(dir) // killed before the list knows of it: sweep() never came back
        File(downloads, "photos/2025/b.jpg").writeText("ha")
        assertEquals("photos", saved.sweep().single().name)
        assertEquals("three", File(downloads, "photos/2025/b.jpg").readText())
        assertEquals("nothing of the first try is left", listOf("photos"), downloads.list()!!.toList())
        saved.sweep()
        assertTrue("a finished save stays", File(downloads, "photos/a.jpg").exists())

        save.saveFolder(received("more", "a.txt" to "a", at = 1_700_000_100_000))
        File(downloads, "more/mine.txt").writeText("mine")
        assertEquals("more (2)", saved.sweep().single().name)
        assertEquals("only what the killed save made goes", listOf("mine.txt"), File(downloads, "more").list()!!.toList())
    }

    @Test
    fun aFolderWithALinkStaysInTheApp() {
        val dir = received("photos", "a.jpg" to "one")
        val secret = File(context.filesDir, "secret").apply { writeText("s") }
        Files.createSymbolicLink(File(dir, "link").toPath(), secret.toPath())
        assertTrue(saved.sweep().isEmpty())
        assertTrue(dir.isDirectory)
        assertFalse(File(downloads, "photos").exists())
    }

    @Test
    fun aSavedFolderIsSharedAsItsFilesAndSentAsAFolder() {
        photos()
        val id = saved.sweep().single().uri
        assertEquals(3, items.shared(listOf(id, "$id/a.jpg")).size)
        val local = items.local(id)
        assertEquals(listOf("photos", true), listOf(local["name"], local["folder"]))
        assertEquals(InboxItems.SCHEME, Uri.parse(local["uri"] as String).scheme)
        val sent = JSONArray(PickedFiles(context, items::tree).detach(listOf(local))).getJSONObject(0)
        assertEquals(setOf("2025", "2025/.hidden", "2025/b.jpg", "a.jpg", "empty"), paths(sent.getJSONArray("folder")))
        assertEquals(setOf(".hidden", "b.jpg"), paths(items.tree("$id/2025")))
        received("many", *Array(101) { "$it.txt" to "x" })
        val error = assertThrows(SaveError::class.java) { items.shared(listOf("many")) }
        assertTrue(error.message!!.contains("at most 100 files"))
    }

    /** The copy in the app goes once the file is saved: a viewer given its address said "No such file or directory". */
    @Test
    fun anItemJustReceivedIsOpenedAndSharedFromWhereItStays() {
        File(inbox, "note.txt").writeText("hi")
        val opened = items.file("note.txt")
        assertFalse(File(inbox, "note.txt").exists())
        assertEquals(saved.find(inbox, "note.txt")!!.uri, opened.toString())
        File(inbox, "other.txt").writeText("hi")
        val shared = items.shared(listOf("other.txt")).single()
        assertEquals(saved.find(inbox, "other.txt")!!.uri, shared.toString())
        File(inbox, "third.txt").writeText("hi")
        assertEquals(items.local("third.txt")["uri"], saved.find(inbox, "third.txt")!!.uri)
    }

    @Test
    @Config(sdk = [34]) // MediaStore: files only, folders are their paths
    fun laterAndroidsSaveAFolderThroughMediaStore() {
        val media = Robolectric.buildContentProvider(SavedFilesTest.Media::class.java).create("media").get()
        save.saveFolder(photos()) // killed before the list knows of it: the sweep undoes it first
        val first = saved.sweep().single()
        assertEquals("photos" to 3, first.name to first.files)
        assertTrue(media.rows.values.any { it.getAsString("relative_path") == "Download/Paperboat/photos/2025" })
        assertTrue("shown to other apps", media.rows.values.none { it.getAsInteger("is_pending") == 1 })
        assertEquals("a hidden name is written by path, or MediaStore renames it", "h", File(downloads, "photos/2025/.hidden").readText())
        assertTrue(media.rows.values.none { it.getAsString("_display_name") == ".hidden" })
        assertEquals(listOf("2025", "empty", "a.jpg"), names(saved.folder(inbox, first.uri)!!))
        assertTrue("the core wants each folder as an entry", "2025" in paths(items.tree(first.uri)))
        received("photos", "c.jpg" to "c", at = 1_700_000_100_000)
        assertEquals("photos (2)", saved.sweep().single().name)
        saved.delete(inbox, saved.find(inbox, first.uri)!!)
        assertEquals(1, media.rows.size)
        media.rows.clear() // deleted in the Files app
        assertTrue(list().isEmpty())
    }
}
