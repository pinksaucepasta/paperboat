package cloud.paperboat.app.core

import android.content.Context
import android.net.Uri
import androidx.core.content.FileProvider
import java.io.File
import org.json.JSONArray
import org.json.JSONObject

/**
 * What an Inbox id names, wherever it lies now: in the app's [inbox] (a name, or a slash path into a folder) or saved
 * ([SavedFiles.locate]). Every address comes from the app's Inbox or from its notes, never from the id itself.
 */
internal class InboxItems(private val context: Context, private val saved: SavedFiles, private val save: DeviceSave, private val inbox: File) {
    /** The address of one file, for a viewer. */
    fun file(id: String): Uri {
        settled(id)?.takeIf { it.isFile }?.let { return address(it) }
        val found = saved.locate(inbox, id) ?: gone()
        val uri = if (found.entry.isFolder) {
            found.children.firstOrNull { it.path == found.path && !it.isFolder }?.uri
        } else found.entry.uri
        return uri?.let(Uri::parse)?.takeUnless(save::gone) ?: gone()
    }

    /**
     * [id] where it stays: an item just received is on its way to the save folder and its copy in the app goes, so an
     * address of that copy would be dead when another app reads it. Null once it is saved.
     */
    private fun settled(id: String): File? {
        if (inApp(inbox, id) != null) SavedFiles.settle(context)
        return inApp(inbox, id)
    }

    /** The files to share: each file named, and every file in a folder named, at most [MOST_SHARED]. */
    fun shared(ids: List<String>): List<Uri> {
        val out = LinkedHashSet<Uri>()
        for (id in ids) {
            out += filesOf(id)
            if (out.size > MOST_SHARED) tooMany()
        }
        if (out.isEmpty()) throw SaveError("There are no files to share here.")
        return out.toList()
    }

    private fun filesOf(id: String): List<Uri> {
        settled(id)?.let { item ->
            val files = if (item.isDirectory) walk(item).map { it.second }.filter { it.isFile } else listOf(item)
            return files.map(::address)
        }
        val found = saved.locate(inbox, id) ?: gone()
        val uris = if (!found.entry.isFolder) listOf(found.entry.uri) else {
            val files = under(found.children, found.path).filterNot { it.isFolder }
            if (files.size > MOST_SHARED) tooMany() // before asking Android about each of them
            files.map { it.uri }
        }
        return uris.map(Uri::parse).filterNot(save::gone) // what was deleted elsewhere on the phone is left out
    }

    /** [id] as the LocalFile the send calls take; a folder gets an address only [tree] reads. */
    fun local(id: String): Map<String, Any?> {
        settled(id)?.let {
            return if (it.isDirectory) folder(id, it.name) else local(address(it), it.name, it.length())
        }
        val found = saved.locate(inbox, id) ?: gone()
        val name = if (found.path.isEmpty()) found.entry.name else found.path.substringAfterLast('/')
        val child = found.children.firstOrNull { it.path == found.path && !it.isFolder }
        if (found.entry.isFolder && child == null) return folder(id, name)
        val uri = Uri.parse(child?.uri ?: found.entry.uri)
        if (save.gone(uri)) gone()
        return local(uri, name, save.sizeOf(uri) ?: child?.size ?: found.entry.size)
    }

    private fun local(uri: Uri, name: String, size: Long) = mapOf("uri" to uri.toString(), "name" to name, "size" to size)

    private fun folder(id: String, name: String) =
        mapOf("uri" to Uri.fromParts(SCHEME, id, null).toString(), "name" to name, "size" to -1L, "folder" to true)

    /** Every file and folder in the folder [id], as [PickedFiles.list] lists a picked one: {path, uri ("" for a folder), size}. */
    fun tree(id: String): JSONArray {
        inApp(inbox, id)?.takeIf { it.isDirectory }?.let { dir ->
            return JSONArray(walk(dir).map { (path, file) ->
                if (file.isDirectory) row(path, "", 0) else row(path, address(file).toString(), file.length())
            })
        }
        val found = saved.locate(inbox, id)?.takeIf { it.entry.isFolder } ?: gone()
        val above = if (found.path.isEmpty()) "" else "${found.path}/"
        val folders = LinkedHashSet<String>() // the core wants every folder on the way; MediaStore notes only files
        val files = mutableListOf<JSONObject>()
        for (child in under(found.children, found.path)) {
            if (child.path == found.path) continue
            val path = child.path.removePrefix(above)
            folders += parents(path)
            if (child.isFolder) folders += path
            else Uri.parse(child.uri).takeUnless(save::gone)?.let { files += row(path, child.uri, save.sizeOf(it) ?: child.size) }
        }
        return JSONArray(folders.map { row(it, "", 0) } + files)
    }

    private fun row(path: String, uri: String, size: Long) = JSONObject().put("path", path).put("uri", uri).put("size", size)

    private fun address(file: File) = FileProvider.getUriForFile(context, DeviceSave.authority(context), file)

    private fun gone(): Nothing = throw IllegalStateException(CorePlugin.ERROR_INBOX_GONE)

    private fun tooMany(): Nothing =
        throw SaveError("Android can share at most $MOST_SHARED files at once. Choose fewer, or send the folder to a computer.")

    companion object {
        /** The address of a received folder, made and read only by this app. */
        const val SCHEME = "paperboat-inbox"
        const val MOST_SHARED = 100
    }
}
