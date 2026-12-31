package cloud.paperboat.app.core

import android.content.Context
import android.net.Uri
import android.os.Handler
import android.os.Looper
import android.util.AtomicFile
import cloud.paperboat.app.notify.Notices
import cloud.paperboat.app.notify.Transfers
import java.io.File
import java.io.FileOutputStream
import java.io.IOException
import java.time.Instant
import java.util.concurrent.Executors
import java.util.concurrent.atomic.AtomicInteger
import org.json.JSONArray
import org.json.JSONObject

/**
 * A received file or folder in the save folder; [was] is the name it arrived under. A file's [uri] opens, shares and
 * deletes it. A folder's [uri] is its id in the list, never an address: what it holds is in a notes file of its own.
 * [items] counts its first level, [files] all files in it; [at] is the folder's own address where Android has one, and
 * [probe] the first files, to see whether a folder without one is still there.
 */
internal data class SavedFile(
    val uri: String, val was: String, val name: String, val folder: String, val size: Long, val receivedAt: Long, val mime: String,
    val isFolder: Boolean = false, val items: Int = 0, val files: Int = 0, val at: String = "", val probe: List<String> = emptyList(),
) {
    fun holding(children: List<SavedChild>): SavedFile {
        val held = children.filterNot { it.isFolder }
        return copy(items = level(children, "").size, files = held.size, size = held.sumOf { it.size }, probe = held.take(PROBE).map { it.uri })
    }

    private companion object {
        const val PROBE = 8
    }
}

/** An item of the list: the saved [entry] itself ([path] ''), or what lies at [path] inside that folder. */
internal class Found(val entry: SavedFile, val path: String, val children: List<SavedChild>)

/**
 * Received files leave the app by themselves (tailscale-android's Taildrop writes into the chosen folder too): each is
 * copied to the save folder ([DeviceSave]), noted here and removed from the app. One that cannot be saved stays in the
 * app, and the Inbox says why with one tap to fix it. A folder is saved as a folder, whole or not at all. The notes are
 * hidden files in the account's own Inbox folder, so signing out forgets the list and leaves the saved files where they are.
 */
internal class SavedFiles(private val context: Context, private val save: DeviceSave = DeviceSave(context)) {
    /** Saves everything still in the app, of every account on it; returns what was saved. One at a time, never on the main thread. */
    fun sweep(): List<SavedFile> {
        var failed: SaveError? = null
        leaving().deleteRecursively() // what is left of a saved folder whose removal from the app was cut short
        save.undoKilled(synchronized(lock) { inboxes().flatMap(::read) }.flatMap { it.probe + it.uri + it.at }.toSet())
        val saved = inboxes().flatMap { inbox ->
            waiting(inbox).mapNotNull { file ->
                // The folder or the permission is missing: the other files would fail the same way.
                if (failed?.fix == FIX_FOLDER || failed?.fix == FIX_STORAGE) return@mapNotNull null
                try {
                    keep(inbox, file)
                } catch (e: SaveError) {
                    if (file.exists()) failed = e
                    null
                }
            }
        }
        problem = failed
        return saved
    }

    private fun keep(inbox: File, file: File): SavedFile? = try {
        moveOut(inbox, file)
    } finally {
        save.ended()
    }

    private fun moveOut(inbox: File, file: File): SavedFile? {
        val folder = file.isDirectory
        // Without hard links the core claims a name with an empty file first (cli/internal/inbox publishExclusive).
        if (!folder && file.length() == 0L && System.currentTimeMillis() - file.lastModified() < CLAIM_MS) Thread.sleep(CLAIM_MS)
        var children = emptyList<SavedChild>()
        val copy = if (!folder) save.save(file) else {
            val taken = synchronized(lock) { read(inbox) }.filter { it.isFolder }.map { it.name.lowercase() }.toSet()
            save.saveFolder(file, taken).also { children = it.second }.first
        }
        synchronized(lock) {
            if (!file.exists()) { // deleted in the Inbox meanwhile
                remove(copy, children)
                return null
            }
            try { // noted before the one in the app goes: a kill in between saves it twice, never loses it
                if (folder) writeChildren(inbox, copy.uri, children)
                write(inbox, listOf(copy) + read(inbox))
            } catch (e: SaveError) {
                remove(copy, children)
                throw e
            }
            if (folder) discard(file) else file.delete()
        }
        return copy
    }

    private fun remove(copy: SavedFile, children: List<SavedChild>) {
        runCatching { if (copy.isFolder) save.erase(copy, children, "") else save.delete(Uri.parse(copy.uri)) }
    }

    /** Out of the Inbox in one step first: a kill while deleting must not leave half a folder to be saved again. */
    private fun discard(folder: File) {
        val away = File(leaving().apply { mkdirs() }, "${System.nanoTime()}")
        (if (folder.renameTo(away)) away else folder).deleteRecursively() // walk() found no link in it
    }

    private fun leaving() = File(context.filesDir, "InboxLeaving")

    /** The core's `inbox.list` answer with the saved files in it, newest first, and why others are still in the app. */
    fun addTo(reply: JSONObject, inbox: File): JSONObject = synchronized(lock) {
        val waiting = reply.getJSONArray("files").let { files -> (0 until files.length()).map(files::getJSONObject) }
        val saved = read(inbox).let { all -> all.filterNot(::gone).also { if (it.size < all.size) runCatching { write(inbox, it) } } }.map {
            val row = row(it.uri, it.name, it.size, it)
            if (it.isFolder) row.put("isFolder", true).put("items", it.items) else row.put("mime", it.mime)
        }
        reply.put("files", JSONArray((waiting + saved).sortedByDescending { it.optString("receivedAt") }))
        problem?.takeIf { waiting.isNotEmpty() }?.let {
            reply.put("unsaved", JSONObject().put("count", waiting.size).put("message", it.message).put("fix", it.fix))
        }
        reply
    }

    private fun row(id: String, name: String, size: Long, entry: SavedFile) = JSONObject().put("id", id).put("name", name)
        .put("size", size).put("folder", entry.folder).put("receivedAt", Instant.ofEpochSecond(entry.receivedAt / 1000).toString())

    /** The saved file [id] names, by its address or, for a file the app was told of before it was saved, by the name it arrived under. */
    fun find(inbox: File, id: String): SavedFile? = synchronized(lock) { read(inbox).firstOrNull { it.uri == id || it.was == id } }

    /** Any saved item: one of the list ([find]), or "<folder's id>/<path>" (or "<name it arrived under>/<path>") inside one. */
    fun locate(inbox: File, id: String): Found? {
        synchronized(lock) {
            find(inbox, id)?.let { return Found(it, "", if (it.isFolder) readChildren(inbox, it.uri) else emptyList()) }
            for (entry in read(inbox).filter { it.isFolder }) {
                val above = listOf("${entry.uri}/", "${entry.was}/").firstOrNull { id.startsWith(it) } ?: continue
                val path = id.removePrefix(above)
                val children = readChildren(inbox, entry.uri)
                if (path.isNotEmpty() && under(children, path).isNotEmpty()) return Found(entry, path, children)
            }
            return null
        }
    }

    /** `inbox.folder` of a saved folder: one level of it, or null when [id] is no saved folder. */
    fun folder(inbox: File, id: String): JSONObject? {
        val found = locate(inbox, id)?.takeIf { it.entry.isFolder } ?: return null
        if (found.children.any { it.path == found.path && !it.isFolder }) return null
        val above = if (found.path.isEmpty()) "" else "${found.path}/"
        val rows = level(found.children, found.path).map {
            val row = row("${found.entry.uri}/$above${it.name}", it.name, it.size, found.entry)
            if (it.isFolder) row.put("isFolder", true).put("items", it.items) else row.put("mime", it.child?.mime)
        }
        return JSONObject().put("files", JSONArray(rows))
    }

    /**
     * Deletes [file], or what lies at [path] inside that folder, from the save folder and the list. A folder that cannot
     * be reached any more keeps its files, and the error says so.
     */
    fun delete(inbox: File, file: SavedFile, path: String = "") = synchronized(lock) {
        val all = read(inbox)
        val deleted = if (!file.isFolder) {
            runCatching { save.delete(Uri.parse(file.uri)) }.getOrDefault(false) || gone(file)
        } else {
            val children = readChildren(inbox, file.uri)
            save.erase(file, children, path).also {
                if (path.isNotEmpty()) {
                    val left = children - under(children, path).toSet()
                    writeChildren(inbox, file.uri, left)
                    write(inbox, all.map { entry -> if (entry.uri == file.uri) entry.holding(left) else entry })
                }
            }
        }
        if (path.isEmpty()) write(inbox, all.filterNot { it.uri == file.uri })
        val name = if (path.isEmpty()) file.name else path.substringAfterLast('/')
        if (!deleted) throw SaveError("$name is off this list, but Android did not let Paperboat delete it from ${file.folder}. Delete it in the Files app.")
    }

    /** A folder is there while its own address is, or else one of its first files: not hundreds of questions per list. */
    private fun gone(file: SavedFile) = when {
        !file.isFolder -> save.gone(Uri.parse(file.uri))
        file.at.isNotEmpty() -> save.gone(Uri.parse(file.at))
        else -> file.probe.isNotEmpty() && file.probe.all { save.gone(Uri.parse(it)) }
    }

    private fun inboxes() = File(context.filesDir, "Inbox").listFiles(File::isDirectory).orEmpty().toList()

    private fun waiting(inbox: File) = inbox.listFiles { f -> inApp(inbox, f.name) != null }.orEmpty().sortedBy(File::lastModified)

    private fun notes(inbox: File) = AtomicFile(File(inbox, NOTES))

    private fun read(inbox: File): List<SavedFile> = runCatching {
        val all = JSONArray(notes(inbox).readFully().decodeToString())
        (0 until all.length()).map(all::getJSONObject).map {
            val probe = it.optJSONArray("probe") ?: JSONArray()
            SavedFile(
                it.getString("uri"), it.getString("was"), it.getString("name"), it.getString("folder"), it.getLong("size"),
                it.getLong("receivedAt"), it.getString("mime"), it.optBoolean("isFolder"), it.optInt("items"), it.optInt("files"),
                it.optString("at"), (0 until probe.length()).map(probe::getString),
            )
        }
    }.getOrDefault(emptyList())

    /** The first [MOST] entries, and only their folders' notes. */
    private fun write(inbox: File, files: List<SavedFile>) {
        val kept = files.take(MOST)
        val all = JSONArray(
            kept.map {
                JSONObject().put("uri", it.uri).put("was", it.was).put("name", it.name).put("folder", it.folder)
                    .put("size", it.size).put("receivedAt", it.receivedAt).put("mime", it.mime).put("isFolder", it.isFolder)
                    .put("items", it.items).put("files", it.files).put("at", it.at).put("probe", JSONArray(it.probe))
            },
        )
        store(notes(inbox), all.toString())
        val needed = kept.filter { it.isFolder }.map { childNotes(inbox, it.uri).baseFile.name }.toSet()
        // OWN: a received ".paperboat-saved-notes.txt" is not one of them.
        inbox.listFiles { f -> f.name.startsWith(CHILDREN) && OWN.matches(f.name) && f.name.removeSuffix(".new").removeSuffix(".bak") !in needed }
            ?.forEach { it.delete() }
    }

    private fun childNotes(inbox: File, id: String) = AtomicFile(File(inbox, "$CHILDREN${id.removePrefix(FOLDER_ID)}.json"))

    private fun readChildren(inbox: File, id: String): List<SavedChild> = runCatching {
        val all = JSONArray(childNotes(inbox, id).readFully().decodeToString())
        (0 until all.length()).map(all::getJSONObject).map { SavedChild(it.getString("path"), it.getString("uri"), it.getLong("size"), it.getString("mime")) }
    }.getOrDefault(emptyList())

    private fun writeChildren(inbox: File, id: String, children: List<SavedChild>) {
        val all = JSONArray(children.map { JSONObject().put("path", it.path).put("uri", it.uri).put("size", it.size).put("mime", it.mime) })
        store(childNotes(inbox, id), all.toString())
    }

    private fun store(notes: AtomicFile, text: String) {
        var out: FileOutputStream? = null
        try {
            out = notes.startWrite()
            out.write(text.encodeToByteArray())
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
        /** A saved folder's id: the core's ids are names and relative paths in the Inbox, none of which starts with a slash. */
        const val FOLDER_ID = "/saved/"
        // The core knows these names as Paperboat's own, so nothing received is taken for them.
        private const val NOTES = ".paperboat-saved.json"
        private const val CHILDREN = ".paperboat-saved-" // a saved folder's notes: .paperboat-saved-<16 hex>.json
        private const val MOST = 500 // the list shows the newest; older files are in the folder
        private const val CLAIM_MS = 1000L
        private val lock = Any()
        private val pool = Executors.newSingleThreadExecutor()

        /** Why files are still in the app: the last sweep's error. */
        @Volatile private var problem: SaveError? = null
        private var told = emptySet<File>() // the files in the app the last sweep knew of; the pool's thread only

        private val saving = AtomicInteger()

        /** Received files are being copied to the save folder: the app must stay alive until they are there. */
        val busy get() = saving.get() > 0

        /**
         * Saves what is in the app, in the background, and tells the Inbox. [announce]: the files just arrived, so with
         * the app away each becomes a notification.
         */
        fun start(context: Context, announce: Boolean) {
            val app = context.applicationContext
            saving.incrementAndGet()
            pool.execute {
                try {
                    sweepAll(app, announce)
                } finally {
                    saving.decrementAndGet()
                    Handler(Looper.getMainLooper()).post { Transfers.savesEnded(app) }
                }
            }
        }

        /** Returns once what is in the app is saved, or could not be. Never on the main thread. */
        fun settle(context: Context) {
            val app = context.applicationContext
            pool.submit { sweepAll(app, announce = false) }.get()
        }

        private fun sweepAll(app: Context, announce: Boolean) {
            val before = problem?.message
            val files = SavedFiles(app)
            val saved = files.sweep()
            val now = problem
            val waiting = files.inboxes().flatMap(files::waiting).toSet()
            val arrived = (waiting - told).isNotEmpty()
            told = waiting
            if (saved.isNotEmpty() || now?.message != before) CoreHolder.emit("""{"type":"inbox"}""")
            if (!announce || Notices.appVisible) return
            saved.forEach { Transfers.saved(app, it) }
            if (now != null && arrived) Transfers.unsaved(app, now.message.orEmpty())
        }
    }
}
