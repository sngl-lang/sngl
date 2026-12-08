package PACKAGE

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

// sngl:store/secret's place on Android: a value encrypted with an AES-256-GCM
// key held in the AndroidKeyStore, its ciphertext kept in a SharedPreferences
// file named for the app ("sngl.secret.<service>"), keyed by slot. Nothing
// readable sits in plaintext, and the key never leaves the Keystore.
// MainActivity hands it the context the Keystore needs. A test build keeps
// secrets in memory instead (store._ephemeral folds true), so it never reaches
// this.
object SnglSecret {
    private const val KEYSTORE = "AndroidKeyStore"
    private const val KEY_ALIAS = "sngl.secret.key"
    private const val TAG_BITS = 128

    private var context: Context? = null

    fun init(c: Context) {
        context = c.applicationContext
    }

    fun available(service: String): Boolean = context != null

    private fun prefs(service: String): SharedPreferences? =
        context?.getSharedPreferences("sngl.secret.$service", Context.MODE_PRIVATE)

    private fun key(): SecretKey {
        val ks = KeyStore.getInstance(KEYSTORE).apply { load(null) }
        (ks.getEntry(KEY_ALIAS, null) as? KeyStore.SecretKeyEntry)?.let { return it.secretKey }
        val gen = KeyGenerator.getInstance(KeyProperties.KEY_ALGORITHM_AES, KEYSTORE)
        gen.init(
            KeyGenParameterSpec.Builder(
                KEY_ALIAS,
                KeyProperties.PURPOSE_ENCRYPT or KeyProperties.PURPOSE_DECRYPT,
            )
                .setBlockModes(KeyProperties.BLOCK_MODE_GCM)
                .setEncryptionPaddings(KeyProperties.ENCRYPTION_PADDING_NONE)
                .setKeySize(256)
                .build(),
        )
        return gen.generateKey()
    }

    fun load(service: String, slot: String): String {
        val stored = prefs(service)?.getString(slot, null) ?: return ""
        return try {
            val blob = Base64.decode(stored, Base64.NO_WRAP)
            val iv = blob.copyOfRange(0, 12)
            val body = blob.copyOfRange(12, blob.size)
            val cipher = Cipher.getInstance("AES/GCM/NoPadding")
            cipher.init(Cipher.DECRYPT_MODE, key(), GCMParameterSpec(TAG_BITS, iv))
            String(cipher.doFinal(body), Charsets.UTF_8)
        } catch (e: Exception) {
            ""
        }
    }

    fun save(service: String, slot: String, text: String) {
        val p = prefs(service) ?: return
        try {
            val cipher = Cipher.getInstance("AES/GCM/NoPadding")
            cipher.init(Cipher.ENCRYPT_MODE, key())
            val body = cipher.doFinal(text.toByteArray(Charsets.UTF_8))
            val blob = cipher.iv + body
            p.edit().putString(slot, Base64.encodeToString(blob, Base64.NO_WRAP)).apply()
        } catch (e: Exception) {
        }
    }

    fun forget(service: String, slot: String) {
        prefs(service)?.edit()?.remove(slot)?.apply()
    }
}
