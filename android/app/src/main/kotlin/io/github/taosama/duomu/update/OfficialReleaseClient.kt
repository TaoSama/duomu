package io.github.taosama.duomu.update

import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.withContext
import okhttp3.Interceptor
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.Response
import java.io.File
import java.io.FileOutputStream
import java.io.IOException
import java.util.Locale
import java.util.concurrent.TimeUnit

private const val MAX_CHECKSUM_BYTES = 64 * 1024L
private const val MAX_APK_BYTES = 200L * 1024L * 1024L
private const val MAX_REDIRECTS = 5
private val REDIRECT_CODES = setOf(301, 302, 303, 307, 308)
private val ALLOWED_HOSTS = setOf(
    "api.github.com",
    "github.com",
    "objects.githubusercontent.com",
    "release-assets.githubusercontent.com",
)

internal interface ReleaseDownloadClient {
    suspend fun fetchOfficialAndroidTagsJson(): String
    suspend fun fetchReleaseByTagJson(tag: String): String?
    suspend fun fetchChecksumText(url: String): String
    suspend fun downloadApk(
        url: String,
        destination: File,
        expectedSizeBytes: Long,
        onProgress: (downloadedBytes: Long, totalBytes: Long) -> Unit,
    )
}

internal class OfficialReleaseClient(
    baseClient: OkHttpClient = OkHttpClient(),
) : ReleaseDownloadClient {
    private val client: OkHttpClient = baseClient.newBuilder()
        .followRedirects(false)
        .followSslRedirects(false)
        .connectTimeout(15, TimeUnit.SECONDS)
        .readTimeout(30, TimeUnit.SECONDS)
        .addInterceptor(Interceptor(::followTrustedGitHubRedirects))
        .build()

    override suspend fun fetchOfficialAndroidTagsJson(): String = withContext(Dispatchers.IO) {
        val request = Request.Builder()
            .url(OFFICIAL_ANDROID_TAGS_API_URL)
            .header("Accept", "application/vnd.github+json")
            .header("User-Agent", "DuomuAndroid")
            .build()
        client.newCall(request).execute().use { response ->
            if (!response.isSuccessful) throw IOException("GitHub API HTTP ${response.code}")
            response.body?.string() ?: throw IOException("Empty GitHub API response")
        }
    }

    override suspend fun fetchReleaseByTagJson(tag: String): String? = withContext(Dispatchers.IO) {
        require(parseAndroidTag(tag) != null) { "Invalid official Android tag" }
        val request = Request.Builder()
            .url(officialReleaseByTagUrl(tag))
            .header("Accept", "application/vnd.github+json")
            .header("User-Agent", "DuomuAndroid")
            .build()
        client.newCall(request).execute().use { response ->
            if (response.code == 404) return@withContext null
            if (!response.isSuccessful) throw IOException("GitHub Release HTTP ${response.code}")
            response.body?.string() ?: throw IOException("Empty GitHub Release response")
        }
    }

    override suspend fun fetchChecksumText(url: String): String = withContext(Dispatchers.IO) {
        require(isTrustedAssetUrl(url)) { "Untrusted checksum URL" }
        val request = Request.Builder()
            .url(url)
            .header("User-Agent", "DuomuAndroid")
            .build()
        client.newCall(request).execute().use { response ->
            if (!response.isSuccessful) throw IOException("Checksum HTTP ${response.code}")
            val body = response.body ?: throw IOException("Empty checksum body")
            val contentLength = body.contentLength()
            if (contentLength > MAX_CHECKSUM_BYTES) throw IOException("Checksum file too large")
            val bytes = body.byteStream().use { input ->
                val buffer = ByteArray(MAX_CHECKSUM_BYTES.toInt() + 1)
                var total = 0
                while (total < buffer.size) {
                    val read = input.read(buffer, total, buffer.size - total)
                    if (read <= 0) break
                    total += read
                }
                if (total > MAX_CHECKSUM_BYTES) throw IOException("Checksum file too large")
                buffer.copyOf(total)
            }
            bytes.decodeToString()
        }
    }

    override suspend fun downloadApk(
        url: String,
        destination: File,
        expectedSizeBytes: Long,
        onProgress: (downloadedBytes: Long, totalBytes: Long) -> Unit,
    ) {
        require(isTrustedAssetUrl(url)) { "Untrusted APK URL" }
        withContext(Dispatchers.IO) {
            destination.parentFile?.mkdirs()
            val tempFile = File(destination.parentFile, "${destination.name}.part")
            val request = Request.Builder()
                .url(url)
                .header("User-Agent", "DuomuAndroid")
                .build()
            val call = client.newCall(request)
            try {
                call.execute().use { response ->
                    if (!response.isSuccessful) throw IOException("Download HTTP ${response.code}")
                    val body = response.body ?: throw IOException("Empty download body")
                    val reportedLength = body.contentLength().takeIf { it > 0L } ?: expectedSizeBytes
                    if (reportedLength > MAX_APK_BYTES) throw IOException("APK exceeds max allowed size")
                    var downloaded = 0L
                    var lastReported = 0L
                    onProgress(0L, reportedLength)
                    body.byteStream().use { input ->
                        FileOutputStream(tempFile).use { output ->
                            val buffer = ByteArray(32 * 1024)
                            while (true) {
                                currentCoroutineContext().ensureActive()
                                val read = input.read(buffer)
                                if (read <= 0) break
                                downloaded += read
                                if (downloaded > MAX_APK_BYTES) throw IOException("APK exceeds max allowed size")
                                output.write(buffer, 0, read)
                                if (downloaded - lastReported >= 64 * 1024L || downloaded == reportedLength) {
                                    lastReported = downloaded
                                    onProgress(downloaded, reportedLength)
                                }
                            }
                            output.fd.sync()
                        }
                    }
                    onProgress(downloaded, reportedLength.coerceAtLeast(downloaded))
                }
                if (destination.exists()) destination.delete()
                if (!tempFile.renameTo(destination)) {
                    throw IOException("Failed to finalize downloaded APK")
                }
            } catch (error: Throwable) {
                call.cancel()
                tempFile.delete()
                throw error
            }
        }
    }
}

private fun followTrustedGitHubRedirects(chain: Interceptor.Chain): Response {
    var request = chain.request()
    repeat(MAX_REDIRECTS) {
        val response = chain.proceed(request)
        val location = response.header("Location")
        if (response.code !in REDIRECT_CODES || location == null) return response
        response.close()
        val next = request.url.resolve(location)
            ?: throw IOException("Invalid redirect target")
        if (!next.isHttps || next.host.lowercase(Locale.ROOT) !in ALLOWED_HOSTS) {
            throw IOException("Blocked redirect to untrusted host")
        }
        request = request.newBuilder().url(next).build()
    }
    val response = chain.proceed(request)
    if (response.code !in REDIRECT_CODES) return response
    response.close()
    throw IOException("Too many redirects")
}
