package io.github.taosama.duomu.sync

import io.github.taosama.duomu.data.observeStateDialogs
import io.github.taosama.duomu.data.observeSuperWorkers
import io.github.taosama.duomu.notification.decisionHeadline
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Deferred
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.sync.withLock
import org.json.JSONArray
import org.json.JSONObject
import java.time.Instant

internal class CheckInFlight {
    private val ids = mutableSetOf<String>()
    fun begin(id: String) = ids.add(id)
    fun end(id: String) = ids.remove(id)
}

internal fun discardSettled(payload: JSONObject, ids: Set<String>): JSONObject {
    val pending = payload.optJSONArray("pending") ?: return payload
    if (ids.isEmpty()) return payload
    val remaining = JSONArray()
    for (index in 0 until pending.length()) {
        val item = pending.optJSONObject(index) ?: continue
        if (item.optString("id") !in ids) remaining.put(item)
    }
    return JSONObject(payload.toString()).put("pending", remaining)
}

internal fun CachedSnapshot.applyChanges(
    changes: Map<Feed, JSONObject>,
    settled: Set<String>,
    at: Instant,
): CachedSnapshot {
    val nextFeeds = feeds.toMutableMap()
    val previousSuper = feeds[Feed.SUPER]
    changes.forEach { (feed, payload) ->
        val value = if (feed == Feed.SUPER) {
            observeSuperWorkers(discardSettled(payload, settled), previousSuper?.payload, at, previousSuper?.receivedAt)
        } else {
            payload
        }
        nextFeeds[feed] = Sample(value, at)
    }
    val receivedGoodState = changes[Feed.STATE]?.takeIf { it.optBoolean("ok") }
    val newGoodStateAt = if (receivedGoodState != null) at else goodStateAt
    val stateToObserve = receivedGoodState ?: goodState?.takeIf { Feed.ASKS in changes || Feed.SUPER in changes }
    val superSample = nextFeeds[Feed.SUPER]
    val newGoodState = stateToObserve?.let {
        observeStateDialogs(
            it, goodState, changes[Feed.ASKS], at,
            superSample?.payload, superSample?.receivedAt, newGoodStateAt,
        )
    }
    return CachedSnapshot(nextFeeds, newGoodState ?: goodState, newGoodStateAt)
}

internal fun CompanionRuntime.decisionTitle(scope: String, id: String): String? =
    state.value.takeIf { it.scopeKey == scope }?.dashboard?.pending?.find { it.id == id }
        ?.let { decisionHeadline(it.summary, it.taskTitle, it.task) }

/**
 * Publish a SuperX tap result under the pairing lock, so unpairing (which clears feedback under
 * the same lock) cannot be overtaken by a result read for the old session.
 */
internal suspend fun CompanionRuntime.reportDecisionFeedback(
    scope: String,
    id: String,
    attempt: Long,
    result: DecisionResult?,
    title: String? = null,
) = lock.withLock {
    val resolvedTitle = title?.takeIf { it.isNotBlank() } ?: decisionTitle(scope, id)
    notifications.decisionFeedback.report(scope, id, attempt, result, paired.value?.scope, resolvedTitle)
}

internal fun CompanionRuntime.scheduleAuthRecheck(session: PairedSession) {
    if (paired.value !== session) return
    startAuthRecheck(session)
}

internal suspend fun CompanionRuntime.confirmSessionAuth(session: PairedSession): SessionAuthStatus {
    if (paired.value !== session) return SessionAuthStatus.REVOKED
    return try {
        startAuthRecheck(session).await()
    } catch (error: CancellationException) {
        currentCoroutineContext().ensureActive()
        if (paired.value !== session) SessionAuthStatus.REVOKED else throw error
    }
}

private fun CompanionRuntime.startAuthRecheck(session: PairedSession): Deferred<SessionAuthStatus> =
    authRecheck.start(
        session = session,
        check = {
            SyncPolicy.recheckSessionAuth(unauthorizedRecheckDelayMillis) {
                api.verifySession(session.credentials)
            }
        },
        onRevoked = {
            invalidate(session, expireMessage())
        },
        onUnreachable = {
            markOffline(session)
        },
    )
