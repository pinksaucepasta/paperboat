package cloud.paperboat.app.core

import android.content.Context
import android.content.SharedPreferences
import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyProperties
import android.util.Base64
import java.security.KeyStore
import javax.crypto.Cipher
import javax.crypto.KeyGenerator
import javax.crypto.SecretKey
import javax.crypto.spec.GCMParameterSpec

/**
 * The device's secret store: sign-in tokens, peer identity seeds and the WireGuard key, each sealed with an AES-256-GCM
 * key that never leaves the Android Keystore. Same shape as tailscale-android's encrypted state store
 * (~/ref/tailscale-android/libtailscale/store.go:11-16, backed by EncryptedSharedPreferences), without the deprecated
 * androidx.security wrapper. Values are never logged.
 */
class KeystoreSecrets(context: Context) {
    private val prefs: SharedPreferences = context.getSharedPreferences(PREFS, Context.MODE_PRIVATE)

    @Synchronized
    fun get(ref: String): String {
        val sealed = prefs.getString(ref, null) ?: return ""
        return try {
            val raw = Base64.decode(sealed, Base64.NO_WRAP)
            require(raw.size > IV_BYTES) { "stored secret is damaged" }
            val cipher = Cipher.getInstance(TRANSFORMATION)
            cipher.init(Cipher.DECRYPT_MODE, key(), GCMParameterSpec(TAG_BITS, raw, 0, IV_BYTES))
            cipher.updateAAD(ref.toByteArray(Charsets.UTF_8)) // a value moved to another ref does not open
            String(cipher.doFinal(raw, IV_BYTES, raw.size - IV_BYTES), Charsets.UTF_8)
        } catch (e: android.security.keystore.KeyPermanentlyInvalidatedException) {
            forget(ref) // the key is gone (lock screen removed or reset): this sign-in cannot come back
        } catch (e: javax.crypto.AEADBadTagException) {
            forget(ref) // damaged or moved value
        } catch (e: IllegalArgumentException) {
            forget(ref) // not Base64, or too short
        }
        // Any other GeneralSecurityException (Keystore busy or locked, not unlocked yet after boot; this includes
        // UnrecoverableKeyException, which Android also raises for a locked Keystore) is thrown: the core says
        // "secure storage is not ready" and keeps the sign-in for the next try.
    }

    private fun forget(ref: String): String {
        prefs.edit().remove(ref).apply()
        return "" // read as "not found": the core shows the device as signed out
    }

    @Synchronized
    fun set(ref: String, value: String) {
        val cipher = Cipher.getInstance(TRANSFORMATION)
        cipher.init(Cipher.ENCRYPT_MODE, key())
        cipher.updateAAD(ref.toByteArray(Charsets.UTF_8))
        val sealed = cipher.iv + cipher.doFinal(value.toByteArray(Charsets.UTF_8))
        check(prefs.edit().putString(ref, Base64.encodeToString(sealed, Base64.NO_WRAP)).commit()) { "secure storage write failed" }
    }

    @Synchronized
    fun delete(ref: String) {
        prefs.edit().remove(ref).commit()
    }

    /** Removes every secret and the key itself (sign-out). */
    @Synchronized
    fun wipe() {
        prefs.edit().clear().commit()
        KeyStore.getInstance(KEYSTORE).apply { load(null) }.deleteEntry(ALIAS)
    }

    private fun key(): SecretKey {
        val store = KeyStore.getInstance(KEYSTORE).apply { load(null) }
        (store.getEntry(ALIAS, null) as? KeyStore.SecretKeyEntry)?.let { return it.secretKey }
        val generator = KeyGenerator.getInstance(KeyProperties.KEY_ALGORITHM_AES, KEYSTORE)
        generator.init(
            KeyGenParameterSpec.Builder(ALIAS, KeyProperties.PURPOSE_ENCRYPT or KeyProperties.PURPOSE_DECRYPT)
                .setBlockModes(KeyProperties.BLOCK_MODE_GCM)
                .setEncryptionPaddings(KeyProperties.ENCRYPTION_PADDING_NONE)
                .setKeySize(256)
                .setRandomizedEncryptionRequired(true)
                .build(),
        )
        return generator.generateKey()
    }

    private companion object {
        const val KEYSTORE = "AndroidKeyStore"
        const val ALIAS = "paperboat-secrets-v1"
        const val PREFS = "paperboat_secrets"
        const val TRANSFORMATION = "AES/GCM/NoPadding"
        const val IV_BYTES = 12
        const val TAG_BITS = 128
    }
}
