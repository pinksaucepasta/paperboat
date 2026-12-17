package cloud.paperboat.app.core

import android.app.Activity
import android.content.Intent
import android.net.Uri
import android.os.Bundle

/**
 * The browser side of sign-in, as tailscale-android's MainActivity.login (MainActivity.kt:476-515): the sign-in page
 * opens in a Custom Tab, which stays in this app's task, and once the sign-in is approved the app comes back to the
 * front over it. A browser without Custom Tabs (Android TV) opens the page as usual; the user comes back by hand.
 */
object SignInBrowser {
    // The Custom Tabs protocol is this one extra (androidx.browser's CustomTabsIntent sets it); no library needed.
    private const val EXTRA_SESSION = "android.support.customtabs.extra.SESSION"

    /** The intent `browser.open` starts: a Custom Tab for the sign-in page, the browser for every other link. */
    fun open(uri: Uri, signIn: Boolean): Intent {
        val intent = Intent(Intent.ACTION_VIEW, uri).addCategory(Intent.CATEGORY_BROWSABLE)
        if (signIn) intent.putExtras(Bundle().apply { putBinder(EXTRA_SESSION, null) })
        return intent
    }

    /** Brings [activity] back over the Custom Tab (CLEAR_TOP closes it; singleTop keeps the running Flutter UI). */
    fun backToApp(activity: Activity): Intent =
        Intent(activity, activity.javaClass).addFlags(Intent.FLAG_ACTIVITY_CLEAR_TOP or Intent.FLAG_ACTIVITY_SINGLE_TOP)
}
