package io.github.taosama.duomu.sync

import android.content.Context
import android.util.AtomicFile
import org.json.JSONObject
import java.io.File
import java.io.FileNotFoundException
import java.io.IOException
import java.time.Instant

internal enum class Feed { SUPER, STATE, TASKS, COMPLETED, INBOX, TIMERS, ASKS, DELIVERIES }

internal data class Sample(val payload: JSONObject, val receivedAt: Instant)
internal data class CachedSnapshot(
    val feeds: Map<Feed, Sample>,
    val goodState: JSONObject?,
    val goodStateAt: Instant? = null,
)

internal class SnapshotCache(context: Context) {
    private val file = AtomicFile(File(context.noBackupFilesDir, "dashboard"))

    fun read(scope: String): CachedSnapshot? {
        val bytes = try {
            file.readFully()
        } catch (error: FileNotFoundException) {
            if (file.baseFile.exists()) throw error
            return null
        }
        val json = JSONObject(bytes.decodeToString())
        if (json.optString("scope") != scope) return null
        val data = json.getJSONObject("feeds")
        val feeds = buildMap {
            Feed.entries.forEach { feed ->
                val sample = data.optJSONObject(feed.name) ?: return@forEach
                put(feed, Sample(sample.getJSONObject("data"), Instant.parse(sample.getString("at"))))
            }
        }
        val goodStateAt = json.optString("goodStateAt").takeIf(String::isNotEmpty)?.let(Instant::parse)
        return CachedSnapshot(feeds, json.optJSONObject("goodState"), goodStateAt)
    }

    fun write(scope: String, snapshot: CachedSnapshot) {
        val data = JSONObject()
        snapshot.feeds.forEach { (feed, sample) ->
            data.put(feed.name, JSONObject().put("data", sample.payload).put("at", sample.receivedAt.toString()))
        }
        val bytes = JSONObject().put("scope", scope).put("feeds", data)
            .put("goodState", snapshot.goodState).put("goodStateAt", snapshot.goodStateAt?.toString()).toString().encodeToByteArray()
        val stream = file.startWrite()
        try {
            stream.write(bytes)
            file.finishWrite(stream)
        } catch (error: IOException) {
            file.failWrite(stream)
            throw error
        }
    }

    fun clear() {
        file.delete()
        if (file.baseFile.exists()) throw IOException("无法清除本机快照")
    }
}
