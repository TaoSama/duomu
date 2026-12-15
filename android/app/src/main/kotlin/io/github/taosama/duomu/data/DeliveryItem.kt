package io.github.taosama.duomu.data

import org.json.JSONObject
import java.time.Instant

data class DeliveryItem(
    val status: String = "",
    val pull: DeliveryPull? = null,
    val branch: DeliveryBranch? = null,
    val change: DeliveryChange? = null,
    val artifacts: List<DeliveryArtifact> = emptyList(),
) {
    val currentArtifactCount: Int get() = artifacts.count { !it.old }

    val summary: String
        get() = when {
            pull != null && pull.number > 0 -> "PR #${pull.number} · ${pull.title}".trimEnd(' ', '·')
            branch != null -> branch.name
            change != null -> change.title
            else -> ""
        }
}

data class DeliveryPull(
    val url: String,
    val title: String,
    val number: Int,
    val repository: String,
    val status: String,
    val base: String,
    val headRef: String,
    val head: String,
    val files: Int,
    val additions: Int,
    val deletions: Int,
)

data class DeliveryBranch(val name: String, val sha: String, val title: String, val merged: String)
data class DeliveryChange(val title: String, val head: String, val base: String)

data class DeliveryArtifact(
    val path: String,
    val name: String,
    val kind: String,
    val version: String,
    val old: Boolean,
    val capturedAt: Instant?,
)

internal fun parseDelivery(payload: JSONObject): DeliveryItem = DeliveryItem(
    status = payload.string("status"),
    pull = payload.optJSONObject("pr")?.let {
        DeliveryPull(
            url = it.string("url"),
            title = it.string("title"),
            number = it.optInt("number"),
            repository = it.string("repository"),
            status = it.string("status"),
            base = it.string("base"),
            headRef = it.string("head_ref"),
            head = it.string("head"),
            files = it.optInt("files"),
            additions = it.optInt("additions"),
            deletions = it.optInt("deletions"),
        )
    },
    branch = payload.optJSONObject("branch")?.let {
        DeliveryBranch(it.string("name"), it.string("sha"), it.string("title"), it.string("merged"))
    },
    change = payload.optJSONObject("change")?.let {
        DeliveryChange(it.string("title"), it.string("head"), it.string("base"))
    },
    artifacts = payload.objects("artifacts").filter { it.string("path").isNotBlank() }.map {
        DeliveryArtifact(
            it.string("path"), it.string("name"), it.string("kind"), it.string("version"),
            it.optBoolean("old"), it.instant("captured"),
        )
    },
)
