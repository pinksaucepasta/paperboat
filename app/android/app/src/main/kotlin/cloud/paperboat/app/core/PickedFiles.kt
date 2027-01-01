package cloud.paperboat.app.core

import android.content.Context
import android.content.Intent
import android.net.Uri
import android.os.ParcelFileDescriptor
import android.provider.DocumentsContract
import android.provider.DocumentsContract.Document
import org.json.JSONArray
import org.json.JSONObject
import java.io.File

/**
 * Files and folders a person picked here or shared from another app, for the core to send. A folder is a tree of the
 * Storage Access Framework: it is listed whole, and the core opens its files one at a time (Platform.OpenFile). A folder
 * of the Inbox has no tree of its own: [received] lists it by the id in its [InboxItems.SCHEME] address.
 */
internal class PickedFiles(private val context: Context, private val received: (String) -> JSONArray = { JSONArray() }) {
    private val resolver get() = context.contentResolver

    /** The LocalFile of the bridge, or null for something that is gone. */
    fun describe(uri: Uri): Map<String, Any?>? = runCatching {
        val address = if (isTree(uri)) DocumentsContract.buildDocumentUriUsingTree(uri, DocumentsContract.getTreeDocumentId(uri)) else uri
        // The display name and size columns are named alike for documents and for any other provider (OpenableColumns).
        resolver.query(address, arrayOf(Document.COLUMN_DISPLAY_NAME, Document.COLUMN_SIZE), null, null, null)?.use { c ->
            if (!c.moveToFirst()) return null
            val name = c.getString(0)?.takeIf { it.isNotBlank() } ?: (uri.lastPathSegment?.substringAfterLast('/') ?: "file")
            val folder = isFolder(uri)
            val size = if (folder || c.isNull(1)) -1L else c.getLong(1)
            mapOf("uri" to uri.toString(), "name" to name, "size" to size, "folder" to folder)
        }
    }.getOrNull()

    /**
     * The right to read a picked folder otherwise ends with the screen that picked it, and a send opens the folder's
     * files one at a time: swiping the app away would stop it. (A file is open from the start.) [release] ends it.
     */
    fun keep(uri: Uri) {
        if (isTree(uri)) runCatching { resolver.takePersistableUriPermission(uri, Intent.FLAG_GRANT_READ_URI_PERMISSION) }
    }

    /** Gives back every [keep] of an earlier process, whose sends ended with it; the save folder can be written to and stays. */
    fun release() = resolver.persistedUriPermissions.filter { !it.isWritePermission }.forEach {
        runCatching { resolver.releasePersistableUriPermission(it.uri, Intent.FLAG_GRANT_READ_URI_PERMISSION) }
    }

    /** The picker's answer, which names a tree and no document in it. */
    private fun isTree(uri: Uri) = DocumentsContract.isTreeUri(uri) && !DocumentsContract.isDocumentUri(context, uri)

    private fun isFolder(uri: Uri) = isTree(uri) || resolver.getType(uri) == Document.MIME_TYPE_DIR

    /** What SendFiles takes: a file with its open descriptor, which Go owns from here and closes, a folder with its list. */
    fun detach(files: List<*>): String {
        val out = JSONArray()
        val opened = mutableListOf<Pair<JSONObject, ParcelFileDescriptor>>()
        try {
            for (entry in files) {
                val file = entry as Map<*, *>
                val uri = Uri.parse(file["uri"] as String)
                val sent = JSONObject().put("name", File(file["name"] as String).name.ifBlank { "file" })
                if (file["folder"] == true) sent.put("folder", list(uri))
                else open(uri).let { opened += sent to it; sent.put("size", it.statSize) }
                out.put(sent)
            }
        } catch (e: Exception) {
            opened.forEach { (_, pfd) -> runCatching { pfd.close() } }
            throw e
        }
        // Detached only once every file opened.
        opened.forEach { (sent, pfd) -> sent.put("fd", pfd.detachFd()) }
        return out.toString()
    }

    /** Every file and folder in [folder]: {path, uri ("" for a folder), size}. */
    fun list(folder: Uri): JSONArray {
        if (folder.scheme == InboxItems.SCHEME) return received(folder.schemeSpecificPart)
        val out = JSONArray()
        val root = if (isTree(folder)) DocumentsContract.getTreeDocumentId(folder) else DocumentsContract.getDocumentId(folder)
        val open = ArrayDeque(listOf(root to ""))
        while (open.isNotEmpty()) {
            val (id, above) = open.removeFirst()
            children(folder, id) { child, name, type, size ->
                // A cloud app may show a name with a slash in it, which would be a folder of its own.
                val path = above + name.replace('/', '_')
                if (out.length() >= MAX_ENTRIES) throw SaveError("This folder holds more than 100,000 files and folders. Send part of it, or a zip of it.")
                if (type == Document.MIME_TYPE_DIR) {
                    out.put(JSONObject().put("path", path).put("uri", "").put("size", 0))
                    open += child to "$path/"
                } else {
                    val uri = document(folder, child)
                    out.put(JSONObject().put("path", path).put("uri", uri.toString()).put("size", size ?: open(uri).use { it.statSize }))
                }
            }
        }
        return out
    }

    private fun document(folder: Uri, id: String): Uri =
        if (DocumentsContract.isTreeUri(folder)) DocumentsContract.buildDocumentUriUsingTree(folder, id)
        else DocumentsContract.buildDocumentUri(folder.authority, id)

    private fun children(folder: Uri, id: String, each: (id: String, name: String, type: String?, size: Long?) -> Unit) {
        val address = if (DocumentsContract.isTreeUri(folder)) DocumentsContract.buildChildDocumentsUriUsingTree(folder, id)
        else DocumentsContract.buildChildDocumentsUri(folder.authority, id)
        val columns = arrayOf(Document.COLUMN_DOCUMENT_ID, Document.COLUMN_DISPLAY_NAME, Document.COLUMN_MIME_TYPE, Document.COLUMN_SIZE)
        // A folder another app shared usually comes without the right to look into it.
        val cursor = runCatching { resolver.query(address, columns, null, null, null) }.getOrNull()
            ?: throw SaveError("Android does not let Paperboat read this folder. Choose it with Send files in Paperboat.")
        cursor.use { c ->
            if (c.extras?.getBoolean(DocumentsContract.EXTRA_LOADING) == true) throw SaveError("This folder is still loading in its app. Open it there, then send it again.")
            while (c.moveToNext()) each(c.getString(0), c.getString(1), c.getString(2), if (c.isNull(3)) null else c.getLong(3))
        }
    }

    /** Opens a file so that Go can seek in it: a stream without a size (some cloud apps) is copied to the cache first. */
    fun open(uri: Uri): ParcelFileDescriptor {
        val pfd = resolver.openFileDescriptor(uri, "r") ?: throw IllegalStateException(CorePlugin.ERROR_FILE_OPEN)
        if (pfd.statSize >= 0) return pfd
        pfd.close()
        return copyToCache(uri)
    }

    /** At most [MAX_COPY] bytes. */
    private fun copyToCache(uri: Uri): ParcelFileDescriptor {
        val dir = File(context.cacheDir, "send").apply { mkdirs() }
        val copy = File.createTempFile("send", null, dir)
        try {
            val input = resolver.openInputStream(uri) ?: throw IllegalStateException(CorePlugin.ERROR_FILE_OPEN)
            input.use { source ->
                copy.outputStream().use { sink ->
                    val buffer = ByteArray(64 * 1024)
                    var total = 0L
                    while (true) {
                        val n = source.read(buffer)
                        if (n < 0) break
                        total += n
                        if (total > MAX_COPY) throw IllegalStateException(CorePlugin.ERROR_FILE_TOO_BIG)
                        sink.write(buffer, 0, n)
                    }
                }
            }
            return ParcelFileDescriptor.open(copy, ParcelFileDescriptor.MODE_READ_ONLY) // the fd keeps the bytes
        } finally {
            copy.delete()
        }
    }

    private companion object {
        const val MAX_COPY = 2L shl 30
        const val MAX_ENTRIES = 100_000 // transfername.MaxFolderEntries, checked by the core again
    }
}
