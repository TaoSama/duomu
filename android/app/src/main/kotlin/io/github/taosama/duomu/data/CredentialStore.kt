package io.github.taosama.duomu.data

import android.content.Context
import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyProperties
import android.util.AtomicFile
import java.io.File
import java.io.FileNotFoundException
import java.io.IOException
import java.security.KeyStore
import javax.crypto.Cipher
import javax.crypto.KeyGenerator
import javax.crypto.SecretKey
import javax.crypto.spec.GCMParameterSpec
import org.json.JSONObject

class CredentialStore(context: Context) {
    private val file = AtomicFile(File(context.noBackupFilesDir, "hub-credential"))

    @Synchronized
    fun load(): HubCredentials? {
        val record = file.readFullyOrNull() ?: return null
        if (record.size <= HEADER_LENGTH || record[0] != VERSION) {
            throw IOException("配对凭证格式无效")
        }
        val key = existingKey(keyStore()) ?: throw IOException("配对凭证的密钥已失效")
        val cipher = Cipher.getInstance(CIPHER)
        cipher.init(Cipher.DECRYPT_MODE, key, GCMParameterSpec(TAG_BITS, record, 1, IV_LENGTH))
        val decoded = cipher.doFinal(record, HEADER_LENGTH, record.size - HEADER_LENGTH)
        val json = JSONObject(decoded.decodeToString())
        return HubCredentials(
            canonicalHubOrigin(json.getString("origin")),
            json.getString("device"),
            json.getString("token"),
        )
    }

    @Synchronized
    fun save(credentials: HubCredentials) {
        val stored = JSONObject()
            .put("origin", canonicalHubOrigin(credentials.origin))
            .put("device", credentials.deviceId)
            .put("token", credentials.token)
            .toString().encodeToByteArray()
        val key = existingKey(keyStore()) ?: newKey()
        val cipher = Cipher.getInstance(CIPHER)
        cipher.init(Cipher.ENCRYPT_MODE, key)
        val encrypted = cipher.doFinal(stored)
        check(cipher.iv.size == IV_LENGTH)
        val stream = file.startWrite()
        try {
            stream.write(VERSION.toInt())
            stream.write(cipher.iv)
            stream.write(encrypted)
            file.finishWrite(stream)
        } catch (error: IOException) {
            file.failWrite(stream)
            throw error
        }
    }

    @Synchronized
    fun clear() {
        // Remove the key first so an undeletable file cannot restore the pairing.
        try {
            keyStore().deleteEntry(KEY_ALIAS)
        } finally {
            file.delete()
        }
        if (file.baseFile.exists()) throw IOException("无法清除本机配对凭证文件")
    }

    private fun keyStore(): KeyStore = KeyStore.getInstance(KEYSTORE).apply { load(null) }

    private fun existingKey(store: KeyStore): SecretKey? = store.getKey(KEY_ALIAS, null) as? SecretKey

    private fun newKey(): SecretKey = KeyGenerator
        .getInstance(KeyProperties.KEY_ALGORITHM_AES, KEYSTORE)
        .apply {
            init(
                KeyGenParameterSpec.Builder(KEY_ALIAS, KeyProperties.PURPOSE_ENCRYPT or KeyProperties.PURPOSE_DECRYPT)
                    .setBlockModes(KeyProperties.BLOCK_MODE_GCM)
                    .setEncryptionPaddings(KeyProperties.ENCRYPTION_PADDING_NONE)
                    .setKeySize(256)
                    .build(),
            )
        }.generateKey()

    private companion object {
        const val CIPHER = "AES/GCM/NoPadding"
        const val KEYSTORE = "AndroidKeyStore"
        const val KEY_ALIAS = "collie.hub-credential"
        const val IV_LENGTH = 12
        const val HEADER_LENGTH = 1 + IV_LENGTH
        const val TAG_BITS = 128
        const val VERSION: Byte = 1
    }
}

internal fun AtomicFile.readFullyOrNull(): ByteArray? = try {
    readFully()
} catch (error: FileNotFoundException) {
    if (baseFile.exists()) throw error
    null
}
