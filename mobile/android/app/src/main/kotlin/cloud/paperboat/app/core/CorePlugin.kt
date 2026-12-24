package cloud.paperboat.app.core

import android.app.Activity
import android.content.ClipData
import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.graphics.ImageDecoder
import android.content.ContentValues
import android.Manifest
import android.content.Intent
import android.content.pm.PackageManager
import android.net.Uri
import android.net.VpnService
import android.os.Build
import android.os.Environment
import android.os.ParcelFileDescriptor
import android.provider.MediaStore
import android.provider.OpenableColumns
import android.provider.Settings
import androidx.core.content.FileProvider
import cloud.paperboat.app.notify.FilesOpenActivity
import cloud.paperboat.app.notify.Notices
import cloud.paperboat.app.notify.Transfers
import cloud.paperboat.app.terminal.TerminalRegistry
import cloud.paperboat.app.vpn.PaperboatVpnService
import cloud.paperboat.core.mobile.Core
import io.flutter.embedding.engine.FlutterEngine
import io.flutter.plugin.common.EventChannel
import io.flutter.plugin.common.MethodCall
import io.flutter.plugin.common.MethodChannel
import org.json.JSONArray
import org.json.JSONObject
import java.io.ByteArrayOutputStream
import java.io.File
import java.security.KeyStore
import java.security.cert.CertificateFactory
import java.text.SimpleDateFormat
import java.util.Date
import java.util.Locale
import java.util.concurrent.Executors
import java.util.concurrent.atomic.AtomicInteger

/**
 * The Dart <-> core bridge (CONTRACT.md §1). Calls run on a small pool, never the main thread; most go to Go's Core.call
 * as JSON, the OS-shaped ones (consent, pickers, files, settings) are handled here. Errors reach Dart as
 * PlatformException(code, message, details) with the core's stable code, user sentence and support reference.
 */
class CorePlugin(private val activity: Activity, engine: FlutterEngine) : MethodChannel.MethodCallHandler {
    private val pool = Executors.newFixedThreadPool(4)
    private val methods = MethodChannel(engine.dartExecutor.binaryMessenger, "paperboat/core")
    private var events: EventChannel.EventSink? = null
    private val listener: (String) -> Unit = { line -> events?.success(jsonToDart(JSONObject(line))) }
    private var pendingPick: MethodChannel.Result? = null
    private var pendingPhoto: File? = null
    private var pendingVpn: MethodChannel.Result? = null
    private var pendingFolder: MethodChannel.Result? = null
    @Volatile private var signInUrl: String? = null // the page signIn.start gave: browser.open shows it in a Custom Tab
    private val signInHold = AtomicInteger(NO_HOLD) // this sign-in's hold token, released once: by wait, cancel or a failed start
    private val afterPermission = HashMap<Int, MutableList<() -> Unit>>()
    private val sharedIn = mutableListOf<Map<String, Any?>>()
    private var serverLink: String? = null // main thread: a link that arrived before the app listened
    private val screen = ScreenGuard(activity)
    private val deviceSave = DeviceSave(activity.applicationContext)
    private val saved = SavedFiles(activity.applicationContext, deviceSave)

    init {
        Notices.listen(activity.applicationContext)
        methods.setMethodCallHandler(this)
        EventChannel(engine.dartExecutor.binaryMessenger, "paperboat/events").setStreamHandler(object : EventChannel.StreamHandler {
            override fun onListen(arguments: Any?, sink: EventChannel.EventSink) {
                events = sink
                CoreHolder.addListener(listener)
                FilesOpenActivity.opener = { sink.success(mapOf("type" to "open", "page" to "files")) }
                serverLink?.let { serverLink = null; onServerLink(it) }
            }

            override fun onCancel(arguments: Any?) {
                CoreHolder.removeListener(listener)
                FilesOpenActivity.opener = null
                events = null
            }
        })
    }

    fun dispose() {
        CoreHolder.removeListener(listener)
        FilesOpenActivity.opener = null
        methods.setMethodCallHandler(null)
        pool.shutdown()
    }

    override fun onMethodCall(call: MethodCall, result: MethodChannel.Result) {
        val args = call.arguments as? Map<*, *> ?: emptyMap<String, Any?>()
        when (call.method) {
            "files.pick" -> pick(result, args["source"] as? String ?: "files")
            "files.thumbnail" -> pool.execute {
                val bytes = (args["uri"] as? String)?.let { thumbnail(Uri.parse(it)) }
                activity.runOnUiThread { result.success(bytes) }
            }
            "files.chooseSaveFolder" -> chooseFolder(result)
            // Android 8-9 need the storage permission for Downloads.
            "inbox.saveAgain", "ca.save" -> withStorage { pool.execute { run(call.method, args, result) } }
            "screen.protect" -> {
                val key = args["key"] as? String
                if (key.isNullOrEmpty() || !screen.set(key, args["level"] as? String ?: "")) {
                    result.error("invalid_request", "Paperboat asked to protect a screen in a way this app does not know.", null)
                } else result.success(null)
            }
            "vpn.start" -> startVpn(result)
            // No public intent goes deeper on Android 11+ (KeyChain.createInstallIntent refuses CA certs); HTTP Toolkit opens the same screen.
            "settings.openSecurity" -> ui(result) {
                try { activity.startActivity(Intent(Settings.ACTION_SECURITY_SETTINGS)) }
                catch (_: android.content.ActivityNotFoundException) { activity.startActivity(Intent(Settings.ACTION_SETTINGS)) }
            }
            "browser.open" -> {
                val uri = Uri.parse(args["url"] as? String ?: "")
                if (uri.host.isNullOrEmpty() || !(uri.scheme == "https" || uri.scheme == "http" && machineHost(uri.host!!))) {
                    result.error("invalid_request", "Paperboat sent a link this app will not open.", null)
                } else ui(result) { activity.startActivity(SignInBrowser.open(uri, signIn = uri.toString() == signInUrl)) }
            }
            "share.pending" -> {
                val files = synchronized(sharedIn) { sharedIn.toList().also { sharedIn.clear() } }
                result.success(mapOf("files" to files))
            }
            else -> pool.execute { run(call.method, args, result) }
        }
    }

    private fun run(method: String, args: Map<*, *>, result: MethodChannel.Result) {
        try {
            val value: Any? = when (method) {
                "core.init" -> {
                    val core = CoreHolder.open(activity, args["serverUrl"] as String, args["reportingDsn"] as? String ?: "", args["release"] as? String ?: "")
                    NetworkWatcher.start(activity.applicationContext)
                    parse(core.call("core.state", "{}"))
                }
                // Both close and reopen the core: one at a time, so neither answers from a core the other closed.
                "signOut" -> synchronized(CoreHolder) {
                    AccountSteps.signOut(
                        stopVpn = { PaperboatVpnService.stop(activity, quiet = true) },
                        signOut = { parse(core().call("signOut", "{}")) },
                        reopen = { reopen() }, // the account used last, or an empty slot
                        accounts = { JSONObject(it.call("accounts.list", "{}")).getJSONArray("items").length() },
                        wipe = { CoreHolder.wipeSecrets() },
                    )
                }
                "account.switch" -> synchronized(CoreHolder) {
                    AccountSteps.switch(
                        stopVpn = { PaperboatVpnService.stop(activity, quiet = true) },
                        switch = { core().call(method, JSONObject(args.mapKeys { it.key.toString() }).toString()) },
                        reopen = { reopen() },
                        state = { parse(it.call("core.state", "{}")) },
                    )
                }
                "server.set" -> synchronized(CoreHolder) {
                    core().call("server.set", JSONObject(args.mapKeys { it.key.toString() }).toString())
                    val reopened = reopen() ?: throw IllegalStateException(ERROR_NOT_STARTED)
                    parse(reopened.call("core.state", "{}"))
                }
                // The browser is in front until the user approves: the process is held in the foreground from the tap
                // (the app still in front, before the browser opens, as Tailscale) until the wait ends.
                "signIn.start" -> {
                    if (signInHold.get() == NO_HOLD) {
                        val token = PaperboatVpnService.hold(activity)
                        if (!signInHold.compareAndSet(NO_HOLD, token)) PaperboatVpnService.release(activity, token)
                    }
                    val start = runCatching { parse(core().call(method, JSONObject(args.mapKeys { it.key.toString() }).toString())) }.onFailure { releaseSignIn() }.getOrThrow()
                    signInUrl = (start as? Map<*, *>)?.get("verificationUriComplete") as? String
                    start
                }
                "signIn.wait" -> try {
                    parse(core().call(method, "{}")).also { activity.runOnUiThread { backToApp() } }
                } finally {
                    signInUrl = null
                    releaseSignIn()
                }
                // The screen may be gone without waiting (backed out during start): cancel ends the hold too.
                "signIn.cancel" -> try {
                    parse(core().call(method, "{}"))
                } finally {
                    releaseSignIn()
                }
                "terminal.open" -> parse(core().call(method, JSONObject(args.mapKeys { it.key.toString() }).toString())).also {
                    // Output may already be arriving (it lands in the model); typed keys go to the core from now on.
                    val handle = (it as Map<*, *>)["handle"] as String
                    TerminalRegistry.model(handle).sink = CoreHolder.sinkFor(handle)
                    if (it["platform"] == "windows") TerminalRegistry.model(handle).useConpty()
                }
                "terminal.close", "terminal.end" -> parse(core().call(method, JSONObject(args.mapKeys { it.key.toString() }).toString())).also {
                    TerminalRegistry.remove(args["handle"] as String)
                }
                "terminal.input" -> core().terminalWrite(args["handle"] as String, args["data"] as ByteArray).let { null }
                "files.send" -> parse(core().sendFiles(args["machineId"] as String, detachFiles(args["files"] as List<*>)))
                "files.sendToPhone" -> parse(core().sendFilesToPhone(args["appId"] as String, detachFiles(args["files"] as List<*>)))
                "inbox.open" -> inboxIntent(args["id"] as String, Intent.ACTION_VIEW).let { null }
                "inbox.share" -> inboxIntent(args["id"] as String, Intent.ACTION_SEND).let { null }
                // A share link goes to another app as text: Android's own share sheet, like a received file's Share.
                "link.share" -> shareText(args["text"] as? String ?: "").let { null }
                "inbox.list" -> jsonToDart(saved.addTo(JSONObject(core().call(method, "{}")), inboxDir()))
                "inbox.delete" -> inboxDelete(args["id"] as String).let { null }
                "inbox.saveAgain" -> SavedFiles.start(activity, announce = false).let { null }
                "files.saveFolder" -> mapOf("name" to deviceSave.folderName())
                "files.resetSaveFolder" -> deviceSave.reset().let { SavedFiles.start(activity, announce = false); mapOf("name" to null) }
                "vpn.stop" -> { stopVpnService(); parse(core().call("vpn.state", "{}")) }
                "ca.save" -> saveCertificate()
                "ca.info" -> (parse(core().call(method, "{}")) as Map<*, *>).let { info ->
                    if (info["created"] == true) info + ("installed" to caInstalled()) else info
                }
                "app.info" -> appInfo()
                "permissions.status" -> SystemSettings.permissions(activity)
                "settings.open" -> SystemSettings.open(activity, args["page"] as? String ?: "").let { null }
                else -> parse(core().call(method, JSONObject(args.mapKeys { it.key.toString() }).toString()))
            }
            // Signed in: ask for notifications now, so an always-on VPN that cannot start is not silent (Android 13+).
            if (method == "signIn.wait") activity.runOnUiThread { askNotifications {} }
            activity.runOnUiThread { result.success(value) }
        } catch (e: Exception) {
            val (code, message, reference) = coreError(method, e)
            activity.runOnUiThread { result.error(code, message, reference) }
        }
    }

    private fun core(): Core = CoreHolder.current() ?: throw IllegalStateException(ERROR_NOT_STARTED)

    /**
     * Closes the core and opens it again (sign-out, account switch, server change). The closed core says nothing more,
     * so what it was moving is over: the transfer foreground and its notification end with it.
     */
    private fun reopen(): Core? = CoreHolder.reopen(activity).also {
        NetworkWatcher.coreReopened()
        activity.runOnUiThread { Transfers.onProgress(activity.applicationContext, JSONObject().put("active", 0)) }
    }

    private fun releaseSignIn() {
        val token = signInHold.getAndSet(NO_HOLD)
        if (token != NO_HOLD) PaperboatVpnService.release(activity, token)
    }

    /**
     * Approved: back over the sign-in page, as Tailscale (MainActivity.kt:476-494). Android may refuse the start from
     * the background; the notice then says where to go, and goes when the app is opened.
     */
    private fun backToApp() {
        if (Notices.appVisible) return
        runCatching { activity.startActivity(SignInBrowser.backToApp(activity)) }
        if (!Notices.appVisible) Notices.signedIn(activity.applicationContext)
    }

    /**
     * Plain http only for this device's machines: a name under one of its local domains or a VPN address (100.127.x.y),
     * which travel inside Paperboat's encrypted peer connection; everything else must be https.
     */
    private fun machineHost(host: String): Boolean {
        val name = host.lowercase().trimEnd('.')
        if (Regex("""100\.127\.\d{1,3}\.\d{1,3}""").matches(name)) return true
        val domains = runCatching { JSONObject(core().call("core.state", "{}")).getJSONArray("localDomains") }.getOrDefault(JSONArray())
        return (0 until domains.length()).map(domains::getString).any { name == it || name.endsWith(".$it") }
    }

    private fun ui(result: MethodChannel.Result, action: () -> Unit) {
        try {
            action()
            result.success(null)
        } catch (e: Exception) {
            result.error("unavailable", "Android could not open this screen. Open it from Settings instead.", null)
        }
    }

    // --- files -----------------------------------------------------------------------------------------------------

    /** [source]: "files", "photos" (the system's photo picker) or "camera". None needs a permission. */
    private fun pick(result: MethodChannel.Result, source: String) {
        pendingPick?.success(mapOf("files" to emptyList<Any>()))
        pendingPick = result
        pendingPhoto = null
        val documents = Intent(Intent.ACTION_OPEN_DOCUMENT).addCategory(Intent.CATEGORY_OPENABLE).setType("*/*").putExtra(Intent.EXTRA_ALLOW_MULTIPLE, true)
        val intent = when {
            source == "camera" -> cameraIntent()
            // Android 13's photo picker; older phones pick images in the file picker (as androidx PickVisualMedia does).
            source == "photos" && Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU ->
                Intent(MediaStore.ACTION_PICK_IMAGES).setType("image/*").putExtra(MediaStore.EXTRA_PICK_IMAGES_MAX, MAX_PHOTOS)
            source == "photos" -> documents.setType("image/*")
            else -> documents
        }
        try {
            activity.startActivityForResult(intent, REQUEST_PICK)
        } catch (_: android.content.ActivityNotFoundException) {
            pendingPick = null
            result.error("unavailable", if (source == "camera") "This phone has no camera app." else "This phone has no app that picks files.", null)
        }
    }

    /** The camera writes into the app's cache, where pictures of earlier days are removed first. */
    private fun cameraIntent(): Intent {
        val dir = File(activity.cacheDir, "composer").apply { mkdirs() }
        val old = System.currentTimeMillis() - 24 * 60 * 60 * 1000L
        dir.listFiles()?.filter { it.lastModified() < old }?.forEach { it.delete() }
        val photo = File(dir, "photo-" + SimpleDateFormat("yyyyMMdd-HHmmss", Locale.US).format(Date()) + ".jpg")
        pendingPhoto = photo
        val uri = FileProvider.getUriForFile(activity, DeviceSave.authority(activity), photo)
        return Intent(MediaStore.ACTION_IMAGE_CAPTURE).putExtra(MediaStore.EXTRA_OUTPUT, uri)
            .addFlags(Intent.FLAG_GRANT_WRITE_URI_PERMISSION or Intent.FLAG_GRANT_READ_URI_PERMISSION)
            .apply { clipData = ClipData.newRawUri("", uri) }
    }

    /** A small JPEG of a picked picture, or null when [uri] is not one. Decoded at a sample, never at full size. */
    private fun thumbnail(uri: Uri): ByteArray? {
        if (uri.scheme != "content") return null
        return runCatching {
            val bitmap = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) {
                ImageDecoder.decodeBitmap(ImageDecoder.createSource(activity.contentResolver, uri)) { decoder, info, _ ->
                    decoder.allocator = ImageDecoder.ALLOCATOR_SOFTWARE
                    decoder.setTargetSampleSize(sample(info.size.width, info.size.height))
                }
            } else {
                val options = BitmapFactory.Options().apply { inJustDecodeBounds = true }
                activity.contentResolver.openInputStream(uri).use { BitmapFactory.decodeStream(it, null, options) }
                options.inSampleSize = sample(options.outWidth, options.outHeight)
                options.inJustDecodeBounds = false
                activity.contentResolver.openInputStream(uri).use { BitmapFactory.decodeStream(it, null, options) }
            } ?: return null
            ByteArrayOutputStream().also { bitmap.compress(Bitmap.CompressFormat.JPEG, 80, it) }.toByteArray()
        }.getOrNull()
    }

    private fun sample(width: Int, height: Int): Int {
        var sample = 1
        while (maxOf(width, height) / sample > THUMBNAIL_PX) sample *= 2
        return sample
    }

    /** Called by MainActivity for a paperboat://server link. */
    fun onServerLink(address: String) {
        val sink = events
        if (sink == null) serverLink = address
        else sink.success(mapOf("type" to "server", "address" to address))
    }

    /** Called by MainActivity for every share-in intent (ACTION_SEND / SEND_MULTIPLE). */
    fun onShared(uris: List<Uri>) {
        val files = uris.mapNotNull { describe(it) }
        if (files.isEmpty()) return
        // Kept for share.pending only while the app is not listening yet: told both ways, they would be asked about twice.
        val sink = events
        if (sink == null) synchronized(sharedIn) { sharedIn.addAll(files) }
        else sink.success(mapOf("type" to "share", "files" to files))
    }

    private fun describe(uri: Uri): Map<String, Any?>? = runCatching {
        activity.contentResolver.query(uri, arrayOf(OpenableColumns.DISPLAY_NAME, OpenableColumns.SIZE), null, null, null)?.use { c ->
            if (!c.moveToFirst()) return null
            val name = c.getString(0)?.takeIf { it.isNotBlank() } ?: (uri.lastPathSegment ?: "file")
            val size = if (c.isNull(1)) -1L else c.getLong(1)
            mapOf("uri" to uri.toString(), "name" to name, "size" to size)
        }
    }.getOrNull()

    /** Opens each picked or shared file and hands Go its detached fd; a stream that cannot seek is copied first. */
    private fun detachFiles(files: List<*>): String {
        val out = JSONArray()
        val opened = mutableListOf<ParcelFileDescriptor>()
        try {
            for (entry in files) {
                val file = entry as Map<*, *>
                val uri = Uri.parse(file["uri"] as String)
                val name = File(file["name"] as String).name.ifBlank { "file" }
                var pfd = activity.contentResolver.openFileDescriptor(uri, "r") ?: throw IllegalStateException(ERROR_FILE_OPEN)
                if (pfd.statSize < 0) {
                    pfd.close()
                    pfd = copyToCache(uri)
                }
                opened += pfd
                out.put(JSONObject().put("name", name).put("size", pfd.statSize))
            }
        } catch (e: Exception) {
            opened.forEach { runCatching { it.close() } }
            throw e
        }
        // Detached only once every file opened: from here Go owns and closes each fd, sent or not.
        opened.forEachIndexed { i, pfd -> out.getJSONObject(i).put("fd", pfd.detachFd()) }
        return out.toString()
    }

    /** A stream without a size (some cloud providers) is copied to the cache first, at most [MAX_COPY] bytes. */
    private fun copyToCache(uri: Uri): ParcelFileDescriptor {
        val dir = File(activity.cacheDir, "send").apply { mkdirs() }
        val copy = File.createTempFile("send", null, dir)
        try {
            val input = activity.contentResolver.openInputStream(uri) ?: throw IllegalStateException(ERROR_FILE_OPEN)
            input.use { source ->
                copy.outputStream().use { sink ->
                    val buffer = ByteArray(64 * 1024)
                    var total = 0L
                    while (true) {
                        val n = source.read(buffer)
                        if (n < 0) break
                        total += n
                        if (total > MAX_COPY) throw IllegalStateException(ERROR_FILE_TOO_BIG)
                        sink.write(buffer, 0, n)
                    }
                }
            }
            return ParcelFileDescriptor.open(copy, ParcelFileDescriptor.MODE_READ_ONLY) // the fd keeps the bytes
        } finally {
            copy.delete()
        }
    }

    /** The current account's files still in the app. */
    private fun inboxDir() = File(JSONObject(core().call("inbox.path", "{}")).getString("path"))

    /** The address of the received file [id] names (inbox.list): in the save folder, else directly in the Inbox, never a staging file or receipt. */
    private fun inboxUri(id: String): Uri {
        val inbox = inboxDir()
        val file = File(inbox, File(id).name)
        if (!file.name.startsWith(".") && file.isFile) return FileProvider.getUriForFile(activity, DeviceSave.authority(activity), file)
        val copy = saved.find(inbox, id)?.let { Uri.parse(it.uri) }
        if (copy == null || deviceSave.gone(copy)) throw IllegalStateException(ERROR_INBOX_GONE)
        return copy
    }

    private fun inboxDelete(id: String) {
        val inbox = inboxDir()
        val copy = if (File(inbox, File(id).name).isFile) null else saved.find(inbox, id)
        if (copy == null) {
            core().call("inbox.delete", JSONObject().put("id", id).toString())
            return
        }
        try {
            saved.delete(inbox, copy)
        } finally {
            CoreHolder.emit("""{"type":"inbox"}""")
        }
    }

    /** Lets the user pick the folder received files are saved to; cancelling keeps the one there was. */
    private fun chooseFolder(result: MethodChannel.Result) {
        pendingFolder?.success(mapOf("name" to deviceSave.folderName()))
        pendingFolder = result
        val intent = Intent(Intent.ACTION_OPEN_DOCUMENT_TREE).addFlags(
            Intent.FLAG_GRANT_READ_URI_PERMISSION or Intent.FLAG_GRANT_WRITE_URI_PERMISSION or Intent.FLAG_GRANT_PERSISTABLE_URI_PERMISSION,
        )
        try {
            activity.startActivityForResult(intent, REQUEST_FOLDER)
        } catch (e: android.content.ActivityNotFoundException) { // Android TV has no folder picker
            pendingFolder = null
            result.error("unavailable", "This phone has no folder picker. Saved files go to ${DeviceSave.DOWNLOADS_LABEL}.", null)
        }
    }

    /** Android 8 and 9 need the storage permission to write to Downloads; later versions use MediaStore without it. */
    private fun withStorage(then: () -> Unit) {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.Q &&
            activity.checkSelfPermission(Manifest.permission.WRITE_EXTERNAL_STORAGE) != PackageManager.PERMISSION_GRANTED
        ) {
            ask(Manifest.permission.WRITE_EXTERNAL_STORAGE, REQUEST_STORAGE, then)
        } else then()
    }

    /** Asks for [permission] once for everything waiting on it; each waiter carries on whatever the answer. */
    private fun ask(permission: String, requestCode: Int, then: () -> Unit) {
        val waiting = afterPermission.getOrPut(requestCode) { mutableListOf() }
        waiting += then
        if (waiting.size == 1) activity.requestPermissions(arrayOf(permission), requestCode)
    }

    private fun inboxIntent(id: String, action: String) {
        val uri = inboxUri(id)
        val type = activity.contentResolver.getType(uri) ?: "application/octet-stream"
        // The sending machine chose the name and so the type: only kinds a viewer renders without running anything
        // open here; everything else goes through Share to an app the user picks.
        if (action == Intent.ACTION_VIEW && !safeToOpen(type)) throw IllegalStateException(ERROR_RISKY)
        val intent = Intent(action).addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
        if (action == Intent.ACTION_SEND) intent.setType(type).putExtra(Intent.EXTRA_STREAM, uri) else intent.setDataAndType(uri, type)
        startOnUiThread(if (action == Intent.ACTION_SEND) Intent.createChooser(intent, null) else intent)
    }

    private fun shareText(text: String) {
        if (text.isBlank() || text.length > MAX_SHARED_TEXT) throw IllegalStateException(ERROR_FILE_OPEN)
        val send = Intent(Intent.ACTION_SEND).setType("text/plain").putExtra(Intent.EXTRA_TEXT, text)
        startOnUiThread(Intent.createChooser(send, null))
    }

    /**
     * Starts [intent] on the UI thread and waits for it, so a refusal (no app can open the file) comes back to the
     * caller as its error ("No app on this device can open this file.") instead of crashing the UI thread after the
     * call had already reported success.
     */
    private fun startOnUiThread(intent: Intent) {
        val started = java.util.concurrent.FutureTask { activity.startActivity(intent) }
        activity.runOnUiThread(started)
        try {
            started.get(UI_WAIT_SECONDS, java.util.concurrent.TimeUnit.SECONDS)
        } catch (e: java.util.concurrent.ExecutionException) {
            throw (e.cause as? Exception) ?: e
        }
    }

    // --- VPN -------------------------------------------------------------------------------------------------------

    /**
     * The first time the VPN is turned on (not at app start) Android 13+ is asked to allow its notification. Allowed or
     * not, the VPN goes on: the service runs without the notification being shown (tailscale-android only checks the
     * permission and posts nothing without it, App.kt:701-713). Android shows the question at most twice.
     */
    private fun startVpn(result: MethodChannel.Result) = askNotifications { consentAndStart(result) }

    private fun askNotifications(then: () -> Unit) {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU &&
            activity.checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED
        ) {
            ask(Manifest.permission.POST_NOTIFICATIONS, REQUEST_NOTIFICATIONS, then)
        } else then()
    }

    /** The answer to a permission question, whatever it was: carry on (turning the VPN on, saving a file). */
    fun onPermissionResult(requestCode: Int): Boolean {
        val waiting = afterPermission.remove(requestCode) ?: return false
        waiting.forEach { it() }
        return true
    }

    /** Asks for VPN consent when needed (Hiddify's MainActivity.prepare order), then starts the foreground service. */
    private fun consentAndStart(result: MethodChannel.Result) {
        val consent = VpnService.prepare(activity)
        if (consent != null) {
            pendingVpn?.error("vpn_denied", "Another VPN request is open.", null)
            pendingVpn = result
            activity.startActivityForResult(consent, REQUEST_VPN)
            return
        }
        PaperboatVpnService.start(activity)
        result.success(mapOf("state" to "starting"))
    }

    private fun stopVpnService() = PaperboatVpnService.stop(activity)

    fun onActivityResult(requestCode: Int, resultCode: Int, data: Intent?): Boolean {
        when (requestCode) {
            REQUEST_VPN -> {
                val pending = pendingVpn ?: return true
                pendingVpn = null
                if (resultCode == Activity.RESULT_OK) {
                    PaperboatVpnService.start(activity)
                    pending.success(mapOf("state" to "starting"))
                } else {
                    pending.error("vpn_denied", "Android did not allow the VPN. Turn it on again and tap OK.", null)
                }
            }
            REQUEST_FOLDER -> {
                val pending = pendingFolder ?: return true
                pendingFolder = null
                val tree = data?.data
                pool.execute {
                    try {
                        if (resultCode == Activity.RESULT_OK && tree != null) {
                            deviceSave.choose(tree)
                            SavedFiles.start(activity, announce = false) // what waited for a folder
                        }
                        val name = deviceSave.folderName()
                        activity.runOnUiThread { pending.success(mapOf("name" to name)) }
                    } catch (e: Exception) {
                        val (code, message) = coreError("files.chooseSaveFolder", e)
                        activity.runOnUiThread { pending.error(code, message, null) }
                    }
                }
            }
            REQUEST_PICK -> {
                val pending = pendingPick ?: return true
                pendingPick = null
                val photo = pendingPhoto
                pendingPhoto = null
                if (photo != null) {
                    val taken = resultCode == Activity.RESULT_OK && photo.length() > 0
                    val files = if (taken) listOfNotNull(describe(FileProvider.getUriForFile(activity, DeviceSave.authority(activity), photo))) else emptyList()
                    if (!taken) photo.delete()
                    pending.success(mapOf("files" to files))
                    return true
                }
                val uris = buildList {
                    data?.clipData?.let { clip -> for (i in 0 until clip.itemCount) add(clip.getItemAt(i).uri) }
                    if (isEmpty()) data?.data?.let { add(it) }
                }
                pending.success(mapOf("files" to if (resultCode == Activity.RESULT_OK) uris.mapNotNull { describe(it) } else emptyList()))
            }
            else -> return false
        }
        return true
    }

    // --- certificate -----------------------------------------------------------------------------------------------

    /** Writes the local CA to Downloads so Android's "Install a certificate" picker can find it. */
    private fun saveCertificate(): Map<String, Any?> {
        val pem = core().caCertificatePEM().toByteArray(Charsets.US_ASCII)
        val name = "Paperboat-local-CA.crt"
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            val resolver = activity.contentResolver
            val values = ContentValues().apply {
                put(MediaStore.Downloads.DISPLAY_NAME, name)
                put(MediaStore.Downloads.MIME_TYPE, "application/x-x509-ca-cert")
                put(MediaStore.Downloads.IS_PENDING, 1)
            }
            val uri = resolver.insert(MediaStore.Downloads.EXTERNAL_CONTENT_URI, values) ?: throw IllegalStateException(ERROR_SAVE)
            resolver.openOutputStream(uri)?.use { it.write(pem) } ?: throw IllegalStateException(ERROR_SAVE)
            resolver.update(uri, ContentValues().apply { put(MediaStore.Downloads.IS_PENDING, 0) }, null, null)
        } else {
            @Suppress("DEPRECATION")
            File(Environment.getExternalStoragePublicDirectory(Environment.DIRECTORY_DOWNLOADS), name).writeBytes(pem)
        }
        return mapOf("fileName" to name)
    }

    /**
     * Whether the user installed this device's certificate: Android lists user-added roots in AndroidCAStore under
     * "user:" aliases, the store Chrome reads them from (Chromium X509Util.java getUserAddedRoots). Null when Android
     * cannot tell.
     */
    private fun caInstalled(): Boolean? = runCatching {
        val ours = CertificateFactory.getInstance("X.509").generateCertificate(core().caCertificatePEM().byteInputStream())
        val store = KeyStore.getInstance("AndroidCAStore").apply { load(null) }
        store.aliases().toList().any { it.startsWith("user:") && store.getCertificate(it) == ours }
    }.getOrNull()

    private fun appInfo(): Map<String, Any?> {
        val info = activity.packageManager.getPackageInfo(activity.packageName, 0)
        @Suppress("DEPRECATION")
        val build = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) info.longVersionCode else info.versionCode.toLong()
        val server = runCatching { JSONObject(core().call("core.state", "{}")).optString("serverUrl") }.getOrDefault("")
        return mapOf("version" to info.versionName, "build" to build, "serverUrl" to server, "deviceName" to "${Build.MANUFACTURER} ${Build.MODEL}")
    }

    // --- JSON ------------------------------------------------------------------------------------------------------

    private fun parse(json: String): Any? = if (json == "null" || json.isEmpty()) null else jsonToDart(org.json.JSONTokener(json).nextValue())

    private fun jsonToDart(value: Any?): Any? = when (value) {
        is JSONObject -> value.keys().asSequence().associateWith { jsonToDart(value.get(it)) }
        is JSONArray -> (0 until value.length()).map { jsonToDart(value.get(it)) }
        JSONObject.NULL -> null
        else -> value
    }

    /**
     * The core's errors are JSON {"code","message","reference"?}; the reference (null when the core sent none) reaches Dart as
     * the PlatformException's details. A known local failure is a plain sentence with no reference; anything else is
     * reported by the core (platformFailure), which answers with the same JSON.
     */
    private fun coreError(method: String, e: Exception): Triple<String, String, String?> {
        val text = e.message ?: ""
        parseCoreError(text)?.let { return it }
        localError(e, text)?.let { (code, message) -> return Triple(code, message, null) }
        return platformFailure(method, e)
    }

    private fun localError(e: Exception, text: String): Pair<String, String>? {
        if (e is SaveError) return "file" to text
        return when (text) {
            ERROR_NOT_STARTED -> "internal" to "Paperboat is still starting. Try again."
            ERROR_FILE_OPEN -> "file" to "Android could not open this file. Pick it again."
            ERROR_INBOX_GONE -> "not_found" to "This file is no longer in the Inbox."
            ERROR_RISKY -> "refused" to "Paperboat opens photos, videos, audio, PDFs and text. Use Share to open other files in an app you trust."
            ERROR_FILE_TOO_BIG -> "file" to "This file is over 2 GB and its app does not tell Android its size. Send it from the Files app instead."
            ERROR_SAVE -> "file" to "Android could not save the certificate to Downloads. Free some space and try again."
            else -> if (e is android.content.ActivityNotFoundException) "unavailable" to "No app on this phone can open this file." else null
        }
    }

    /** An unexpected exception, reported by the core: its JSON error names the step and the reference it was reported with. */
    private fun platformFailure(method: String, e: Exception): Triple<String, String, String?> =
        runCatching { CoreHolder.current()?.platformFailure(method, e.javaClass.simpleName) }.getOrNull()?.let(::parseCoreError)
            ?: Triple("internal", GENERIC, null)

    private companion object {
        const val REQUEST_PICK = 4101
        const val REQUEST_VPN = 4102
        const val REQUEST_NOTIFICATIONS = 4103
        const val REQUEST_STORAGE = 4104
        const val NO_HOLD = -1
        const val REQUEST_FOLDER = 4105
        const val ERROR_NOT_STARTED = AccountSteps.NOT_STARTED
        const val ERROR_FILE_OPEN = "file open"
        const val ERROR_INBOX_GONE = "inbox gone"
        const val ERROR_RISKY = "risky type"
        const val ERROR_FILE_TOO_BIG = "file too big"
        const val MAX_COPY = 2L shl 30
        const val MAX_PHOTOS = 10
        const val THUMBNAIL_PX = 256
        const val UI_WAIT_SECONDS = 10L
        const val MAX_SHARED_TEXT = 4096
        const val ERROR_SAVE = "save failed"
    }
}

/** The kinds a viewer renders without running anything; the sender chose the name and so the type. */
internal fun safeToOpen(type: String): Boolean =
    type == "application/pdf" || type == "text/plain" || type.startsWith("video/") || type.startsWith("audio/") ||
        (type.startsWith("image/") && type != "image/svg+xml")

private const val GENERIC = "Something went wrong in Paperboat. Try again."

/** The core's JSON error {"code","message","reference"?} as code, sentence and reference (null when absent), or null when text is not one. */
internal fun parseCoreError(text: String): Triple<String, String, String?>? =
    runCatching { JSONObject(text) }.getOrNull()?.let {
        Triple(it.optString("code", "internal"), it.optString("message", GENERIC), it.optString("reference").ifEmpty { null })
    }
