package cloud.paperboat.app.core

import android.content.ContentValues
import android.content.Context
import android.content.Intent
import android.net.Uri
import android.os.Build
import android.os.Environment
import android.provider.DocumentsContract
import android.provider.MediaStore
import android.provider.OpenableColumns
import android.webkit.MimeTypeMap
import androidx.annotation.RequiresApi
import java.io.File

/** A save that failed, with the sentence the user sees. */
class SaveError(message: String) : Exception(message)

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

    /** Copies [file] under its own name (a taken name gets a number added); returns the name it got and where. */
    fun save(file: File, type: String? = null): Map<String, Any?> {
        val mime = type ?: MimeTypeMap.getSingleton().getMimeTypeFromExtension(file.extension.lowercase()) ?: "application/octet-stream"
        val tree = folder
        val name = when {
            tree != null -> toFolder(tree, file, mime)
            Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q -> toDownloads(file, mime)
            else -> toLegacyDownloads(file)
        }
        return mapOf("name" to name, "folder" to (folderName() ?: DOWNLOADS_LABEL))
    }

    private fun toFolder(tree: Uri, file: File, mime: String): String {
        val target = try {
            DocumentsContract.createDocument(resolver, treeRoot(tree), mime, file.name)
        } catch (e: Exception) { // the folder was deleted, or its access withdrawn
            null
        } ?: throw SaveError("Paperboat can no longer write to the folder chosen for saved files. Choose a folder again.")
        copyOrUndo(file, target) { DocumentsContract.deleteDocument(resolver, target) }
        return runCatching { displayName(target) }.getOrNull() ?: file.name
    }

    @RequiresApi(Build.VERSION_CODES.Q)
    private fun toDownloads(file: File, mime: String): String {
        val values = ContentValues().apply {
            put(MediaStore.Downloads.DISPLAY_NAME, file.name)
            put(MediaStore.Downloads.MIME_TYPE, mime)
            put(MediaStore.Downloads.RELATIVE_PATH, "${Environment.DIRECTORY_DOWNLOADS}/Paperboat")
            put(MediaStore.Downloads.IS_PENDING, 1)
        }
        val target = runCatching { resolver.insert(MediaStore.Downloads.EXTERNAL_CONTENT_URI, values) }.getOrNull()
            ?: throw SaveError(noRoom(file.name))
        copyOrUndo(file, target) { resolver.delete(target, null, null) }
        resolver.update(target, ContentValues().apply { put(MediaStore.Downloads.IS_PENDING, 0) }, null, null)
        return runCatching { displayName(target) }.getOrNull() ?: file.name
    }

    /** Android 8 and 9: the public Downloads folder, with WRITE_EXTERNAL_STORAGE (CorePlugin asks first). */
    @Suppress("DEPRECATION")
    private fun toLegacyDownloads(file: File): String {
        val dir = File(Environment.getExternalStoragePublicDirectory(Environment.DIRECTORY_DOWNLOADS), "Paperboat")
        // One at a time: two saves of one name must not pick the same free name and delete each other's copy.
        synchronized(DeviceSave::class.java) {
            dir.mkdirs()
            val target = File(dir, freeName(dir, file.name))
            try {
                file.copyTo(target)
            } catch (e: Exception) {
                target.delete()
                throw SaveError(
                    when {
                        !file.isFile -> GONE
                        e is SecurityException || e is java.io.FileNotFoundException -> NO_PERMISSION
                        else -> noRoom(file.name)
                    },
                )
            }
            return target.name
        }
    }

    /** A half-written copy is removed, so a failed save never leaves a broken file behind. */
    private fun copyOrUndo(file: File, target: Uri, undo: () -> Unit) {
        try {
            val source = try { file.inputStream() } catch (e: java.io.FileNotFoundException) { throw SaveError(GONE) }
            source.use { input ->
                val out = resolver.openOutputStream(target) ?: throw SaveError(noRoom(file.name))
                out.use { input.copyTo(it, 64 * 1024) }
            }
        } catch (e: Exception) {
            runCatching(undo)
            throw e as? SaveError ?: SaveError(noRoom(file.name))
        }
    }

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
        const val GONE = "This file is no longer in the Inbox."
        const val NO_PERMISSION = "Android did not let Paperboat save to Downloads. Allow storage for Paperboat in Android settings."

        private fun noRoom(name: String) = "Android could not save $name. Free some space and try again."

        /** [name], or "name (2).ext", "name (3).ext"… when [dir] already has it (what MediaStore and SAF do themselves). */
        fun freeName(dir: File, name: String): String {
            if (!File(dir, name).exists()) return name
            val dot = name.lastIndexOf('.').takeIf { it > 0 } ?: name.length
            val (base, ext) = name.substring(0, dot) to name.substring(dot)
            return (2..9999).map { "$base ($it)$ext" }.firstOrNull { !File(dir, it).exists() } ?: throw SaveError(noRoom(name))
        }
    }
}
