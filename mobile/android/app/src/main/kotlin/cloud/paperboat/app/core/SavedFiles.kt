package cloud.paperboat.app.core

import android.content.Context
import android.net.Uri
import android.util.AtomicFile
import cloud.paperboat.app.notify.Notices
import cloud.paperboat.app.notify.Transfers
import java.io.File
import java.io.FileOutputStream
import java.io.IOException
import java.time.Instant
import java.util.concurrent.Executors
import org.json.JSONArray
import org.json.JSONObject

/** A received file in the save folder: [uri] opens, shares and deletes it; [was] is the name it arrived under. */
internal data class SavedFile(
    val uri: String, val was: String, val name: String, val folder: String, val size: Long, val receivedAt: Long, val mime: String,
)

/**
 * Received files leave the app by themselves (tailscale-android's Taildrop writes into the chosen folder too): each is
 * copied to the save folder ([DeviceSave]), noted here and removed from the app. One that cannot be saved stays in the
 * app, and the Inbox says why with one tap to fix it. The notes are a hidden file in the account's own Inbox folder, so
 * signing out forgets the list and leaves the saved files where they are.
 */
internal class SavedFiles(private val context: Context, private val save: DeviceSave = DeviceSave(context)) {
    /** Saves everything still in the app, of every account on it; returns what was saved. One at a time, never on the main thread. */
    fun sweep(): List<SavedFile> {
        var failed: SaveError? = null
        val saved = inboxes().flatMap { inbox ->
            waiting(inbox).mapNotNull { file ->
                // The folder or the permission is missing: the other files would fail the same way.
                if (failed?.fix == FIX_FOLDER || failed?.fix == FIX_STORAGE) return@mapNotNull null
                try {
                    keep(inbox, file)
                } catch (e: SaveError) {
                    if (file.isFile) failed = e
                    null
                }
            }
        }
        problem = failed
        return saved
    }

    private fun keep(inbox: File, file: File): SavedFile? {
        // Without hard links the core claims a name with an empty file first (cli/internal/inbox publishExclusive).
        if (file.length() == 0L && System.currentTimeMillis() - file.lastModified() < CLAIM_MS) Thread.sleep(CLAIM_MS)
        val copy = save.save(file)
        synchronized(lock) {
            if (!file.isFile) { // deleted in the Inbox meanwhile
                runCatching { save.delete(Uri.parse(copy.uri)) }
                return null
            }
            try { // noted before the one in the app goes: a kill in between saves it twice, never loses it
                write(inbox, listOf(copy) + read(inbox))
            } catch (e: SaveError) {
                runCatching { save.delete(Uri.parse(copy.uri)) }
                throw e
            }
            file.delete()
        }
        return copy
    }

    /** The core's `inbox.list` answer with the saved files in it, newest first, and why others are still in the app. */
    fun addTo(reply: JSONObject, inbox: File): JSONObject = synchronized(lock) {
        val waiting = reply.getJSONArray("files").let { files -> (0 until files.length()).map(files::getJSONObject) }
        val saved = read(inbox).let { all -> all.filterNot(::gone).also { if (it.size < all.size) runCatching { write(inbox, it) } } }.map {
            JSONObject().put("id", it.uri).put("name", it.name).put("size", it.size).put("mime", it.mime).put("folder", it.folder)
                .put("receivedAt", Instant.ofEpochSecond(it.receivedAt / 1000).toString())
        }
        reply.put("files", JSONArray((waiting + saved).sortedByDescending { it.optString("receivedAt") }))
        problem?.takeIf { waiting.isNotEmpty() }?.let {
            reply.put("unsaved", JSONObject().put("count", waiting.size).put("message", it.message).put("fix", it.fix))
        }
        reply
    }

    /** The saved file [id] names, by its address or, for a file the app was told of before it was saved, by the name it arrived under. */
    fun find(inbox: File, id: String): SavedFile? = synchronized(lock) { read(inbox).firstOrNull { it.uri == id || it.was == id } }

    /** Deletes [file] from the save folder and the list. A folder that cannot be reached any more keeps its file, and the error says so. */
    fun delete(inbox: File, file: SavedFile) = synchronized(lock) {
        val deleted = runCatching { save.delete(Uri.parse(file.uri)) }.getOrDefault(false) || gone(file)
        write(inbox, read(inbox) - file)
        if (!deleted) throw SaveError("${file.name} is off this list, but Android did not let Paperboat delete it from ${file.folder}. Delete it in the Files app.")
    }

    private fun gone(file: SavedFile) = save.gone(Uri.parse(file.uri))

    private fun inboxes() = File(context.filesDir, "Inbox").listFiles(File::isDirectory).orEmpty().toList()

    private fun waiting(inbox: File) = inbox.listFiles { f -> f.isFile && !f.name.startsWith(".") }.orEmpty().sortedBy(File::lastModified)

    private fun notes(inbox: File) = AtomicFile(File(inbox, NOTES))

    private fun read(inbox: File): List<SavedFile> = runCatching {
        val all = JSONArray(notes(inbox).readFully().decodeToString())
        (0 until all.length()).map(all::getJSONObject).map {
            SavedFile(it.getString("uri"), it.getString("was"), it.getString("name"), it.getString("folder"), it.getLong("size"), it.getLong("receivedAt"), it.getString("mime"))
        }
    }.getOrDefault(emptyList())

    private fun write(inbox: File, files: List<SavedFile>) {
        val all = JSONArray(
            files.take(MOST).map {
                JSONObject().put("uri", it.uri).put("was", it.was).put("name", it.name).put("folder", it.folder)
                    .put("size", it.size).put("receivedAt", it.receivedAt).put("mime", it.mime)
            },
        )
        val notes = notes(inbox)
        var out: FileOutputStream? = null
        try {
            out = notes.startWrite()
            out.write(all.toString().encodeToByteArray())
            notes.finishWrite(out)
        } catch (e: IOException) {
            notes.failWrite(out)
            throw SaveError("This phone has no room to save files. Free some space and try again.")
        }
    }

    companion object {
        const val FIX_FOLDER = "folder"
        const val FIX_STORAGE = "storage"
        const val FIX_RETRY = "retry"
        private const val NOTES = ".saved.json"
        private const val MOST = 500 // the list shows the newest; older files are in the folder
        private const val CLAIM_MS = 1000L
        private val lock = Any()
        private val pool = Executors.newSingleThreadExecutor()

        /** Why files are still in the app: the last sweep's error. */
        @Volatile private var problem: SaveError? = null
        private var told = emptySet<File>() // the files in the app the last sweep knew of; the pool's thread only

        /**
         * Saves what is in the app, in the background, and tells the Inbox. [announce]: the files just arrived, so with
         * the app away each becomes a notification.
         */
        fun start(context: Context, announce: Boolean) {
            val app = context.applicationContext
            pool.execute {
                val before = problem?.message
                val files = SavedFiles(app)
                val saved = files.sweep()
                val now = problem
                val waiting = files.inboxes().flatMap(files::waiting).toSet()
                val arrived = (waiting - told).isNotEmpty()
                told = waiting
                if (saved.isNotEmpty() || now?.message != before) CoreHolder.emit("""{"type":"inbox"}""")
                if (!announce || Notices.appVisible) return@execute
                saved.forEach { Transfers.saved(app, it) }
                if (now != null && arrived) Transfers.unsaved(app, now.message.orEmpty())
            }
        }
    }
}
