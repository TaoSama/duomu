package io.github.taosama.duomu.sync

import androidx.work.ExistingWorkPolicy
import io.github.taosama.duomu.data.HubCredentials
import io.github.taosama.duomu.data.observeStateDialogs
import io.github.taosama.duomu.data.observeSuperWorkers
import io.github.taosama.duomu.notification.decisionHeadline
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.Deferred
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withTimeoutOrNull
import org.json.JSONArray
import org.json.JSONObject
import java.security.MessageDigest
import java.time.Instant
import java.util.HexFormat

internal class PairedSession(val credentials: HubCredentials) {
    val scope: String = MessageDigest.getInstance("SHA-256")
        .digest((credentials.origin + "\n" + credentials.deviceId + "\n" + credentials.token).encodeToByteArray())
        .let { HexFormat.of().formatHex(it) }
    val versions = FeedVersions()
    var snapshot = CachedSnapshot(emptyMap(), null)
    var activeSchedule: Boolean? = null
    val checks = CheckInFlight()
    val settled = mutableSetOf<String>()
}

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

internal fun CompanionRuntime.ensureKeepAliveStarted(): Boolean {
    val session = paired.value
    return keepAlive.sync(
        keepAliveEnabled = notifications.settings.value.keepAliveEnabled,
        paired = session != null,
        scheduleOnFailure = true,
        scope = session?.scope,
    )
}

internal suspend fun CompanionRuntime.retryKeepAliveAndAwait(
    timeoutMillis: Long = KEEPALIVE_PROMOTION_TIMEOUT_MILLIS,
): Boolean {
    val session = paired.value
    return keepAlive.startAndAwaitForeground(
        keepAliveEnabled = notifications.settings.value.keepAliveEnabled,
        paired = session != null,
        scope = session?.scope,
        timeoutMillis = timeoutMillis,
        ownedByRetryWorker = true,
    )
}

internal fun CompanionRuntime.onKeepAliveStartRejected() {
    SyncWork.scheduleKeepAliveRetry(context, ExistingWorkPolicy.KEEP)
    paired.value?.let { work.queue(it.scope) }
}

internal fun CompanionRuntime.wakeReconnect() {
    reconnectWakeGeneration.incrementAndGet()
    backoffWakeup.getAndSet(null)?.complete(Unit)
}

internal suspend fun CompanionRuntime.awaitReconnectBackoff(
    delayMillis: Long,
    sinceGeneration: Long = reconnectWakeGeneration.get(),
): Boolean {
    if (reconnectWakeGeneration.get() != sinceGeneration) return true
    val wake = CompletableDeferred<Unit>()
    backoffWakeup.set(wake)
    return try {
        // Re-check after publishing the waiter so a foreground event arriving between failure
        // handling and waiter registration can never be lost.
        if (reconnectWakeGeneration.get() != sinceGeneration) return true
        withTimeoutOrNull(delayMillis) {
            wake.await()
            true
        } ?: false
    } finally {
        backoffWakeup.compareAndSet(wake, null)
    }
}
