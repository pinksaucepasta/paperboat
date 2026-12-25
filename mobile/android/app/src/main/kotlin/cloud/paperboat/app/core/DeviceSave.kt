package cloud.paperboat.app.core

import android.content.ContentValues
import android.content.Context
import android.content.Intent
import android.net.Uri
import android.os.Build
import android.os.Environment
import android.provider.DocumentsContract
import android.provider.DocumentsContract.Document
import android.provider.MediaStore
import android.provider.OpenableColumns
import android.webkit.MimeTypeMap
import androidx.annotation.RequiresApi
import androidx.core.content.FileProvider
import java.io.File
import java.io.FileNotFoundException
import java.io.IOException
import java.util.concurrent.ThreadLocalRandom

/** A save that failed, with the sentence the user sees and what one tap can do about it (SavedFiles.FIX_*). */
class SaveError(message: String, val fix: String = SavedFiles.FIX_RETRY) : Exception(message)

/**
 * Copies files out of the app's private storage to where the Files app and other apps see them and where they outlive
 * the app: the folder the user chose (a Storage Access Framework tree kept across restarts, as tailscale-android's
 * Taildrop folder: TaildropDirectoryStore.kt, util/ShareFileHelper.kt:95-113), else Downloads/Paperboat through
 * MediaStore (no permission on Android 10+).
 */
class DeviceSave(private val context: Context) {
    private val prefs = context.getSharedPreferences("paperboat_files", Context.MODE_PRIVATE)
    private val resolver get() = context.contentResolver

    val folder: Uri? get() = prefs.getString(FOLDER, null)?.let(Uri::parse)

    /** The chosen folder's name as the Files app shows it, or null when files go to Downloads/Paperboat. */
    fun folderName(): String? {
        val tree = folder ?: return null
        return runCatching { displayName(treeRoot(tree)) }.getOrNull() ?: tree.lastPathSegment?.substringAfterLast(':')
    }

    /** Keeps write access to [tree] across restarts and lets go of the folder chosen before. */
    fun choose(tree: Uri) {
        resolver.takePersistableUriPermission(tree, ACCESS)
        val before = folder
        prefs.edit().putString(FOLDER, tree.toString()).apply()
        if (before != null && before != tree) release(before)
    }

    /** Back to Downloads/Paperboat. */
    fun reset() {
        folder?.let(::release)
        prefs.edit().remove(FOLDER).apply()
    }

    /** Copies [file] under its own name (a taken name gets a number added); returns the copy. */
    internal fun save(file: File): SavedFile {
        val mime = mimeOf(file)
        val tree = folder
        val receivedAt = file.lastModified()
        val target = when {
            tree != null -> toFolder(tree, file, mime)
            Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q -> toDownloads(file, mime)
            else -> toLegacyDownloads(file)
        }
        val name = runCatching { displayName(target) }.getOrNull() ?: file.name
        return SavedFile(target.toString(), file.name, name, folderName() ?: DOWNLOADS_LABEL, file.length(), receivedAt, mime)
    }

    /** What the running save has made, a line each, "d " before a folder's address and "f " before a file's. Only a killed save leaves it. */
    private val making = File(context.filesDir, "InboxSaving")

    private fun note(made: String, folder: Boolean = false) = making.appendText((if (folder) "d " else "f ") + made + "\n")

    /** The save is in the list, or undone: nothing of it is to be removed any more. */
    internal fun ended() {
        making.delete()
    }

    /**
     * Removes what a save that was killed had made, so no half file or folder stays visible; the one in the app is saved
     * again. Only the noted files go, and folders that are empty then. [listed]: a save whose address is there was finished.
     */
    internal fun undoKilled(listed: Set<String>) {
        val made = runCatching { making.readLines() }.getOrDefault(emptyList()).filter { it.length > 2 }.map { it.startsWith("d ") to it.drop(2) }
        if (made.none { it.second in listed }) {
            for ((isFolder, address) in made.asReversed()) {
                val uri = Uri.parse(address)
                runCatching { if (!isFolder) delete(uri) else if (inDownloads(uri)) removeEmpty(legacyFile(uri)) else deleteIfEmpty(uri) }
            }
        }
        ended()
    }

    private fun removeEmpty(dir: File) = dir.walkBottomUp().filter { it.isDirectory }.forEach { it.delete() } // a folder with something in it stays

    /** A folder as saved: the name Android gave it, its address when it has one of its own, and what is in it. */
    private class Tree(val name: String, val at: String, val children: List<SavedChild>)

    /**
     * Copies the folder [dir] whole, or nothing of it: a failure removes what was written. [taken] are the names, in
     * lower case, of folders saved before. Returns the folder and what it holds, by the names Android stored.
     */
    internal fun saveFolder(dir: File, taken: Set<String> = emptySet(), source: List<Pair<String, File>> = walk(dir)): Pair<SavedFile, List<SavedChild>> {
        val tree = folder
        val receivedAt = dir.lastModified()
        val copy = when {
            tree != null -> treeToFolder(tree, dir.name, source)
            Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q -> treeToDownloads(dir.name, source, taken)
            else -> treeToLegacyDownloads(dir.name, source, taken)
        }
        val id = SavedFiles.FOLDER_ID + "%016x".format(ThreadLocalRandom.current().nextLong())
        val entry = SavedFile(id, dir.name, copy.name, folderName() ?: DOWNLOADS_LABEL, 0, receivedAt, Document.MIME_TYPE_DIR, isFolder = true, at = copy.at)
        return entry.holding(copy.children) to copy.children
    }

    /**
     * Deletes [path] of a saved folder ('' for all of it): the noted files, then the folders that are empty after it,
     * deepest first, so nothing that is not in the notes goes. False when Android kept a noted file.
     */
    internal fun erase(entry: SavedFile, children: List<SavedChild>, path: String): Boolean {
        val chosen = under(children, path)
        var all = true
        for (file in chosen.filterNot { it.isFolder }) {
            val uri = Uri.parse(file.uri)
            if (!runCatching { delete(uri) }.getOrDefault(false) && !gone(uri)) all = false
        }
        // In Downloads a folder is a plain path (walked, as MediaStore has no rows for folders); a chosen one has addresses.
        if (entry.at.isEmpty() || inDownloads(Uri.parse(entry.at))) {
            removeEmpty(File(File(legacyDownloads(), entry.name), path))
        } else {
            val folders = chosen.filter { it.isFolder }.sortedByDescending { it.path.length }.map { it.uri }
            (folders + listOfNotNull(entry.at.takeIf { path.isEmpty() })).forEach { runCatching { deleteIfEmpty(Uri.parse(it)) } }
        }
        return all
    }

    private fun deleteIfEmpty(dir: Uri) {
        val inside = DocumentsContract.buildChildDocumentsUriUsingTree(dir, DocumentsContract.getDocumentId(dir))
        val empty = resolver.query(inside, arrayOf(Document.COLUMN_DOCUMENT_ID), null, null, null)?.use {
            it.count == 0 && it.extras?.getBoolean(DocumentsContract.EXTRA_LOADING) != true
        }
        if (empty == true) DocumentsContract.deleteDocument(resolver, dir)
    }

    /** The size of a saved file now, or null when it cannot be read. */
    fun sizeOf(copy: Uri): Long? {
        if (copy.authority == authority(context)) return legacyFile(copy).takeIf { it.isFile }?.length()
        return runCatching {
            resolver.query(copy, arrayOf(OpenableColumns.SIZE), null, null, null)?.use { if (it.moveToFirst() && !it.isNull(0)) it.getLong(0) else null }
        }.getOrNull()
    }

    /** Deletes a copy [save] made. */
    fun delete(copy: Uri): Boolean =
        if (inDownloads(copy)) resolver.delete(copy, null, null) > 0 else DocumentsContract.deleteDocument(resolver, copy)

    /** A copy in Downloads/Paperboat; any other is in a folder the user chose, whose app may be gone. */
    private fun inDownloads(copy: Uri) = copy.authority == MediaStore.AUTHORITY || copy.authority == authority(context)

    /** Whether the user removed a copy: not when only its folder is out of reach (a card taken out, access withdrawn). */
    fun gone(copy: Uri): Boolean {
        if (copy.authority == authority(context)) return !legacyFile(copy).exists()
        fun there(uri: Uri) = resolver.query(uri, arrayOf(OpenableColumns.DISPLAY_NAME), null, null, null)?.use { it.moveToFirst() } ?: false
        return try {
            !there(copy) && (inDownloads(copy) || there(treeRoot(copy)))
        } catch (e: Exception) {
            false
        }
    }

    private fun toFolder(tree: Uri, file: File, mime: String): Uri {
        val target = try {
            DocumentsContract.createDocument(resolver, treeRoot(tree), mime, file.name)
        } catch (e: Exception) { // the folder was deleted, or its access withdrawn
            null
        } ?: throw SaveError("Paperboat can no longer write to the folder chosen for received files. Choose a folder again.", SavedFiles.FIX_FOLDER)
        copyOrUndo(file, target) { DocumentsContract.deleteDocument(resolver, target) }
        return target
    }

    private fun treeToFolder(tree: Uri, name: String, source: List<Pair<String, File>>): Tree {
        val made = mutableListOf<Uri>()
        fun create(parent: Uri, mime: String, name: String, refused: SaveError): Uri {
            val target = runCatching { DocumentsContract.createDocument(resolver, parent, mime, name) }.getOrNull() ?: throw refused
            made += target
            note(target.toString(), mime == Document.MIME_TYPE_DIR)
            return target
        }
        try {
            val gone = SaveError("Paperboat can no longer write to the folder chosen for received files. Choose a folder again.", SavedFiles.FIX_FOLDER)
            val root = create(treeRoot(tree), Document.MIME_TYPE_DIR, name, gone)
            val folders = hashMapOf("" to (root to "")) // by the path in the app: the copy's address and its path there
            val children = source.map { (path, file) ->
                val (parent, above) = folders.getValue(path.substringBeforeLast('/', ""))
                val mime = if (file.isDirectory) Document.MIME_TYPE_DIR else mimeOf(file)
                val target = create(parent, mime, file.name, SaveError(noRoom(file.name)))
                val stored = above + (runCatching { displayName(target) }.getOrNull() ?: file.name)
                if (file.isDirectory) folders[path] = target to "$stored/" else copy(file, target)
                SavedChild(stored, target.toString(), if (file.isDirectory) 0 else file.length(), mime)
            }
            return Tree(runCatching { displayName(root) }.getOrNull() ?: name, root.toString(), children)
        } catch (e: Exception) {
            made.asReversed().forEach { runCatching { DocumentsContract.deleteDocument(resolver, it) } }
            throw e as? SaveError ?: SaveError(noRoom(name))
        }
    }

    @RequiresApi(Build.VERSION_CODES.Q)
    private fun toDownloads(file: File, mime: String): Uri {
        if (file.name.startsWith(".")) byPath(file, legacyDownloads())?.let { return Uri.parse(legacyUri(it)) }
        val target = insert(file, mime, MEDIA_ROOT)
        copyOrUndo(file, target) { resolver.delete(target, null, null) }
        publish(target)
        return target
    }

    /**
     * MediaStore renames a hidden name (".env" becomes "_.env"). Android 11 and later let an app write below Download by
     * plain path, which keeps it (MediaProvider renames only what is inserted through it). Null where that does not work.
     */
    private fun byPath(file: File, parent: File): File? {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.R) return null
        parent.mkdirs()
        val target = File(parent, freeName(parent, fat(file.name)))
        return try {
            note(legacyUri(target))
            file.copyTo(target)
        } catch (e: IOException) {
            target.delete()
            null
        }
    }

    /** A pending row, which other apps do not see until [publish]; one left by a kill expires by itself. */
    @RequiresApi(Build.VERSION_CODES.Q)
    private fun insert(file: File, mime: String, into: String): Uri {
        val values = ContentValues().apply {
            put(MediaStore.Downloads.DISPLAY_NAME, file.name)
            put(MediaStore.Downloads.MIME_TYPE, mime)
            put(MediaStore.Downloads.RELATIVE_PATH, into)
            put(MediaStore.Downloads.IS_PENDING, 1)
        }
        return runCatching { resolver.insert(MediaStore.Downloads.EXTERNAL_CONTENT_URI, values) }.getOrNull()
            ?: throw SaveError(noRoom(file.name))
    }

    @RequiresApi(Build.VERSION_CODES.Q)
    private fun publish(target: Uri) {
        resolver.update(target, ContentValues().apply { put(MediaStore.Downloads.IS_PENDING, 0) }, null, null)
    }

    /** A file of a folder in Downloads: [kept] is where it lies below the folder when it was written by plain path. */
    private class Made(val uri: Uri, val path: String, val file: File, val kept: String?)

    /** MediaStore has files only: folders come from their paths, and empty ones are made by path afterwards. */
    @RequiresApi(Build.VERSION_CODES.Q)
    private fun treeToDownloads(name: String, source: List<Pair<String, File>>, taken: Set<String>): Tree {
        // Android 10 cannot keep a hidden name: the folder goes by the one MediaStore would give it.
        val wanted = if (Build.VERSION.SDK_INT < Build.VERSION_CODES.R && name.startsWith(".")) "_$name" else name
        val used = taken + namesInDownloads()
        // MediaStore does not show another app's files, nor this app's from before a reinstall: their folder is not ours to fill.
        val top = freeFolderName(fat(wanted)) { it.lowercase() in used || File(legacyDownloads(), it).exists() }
        val root = File(legacyDownloads(), top)
        val made = mutableListOf<Made>()
        try {
            note(legacyUri(root), folder = true)
            for ((path, file) in source) {
                if (file.isDirectory) continue
                val hidden = "$top/$path".split('/').any { it.startsWith(".") }
                val plain = if (hidden) byPath(file, File(root, fat(path)).parentFile!!) else null
                if (plain != null) {
                    made += Made(Uri.parse(legacyUri(plain)), path, file, plain.relativeTo(root).invariantSeparatorsPath)
                } else {
                    val into = listOf(MEDIA_ROOT, top, path.substringBeforeLast('/', "")).filter { it.isNotEmpty() }.joinToString("/")
                    val target = insert(file, mimeOf(file), into)
                    made += Made(target, path, file, null)
                    note(target.toString())
                    copy(file, target)
                }
            }
            made.filter { it.kept == null }.forEach { publish(it.uri) }
        } catch (e: Exception) {
            made.forEach { runCatching { resolver.delete(it.uri, null, null) } }
            removeEmpty(root)
            throw e as? SaveError ?: SaveError(noRoom(name))
        }
        // Android renames what it will not store as it is (a taken name gets a number): the notes say what is there.
        var stored = top
        val children = made.map {
            val where = if (it.kept == null) whereIs(it.uri) else null
            val below = where?.first?.removePrefix("$MEDIA_ROOT/")?.trimEnd('/')
            if (below != null) stored = below.substringBefore('/')
            val actual = it.kept ?: if (where == null || below == null) it.path else {
                listOf(below.substringAfter('/', ""), where.second).filter(String::isNotEmpty).joinToString("/")
            }
            SavedChild(actual, it.uri.toString(), it.file.length(), mimeOf(it.file))
        }
        // Android 11 and later let an app make folders below Download by path; Android 10 refuses, and they are left out.
        val dir = File(legacyDownloads(), stored).apply { mkdirs() }
        val empty = source.filter { it.second.isDirectory && it.second.list().isNullOrEmpty() }.map { fat(it.first) }
            .filter { File(dir, it).run { mkdirs() || isDirectory } }.map { SavedChild(it, "", 0, Document.MIME_TYPE_DIR) }
        return Tree(stored, "", children + empty)
    }

    /** A row's folder and name. */
    @RequiresApi(Build.VERSION_CODES.Q)
    private fun whereIs(row: Uri): Pair<String, String>? = runCatching {
        resolver.query(row, arrayOf(MediaStore.Downloads.RELATIVE_PATH, MediaStore.Downloads.DISPLAY_NAME), null, null, null)?.use {
            if (it.moveToFirst() && !it.isNull(0) && !it.isNull(1)) it.getString(0) to it.getString(1) else null
        }
    }.getOrNull()

    /** What this app already has directly in Downloads/Paperboat, in lower case. Android hides other apps' files. */
    @RequiresApi(Build.VERSION_CODES.Q)
    private fun namesInDownloads(): Set<String> = runCatching {
        val columns = arrayOf(MediaStore.Downloads.RELATIVE_PATH, MediaStore.Downloads.DISPLAY_NAME)
        val inside = "${MediaStore.Downloads.RELATIVE_PATH} LIKE ?"
        resolver.query(MediaStore.Downloads.EXTERNAL_CONTENT_URI, columns, inside, arrayOf("$MEDIA_ROOT/%"), null)?.use { c ->
            buildSet {
                while (c.moveToNext()) {
                    val below = c.getString(0).orEmpty().removePrefix("$MEDIA_ROOT/")
                    add((if (below.isEmpty()) c.getString(1).orEmpty() else below.substringBefore('/')).lowercase())
                }
            }
        }.orEmpty()
    }.getOrDefault(emptySet())

    @Suppress("DEPRECATION")
    private fun legacyDownloads() = File(Environment.getExternalStoragePublicDirectory(Environment.DIRECTORY_DOWNLOADS), "Paperboat")

    private fun legacyFile(copy: Uri) = File(legacyDownloads(), copy.pathSegments.drop(1).joinToString("/"))

    private fun legacyUri(file: File) = FileProvider.getUriForFile(context, authority(context), file).toString()

    /** What a failed write to the public Downloads folder means. */
    private fun legacyError(e: Exception, source: File?) = when {
        e is SaveError -> e
        source != null && !source.exists() -> SaveError(GONE)
        e is SecurityException || e is FileNotFoundException -> SaveError(NO_PERMISSION, SavedFiles.FIX_STORAGE)
        else -> SaveError(noRoom(source?.name ?: "the folder"))
    }

    private fun treeToLegacyDownloads(name: String, source: List<Pair<String, File>>, taken: Set<String>): Tree {
        val dir = legacyDownloads()
        return synchronized(DeviceSave::class.java) {
            val made = mutableListOf<File>()
            var current: File? = null
            fun newFolder(target: File) {
                if (!target.mkdir()) throw FileNotFoundException(target.path)
                made += target
                note(legacyUri(target), folder = true)
            }
            try {
                dir.mkdirs()
                val root = File(dir, freeFolderName(fat(name)) { it.lowercase() in taken || File(dir, it).exists() })
                newFolder(root)
                val folders = hashMapOf("" to root) // by the path in the app
                val children = source.map { (path, file) ->
                    current = file
                    val parent = folders.getValue(path.substringBeforeLast('/', ""))
                    if (file.isDirectory) {
                        val target = File(parent, freeFolderName(fat(file.name)) { File(parent, it).exists() })
                        newFolder(target)
                        folders[path] = target
                        SavedChild(target.relativeTo(root).invariantSeparatorsPath, legacyUri(target), 0, Document.MIME_TYPE_DIR)
                    } else {
                        val target = File(parent, freeName(parent, fat(file.name)))
                        made += target
                        note(legacyUri(target))
                        file.copyTo(target)
                        SavedChild(target.relativeTo(root).invariantSeparatorsPath, legacyUri(target), target.length(), mimeOf(file))
                    }
                }
                Tree(root.name, legacyUri(root), children)
            } catch (e: Exception) {
                made.asReversed().forEach { it.delete() }
                throw legacyError(e, current)
            }
        }
    }

    /** Android 8 and 9: the public Downloads folder, with WRITE_EXTERNAL_STORAGE (the Inbox asks for it: FIX_STORAGE). */
    private fun toLegacyDownloads(file: File): Uri {
        val dir = legacyDownloads()
        // One at a time: two saves of one name must not pick the same free name and delete each other's copy.
        synchronized(DeviceSave::class.java) {
            dir.mkdirs()
            val target = File(dir, freeName(dir, file.name))
            try {
                note(legacyUri(target))
                file.copyTo(target)
            } catch (e: Exception) {
                target.delete()
                throw legacyError(e, file)
            }
            return FileProvider.getUriForFile(context, authority(context), target)
        }
    }

    /** A half-written copy is removed, so a failed save never leaves a broken file behind. */
    private fun copyOrUndo(file: File, target: Uri, undo: () -> Unit) {
        try {
            note(target.toString())
            copy(file, target)
        } catch (e: Exception) {
            runCatching(undo)
            throw e as? SaveError ?: SaveError(noRoom(file.name))
        }
    }

    private fun copy(file: File, target: Uri) {
        val source = try { file.inputStream() } catch (e: FileNotFoundException) { throw SaveError(GONE) }
        source.use { input ->
            val out = resolver.openOutputStream(target) ?: throw SaveError(noRoom(file.name))
            out.use { input.copyTo(it, 64 * 1024) }
        }
    }

    private fun mimeOf(file: File) =
        MimeTypeMap.getSingleton().getMimeTypeFromExtension(file.extension.lowercase()) ?: "application/octet-stream"

    /** The chosen folder itself, from its tree or from a file in it. */
    private fun treeRoot(tree: Uri) = DocumentsContract.buildDocumentUriUsingTree(tree, DocumentsContract.getTreeDocumentId(tree))

    private fun displayName(uri: Uri): String? =
        resolver.query(uri, arrayOf(OpenableColumns.DISPLAY_NAME), null, null, null)?.use { if (it.moveToFirst()) it.getString(0) else null }

    private fun release(tree: Uri) {
        runCatching { resolver.releasePersistableUriPermission(tree, ACCESS) }
    }

    companion object {
        private const val FOLDER = "save_folder"
        private const val ACCESS = Intent.FLAG_GRANT_READ_URI_PERMISSION or Intent.FLAG_GRANT_WRITE_URI_PERMISSION
        const val DOWNLOADS_LABEL = "Downloads/Paperboat"
        private val MEDIA_ROOT = "${Environment.DIRECTORY_DOWNLOADS}/Paperboat"
        const val GONE = "This file is no longer in the Inbox."
        const val NO_PERMISSION = "Android does not let Paperboat save to Downloads yet. Allow access to storage."

        fun authority(context: Context) = "${context.packageName}.files"

        private fun noRoom(name: String) = "Android could not save $name. Free some space and try again."

        /** [name] with what shared storage cannot hold replaced, as MediaStore does. */
        private fun fat(name: String) = name.replace(Regex("""[\x00-\x1f\x7f"*:<>?\\|]"""), "_")

        /** [name], or "name (2)", "name (3)"… when it is [taken]: a folder has no extension to keep. */
        fun freeFolderName(name: String, taken: (String) -> Boolean): String =
            sequenceOf(name).plus((2..9999).asSequence().map { "$name ($it)" }).firstOrNull { !taken(it) } ?: throw SaveError(noRoom(name))

        /** [name], or "name (2).ext", "name (3).ext"… when [dir] already has it (what MediaStore and SAF do themselves). */
        fun freeName(dir: File, name: String): String {
            if (!File(dir, name).exists()) return name
            val dot = name.lastIndexOf('.').takeIf { it > 0 } ?: name.length
            val (base, ext) = name.substring(0, dot) to name.substring(dot)
            return (2..9999).map { "$base ($it)$ext" }.firstOrNull { !File(dir, it).exists() } ?: throw SaveError(noRoom(name))
        }
    }
}
