package cloud.paperboat.app.terminal

import android.app.Activity
import android.content.Intent
import android.os.Bundle

/**
 * What a bell notification starts: it tells the app which terminal to show, then brings the app forward and is gone.
 * (MainActivity is singleTop and FlutterActivity keeps its first intent, so an extra on the launch intent is never read.)
 */
class TerminalOpenActivity : Activity() {
  override fun onCreate(savedInstanceState: Bundle?) {
    super.onCreate(savedInstanceState)
    intent.getStringExtra(EXTRA_HANDLE)?.let(TerminalAlerts::open)
    packageManager.getLaunchIntentForPackage(packageName)?.let { startActivity(it.addFlags(Intent.FLAG_ACTIVITY_REORDER_TO_FRONT)) }
    finish()
  }

  companion object {
    const val EXTRA_HANDLE = "paperboat.terminal.handle"
  }
}
