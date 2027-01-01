package cloud.paperboat.app.terminal

import android.Manifest
import android.app.Activity
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.os.Build
import android.os.Bundle
import androidx.core.app.NotificationCompat
import cloud.paperboat.app.R
import org.json.JSONArray
import org.json.JSONObject

/**
 * "Claude needs you": a notification for each terminal whose program waits for the person or finished long work. The core
 * tells all of them at each change (terminal.attention); one that was looked at anywhere is no longer among them.
 */
internal object TerminalNotices {
  private const val CHANNEL = "terminal_attention"
  private const val TAG = "attention:"
  private const val TOLD = "told"

  fun show(context: Context, terminals: JSONArray) {
    val manager = context.getSystemService(NotificationManager::class.java)
    val prefs = context.getSharedPreferences("terminal_notices", Context.MODE_PRIVATE)
    val now = (0 until terminals.length()).map { terminals.getJSONObject(it) }
    val ids = now.map { it.optString("id") }
    for (shown in manager.activeNotifications) {
      val id = shown.tag?.takeIf { it.startsWith(TAG) }?.removePrefix(TAG) ?: continue
      if (id !in ids) manager.cancel(shown.tag, 0)
    }
    // Kept over a restart of the app: one that was swiped away stays away.
    val told = prefs.getStringSet(TOLD, emptySet()).orEmpty()
    prefs.edit().putStringSet(TOLD, now.map(::key).toSet()).apply()
    if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU &&
      context.checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED
    ) {
      return
    }
    for (terminal in now) if (key(terminal) !in told) post(context, manager, terminal)
  }

  private fun key(terminal: JSONObject) = "${terminal.optString("id")} ${terminal.optLong("since")}"

  private fun post(context: Context, manager: NotificationManager, terminal: JSONObject) {
    manager.createNotificationChannel(
      NotificationChannel(CHANNEL, context.getString(R.string.terminal_attention_channel), NotificationManager.IMPORTANCE_HIGH),
    )
    val id = terminal.optString("id")
    val program = terminal.optString("program").ifEmpty { context.getString(R.string.terminal_attention_program) }
    val title = when (terminal.optString("state")) {
      "done" -> R.string.terminal_attention_done
      "failed" -> R.string.terminal_attention_failed
      else -> R.string.terminal_attention_needs
    }
    val where = "${terminal.optString("name")} · ${terminal.optString("machine")}"
    val message = terminal.optString("message")
    manager.notify(
      TAG + id,
      0,
      NotificationCompat.Builder(context, CHANNEL)
        .setSmallIcon(R.drawable.ic_notification)
        .setContentTitle(context.getString(title, program))
        .setContentText(where)
        .setStyle(NotificationCompat.BigTextStyle().bigText(if (message.isEmpty()) where else "$where\n$message"))
        .setContentIntent(AttentionOpenActivity.intent(context, terminal))
        .setAutoCancel(true)
        .setCategory(NotificationCompat.CATEGORY_MESSAGE)
        .build(),
    )
  }
}

/** What such a notification starts: it asks for the terminal, brings the app forward and is gone, as FilesOpenActivity. */
class AttentionOpenActivity : Activity() {
  override fun onCreate(savedInstanceState: Bundle?) {
    super.onCreate(savedInstanceState)
    wanted = KEYS.associateWith { intent.getStringExtra(it).orEmpty() }
    opener?.let(::ask)
    packageManager.getLaunchIntentForPackage(packageName)?.let { startActivity(it.addFlags(Intent.FLAG_ACTIVITY_REORDER_TO_FRONT)) }
    finish()
  }

  /** Main thread only. */
  companion object {
    private val KEYS = listOf("machineId", "id", "name", "workspace")
    private var wanted: Map<String, String>? = null

    /** The running app's way to show a terminal; null while it is not up. */
    var opener: ((Map<String, String>) -> Unit)? = null
      set(value) {
        field = value
        value?.let(::ask)
      }

    private fun ask(open: (Map<String, String>) -> Unit) {
      wanted?.let(open)
      wanted = null
    }

    internal fun intent(context: Context, terminal: JSONObject): PendingIntent {
      val intent = Intent(context, AttentionOpenActivity::class.java)
      for (key in KEYS) intent.putExtra(key, terminal.optString(key))
      return PendingIntent.getActivity(
        context, terminal.optString("id").hashCode(), intent, PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT,
      )
    }
  }
}
