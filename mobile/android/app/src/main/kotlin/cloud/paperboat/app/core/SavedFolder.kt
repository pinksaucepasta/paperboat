package cloud.paperboat.app.core

import android.provider.DocumentsContract.Document
import java.io.File

/** One thing inside a saved folder, by the slash path it has there. A folder's [mime] is Android's folder type. */
internal data class SavedChild(val path: String, val uri: String, val size: Long, val mime: String) {
    val isFolder get() = mime == Document.MIME_TYPE_DIR
}

/** A row of one level of a saved folder; [child] is set for a file. */
internal data class SavedRow(val name: String, val isFolder: Boolean, val items: Int, val size: Long, val child: SavedChild?)

/** [path] and what is below it; everything for ''. */
internal fun under(children: List<SavedChild>, path: String): List<SavedChild> =
    if (path.isEmpty()) children else children.filter { it.path == path || it.path.startsWith("$path/") }

/** The folders above [path], the nearest last. */
internal fun parents(path: String): List<String> = path.indices.filter { path[it] == '/' }.map { path.substring(0, it) }

/**
 * One level of the folder at [path] ('' for the saved folder itself): folders first, then by name. A folder need not
 * be a row of its own: MediaStore has none, only the paths of the files.
 */
internal fun level(children: List<SavedChild>, path: String): List<SavedRow> {
    val above = if (path.isEmpty()) "" else "$path/"
    return children.filter { it.path.startsWith(above) }
        .groupBy { it.path.substring(above.length).substringBefore('/') }
        .map { (name, group) ->
            val inside = "$above$name/"
            val only = group.singleOrNull()?.takeIf { it.path == above + name && !it.isFolder }
            val items = group.filter { it.path.startsWith(inside) }.map { it.path.substring(inside.length).substringBefore('/') }.toSet()
            SavedRow(name, only == null, items.size, group.sumOf { it.size }, only)
        }
        .sortedWith(compareBy<SavedRow>({ !it.isFolder }, { it.name.lowercase() }, { it.name }))
}

private const val TRANSFER = "(transfer_[0-9a-f-]{36}|self_[0-9a-f]{16})"

/**
 * What Paperboat itself keeps at the top of the Inbox, by exact name: the core's (cli/internal/inbox owned_names.go,
 * atomicfile's temporaries) and the notes of [SavedFiles]. Everything else there was received, hidden or not.
 */
internal val OWN = Regex(
    """\.paperboat-(ids\.key|receipts\.(lock|json(\.rejected-[0-9]+)?)|links\.(json|lock)|transfer-$TRANSFER\.(part|lock)|unpack-$TRANSFER""" +
        """|delivery-[0-9a-f]{16}|inbox-probe-[0-9]+|[0-9a-f]{32}|saved(-[0-9a-f]{16})?\.json(\.new|\.bak)?)""" +
        """|\.$TRANSFER\.publish|\.pb-folder-[0-9a-f]{16}|\.\.paperboat-(receipts\.json|links\.json|ids\.key)[0-9]+""",
)

/**
 * The file or folder [id] names in the app's Inbox: a name, or a slash path into a folder there. Never one of
 * Paperboat's own, never outside, and never through a link.
 */
internal fun inApp(inbox: File, id: String): File? {
    val parts = id.split('/')
    if (OWN.matches(parts[0]) || parts.any { it == "" || it == "." || it == ".." }) return null
    val file = File(inbox, id)
    return file.takeIf { it.exists() && it.canonicalFile == File(inbox.canonicalFile, id) }
}

/** Everything in [dir] by its path there, a folder before what is in it. A link, or anything odd, stops it. */
internal fun walk(dir: File): List<Pair<String, File>> {
    val out = mutableListOf<Pair<String, File>>()
    fun add(folder: File, above: String) {
        val children = folder.listFiles() ?: throw SaveError(DeviceSave.GONE)
        for (child in children.sortedBy(File::getName)) {
            if (child.canonicalFile != child || !(child.isFile || child.isDirectory)) throw SaveError(notPlain(dir.name))
            out += above + child.name to child
            if (child.isDirectory) add(child, "$above${child.name}/")
        }
    }
    val root = dir.canonicalFile
    if (root != File(dir.absoluteFile.parentFile!!.canonicalFile, dir.name)) throw SaveError(notPlain(dir.name))
    add(root, "")
    return out
}

private fun notPlain(name: String) = "$name holds a link or something else that is not a file, so Paperboat left it where it is."
