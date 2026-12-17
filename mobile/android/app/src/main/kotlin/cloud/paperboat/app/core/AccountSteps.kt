package cloud.paperboat.app.core

/**
 * The order of signOut and account.switch (CONTRACT.md §1), apart from Android and Go so tests can follow it. Both
 * close the core and open it again on the account it moved to; the Keystore holds the keys of every account saved on
 * this device, so it is wiped only when none is left.
 */
internal object AccountSteps {
    /** Stops the VPN, signs out, reopens the core; wipes the Keystore only when no account is left. */
    fun <C> signOut(stopVpn: () -> Unit, signOut: () -> Any?, reopen: () -> C?, accounts: (C) -> Int, wipe: () -> Unit): Any? {
        stopVpn()
        val out = runCatching(signOut)
        val reopened = reopen()
        // A failed sign-out may still have removed the account: the reopened core says how many are left. Unknown
        // keeps the keys: wiping would sign out every other account.
        val result = out.getOrNull()
        val left = when {
            out.isSuccess && result == null -> 0 // a core with one account at a time answers null
            (result as? Map<*, *>)?.get("accounts") is Number -> ((result as Map<*, *>)["accounts"] as Number).toInt()
            else -> reopened?.let { runCatching { accounts(it) }.getOrNull() }
        }
        if (left == 0) wipe()
        return out.getOrThrow()
    }

    /** Stops the VPN (it served the old account), switches, and answers the reopened core's state. */
    fun <C> switch(stopVpn: () -> Unit, switch: () -> Unit, reopen: () -> C?, state: (C) -> Any?): Any? {
        stopVpn()
        switch()
        val reopened = reopen() ?: throw IllegalStateException(NOT_STARTED)
        return state(reopened)
    }

    const val NOT_STARTED = "core not started"
}
