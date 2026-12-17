package cloud.paperboat.app.terminal

import android.Manifest
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.media.AudioManager
import android.media.ToneGenerator
import android.os.Build
import android.os.Handler
import android.os.Looper
import android.os.VibrationEffect
import android.os.Vibrator
import android.os.VibratorManager
import androidx.core.app.NotificationCompat
import cloud.paperboat.app.R

/** What the person chose for the terminal bell (BEL, 0x07); ConnectBot's bell, bellVibrate, bellNotification and bellVolume. */
internal data class BellConfig(
  val sound: Boolean = false,
  val vibrate: Boolean = false,
  val notify: Boolean = false,
  val volume: Float = 0.25f
)

/**
 * Decides which BELs ring: a burst is one ring. Pure so a test can drive the clock.
 * There is no replay to skip. A first attach (and a gap after the host dropped output) is the host's serialized
 * screen, which holds no BEL (cli/internal/hostruntime/session/manager_attach.go BrowserScreenAttachment,
 * helper_websocket.go:324-340), and a reconnect replays only the output the device missed, so a BEL there is news.
 */
internal class BellGate(private val minGapMs: Long = 1000) {
  private var lastRing = Long.MIN_VALUE

  @Synchronized fun ring(now: Long): Boolean {
    if (lastRing != Long.MIN_VALUE && now - lastRing < minGapMs) return false
    lastRing = now
    return true
  }
}

/** Plays the bell the way the person chose: a beep, a buzz, a notification when the terminal is not on screen. */
internal object TerminalAlerts {
  private const val CHANNEL = "terminal_bell"
  private const val BEEP_MS = 150
  private const val BUZZ_MS = 150L

  @Volatile var config = BellConfig()

  /** Tells the Dart side to show a terminal; set by [TerminalPlugin] for the engine that is alive. */
  @Volatile var opener: ((handle: String) -> Unit)? = null
  @Volatile private var app: Context? = null
  private val main = Handler(Looper.getMainLooper())

  fun attach(context: Context) {
    app = context.applicationContext
  }

  fun ring(handle: String, label: String, onScreen: Boolean) {
    val context = app ?: return
    val chosen = config
    if (chosen.sound) beep(chosen.volume)
    if (chosen.vibrate) buzz(context)
    if (chosen.notify && !onScreen) notify(context, handle, label)
  }

  /** A notification was tapped: show that terminal. */
  fun open(handle: String) {
    clear(handle)
    opener?.invoke(handle)
  }

  /** The terminal is on screen again: its notification has been seen. */
  fun clear(handle: String) {
    val context = app ?: return
    (context.getSystemService(Context.NOTIFICATION_SERVICE) as? NotificationManager)?.cancel(handle, 0)
  }

  private fun beep(volume: Float) {
    val percent = (volume.coerceIn(0f, 1f) * 100).toInt()
    if (percent == 0) return
    val tone = try { ToneGenerator(AudioManager.STREAM_NOTIFICATION, percent) } catch (_: RuntimeException) { return }
    tone.startTone(ToneGenerator.TONE_PROP_BEEP, BEEP_MS)
    main.postDelayed({ tone.release() }, BEEP_MS * 2L)
  }

  private fun buzz(context: Context) {
    val vibrator = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
      (context.getSystemService(Context.VIBRATOR_MANAGER_SERVICE) as? VibratorManager)?.defaultVibrator
    } else {
      @Suppress("DEPRECATION")
      context.getSystemService(Context.VIBRATOR_SERVICE) as? Vibrator
    }
    vibrator?.vibrate(VibrationEffect.createOneShot(BUZZ_MS, VibrationEffect.DEFAULT_AMPLITUDE))
  }

  private fun notify(context: Context, handle: String, label: String) {
    if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU &&
      context.checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED
    ) {
      return
    }
    val manager = context.getSystemService(Context.NOTIFICATION_SERVICE) as? NotificationManager ?: return
    manager.createNotificationChannel(
      NotificationChannel(CHANNEL, context.getString(R.string.terminal_bell_channel), NotificationManager.IMPORTANCE_DEFAULT),
    )
    // Tapping opens this terminal: the trampoline asks the app to show it, then brings the app forward.
    val open = PendingIntent.getActivity(
      context,
      handle.hashCode(),
      Intent(context, TerminalOpenActivity::class.java).putExtra(TerminalOpenActivity.EXTRA_HANDLE, handle),
      PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT,
    )
    val text = if (label.isEmpty()) context.getString(R.string.terminal_bell_text) else context.getString(R.string.terminal_bell_text_in, label)
    manager.notify(
      handle,
      0,
      NotificationCompat.Builder(context, CHANNEL)
        .setSmallIcon(R.drawable.ic_notification)
        .setContentTitle(context.getString(R.string.terminal_bell_title))
        .setContentText(text)
        .setContentIntent(open)
        .setAutoCancel(true)
        .setOnlyAlertOnce(true)
        .setCategory(NotificationCompat.CATEGORY_MESSAGE)
        .build(),
    )
  }
}
