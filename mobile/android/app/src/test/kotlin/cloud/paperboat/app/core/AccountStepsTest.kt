package cloud.paperboat.app.core

import org.junit.Assert.assertEquals
import org.junit.Assert.assertThrows
import org.junit.Test

class AccountStepsTest {
    private val steps = mutableListOf<String>()

    private fun signOut(result: () -> Any?, left: Int? = null) = AccountSteps.signOut(
        stopVpn = { steps += "stop vpn" },
        signOut = { steps += "sign out"; result() },
        reopen = { steps += "reopen"; "core" },
        accounts = { steps += "accounts"; left ?: error("unknown") },
        wipe = { steps += "wipe" },
    )

    @Test
    fun theLastAccountSignedOutWipesTheKeystore() {
        signOut({ mapOf("accounts" to 0) })
        assertEquals(listOf("stop vpn", "sign out", "reopen", "wipe"), steps)
    }

    @Test
    fun anotherAccountStillSignedInKeepsItsKeys() {
        val out = signOut({ mapOf("accounts" to 1, "message" to "server unreachable") })
        assertEquals(listOf("stop vpn", "sign out", "reopen"), steps)
        assertEquals(1, (out as Map<*, *>)["accounts"])
    }

    @Test
    fun aFailedSignOutAsksTheReopenedCoreAndRethrows() {
        assertThrows(IllegalStateException::class.java) { signOut({ throw IllegalStateException("x") }, left = 0) }
        assertEquals(listOf("stop vpn", "sign out", "reopen", "accounts", "wipe"), steps)
        steps.clear()
        assertThrows(IllegalStateException::class.java) { signOut({ throw IllegalStateException("x") }, left = 2) }
        assertEquals(listOf("stop vpn", "sign out", "reopen", "accounts"), steps)
    }

    @Test
    fun whenNobodyKnowsHowManyAreLeftTheKeysStay() {
        assertThrows(IllegalStateException::class.java) { signOut({ throw IllegalStateException("x") }) }
        assertEquals(listOf("stop vpn", "sign out", "reopen", "accounts"), steps)
    }

    @Test
    fun aReplyWithoutACountAsksTheReopenedCoreAndKeepsKeysItStillNeeds() {
        signOut({ null }, left = 1)
        assertEquals(listOf("stop vpn", "sign out", "reopen", "accounts"), steps)
    }

    @Test
    fun aKeystoreErrorDoesNotHideHowTheSignOutWent() {
        val out = AccountSteps.signOut({}, { mapOf("accounts" to 0) }, { "core" }, { 0 }, { throw IllegalStateException("keystore") })
        assertEquals(0, (out as Map<*, *>)["accounts"])
    }

    @Test
    fun aSwitchStopsTheVpnThenAnswersTheReopenedCoresState() {
        val state = AccountSteps.switch(
            stopVpn = { steps += "stop vpn" },
            switch = { steps += "switch" },
            reopen = { steps += "reopen"; "core B" },
            state = { steps += "state of $it"; mapOf("signedIn" to true) },
        )
        assertEquals(listOf("stop vpn", "switch", "reopen", "state of core B"), steps)
        assertEquals(mapOf("signedIn" to true), state)
    }

    @Test
    fun aRefusedSwitchKeepsTheCoreOpen() {
        assertThrows(IllegalStateException::class.java) {
            AccountSteps.switch({ steps += "stop vpn" }, { throw IllegalStateException("not_found") }, { steps += "reopen"; "c" }, { it })
        }
        assertEquals(listOf("stop vpn"), steps)
    }
}
