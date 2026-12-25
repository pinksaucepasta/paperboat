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
import androidx.core.content.FileProvider
import java.io.File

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
        val mime = MimeTypeMap.getSingleton().getMimeTypeFromExtension(file.extension.lowercase()) ?: "application/octet-stream"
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

    /** Deletes a copy [save] made. */
    fun delete(copy: Uri): Boolean =
        if (inDownloads(copy)) resolver.delete(copy, null, null) > 0 else DocumentsContract.deleteDocument(resolver, copy)

    /** A copy in Downloads/Paperboat; any other is in a folder the user chose, whose app may be gone. */
    private fun inDownloads(copy: Uri) = copy.authority == MediaStore.AUTHORITY || copy.authority == authority(context)

    /** Whether the user removed a copy: not when only its folder is out of reach (a card taken out, access withdrawn). */
    fun gone(copy: Uri): Boolean {
        if (copy.authority == authority(context)) return !File(legacyDownloads(), copy.lastPathSegment.orEmpty()).exists()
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

    @RequiresApi(Build.VERSION_CODES.Q)
    private fun toDownloads(file: File, mime: String): Uri {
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
        return target
    }

    @Suppress("DEPRECATION")
    private fun legacyDownloads() = File(Environment.getExternalStoragePublicDirectory(Environment.DIRECTORY_DOWNLOADS), "Paperboat")

    /** Android 8 and 9: the public Downloads folder, with WRITE_EXTERNAL_STORAGE (the Inbox asks for it: FIX_STORAGE). */
    private fun toLegacyDownloads(file: File): Uri {
        val dir = legacyDownloads()
        // One at a time: two saves of one name must not pick the same free name and delete each other's copy.
        synchronized(DeviceSave::class.java) {
            dir.mkdirs()
            val target = File(dir, freeName(dir, file.name))
            try {
                file.copyTo(target)
            } catch (e: Exception) {
                target.delete()
                throw when {
                    !file.isFile -> SaveError(GONE)
                    e is SecurityException || e is java.io.FileNotFoundException -> SaveError(NO_PERMISSION, SavedFiles.FIX_STORAGE)
                    else -> SaveError(noRoom(file.name))
                }
            }
            return FileProvider.getUriForFile(context, authority(context), target)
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
        const val GONE = "This file is no longer in the Inbox."
        const val NO_PERMISSION = "Android does not let Paperboat save to Downloads yet. Allow access to storage."

        fun authority(context: Context) = "${context.packageName}.files"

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
