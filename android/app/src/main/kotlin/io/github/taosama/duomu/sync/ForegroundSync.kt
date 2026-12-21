package io.github.taosama.duomu.sync

import android.content.Context
import android.net.ConnectivityManager
import android.net.Network
import android.net.NetworkCapabilities
import android.util.Log
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.channels.awaitClose
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.buffer
import kotlinx.coroutines.flow.callbackFlow
import kotlinx.coroutines.flow.collectLatest
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.drop
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.runningFold
import kotlinx.coroutines.launch
import kotlinx.coroutines.withTimeoutOrNull
import java.io.IOException
import kotlin.random.Random
import kotlin.time.TimeSource

private const val AUTH_RECHECK_MILLIS = 5 * 60_000L

internal data class ActiveNetwork(
    val network: Network,
    val validated: Boolean,
    val blocked: Boolean = false,
)

internal enum class ObservedNetwork { ABSENT, BLOCKED, UNVALIDATED, VALIDATED }

internal sealed interface NetworkEvent {
    data object InitialOffline : NetworkEvent
    data class Available(val network: Network) : NetworkEvent
    data class CapabilitiesChanged(val network: Network, val validated: Boolean) : NetworkEvent
    data class BlockedChanged(val network: Network, val blocked: Boolean) : NetworkEvent
    data class Lost(val network: Network) : NetworkEvent
}

/**
 * Sequential reducer for default-network callbacks. Callback parameters are the sole source of
 * truth (no synchronous ConnectivityManager queries), and stale events for superseded networks
 * are ignored.
 */
internal fun reduceNetworkState(current: ActiveNetwork?, event: NetworkEvent): ActiveNetwork? = when (event) {
    NetworkEvent.InitialOffline -> current
    is NetworkEvent.Available -> {
        if (current?.network == event.network) current
        else ActiveNetwork(event.network, validated = false, blocked = false)
    }
    is NetworkEvent.CapabilitiesChanged -> {
        if (current?.network != event.network) current
        else current.copy(validated = event.validated)
    }
    is NetworkEvent.BlockedChanged -> {
        if (current?.network != event.network) current
        else current.copy(blocked = event.blocked)
    }
    is NetworkEvent.Lost -> {
        if (current?.network == event.network) null else current
    }
}

internal suspend fun CompanionRuntime.observeForeground(
    context: Context,
    visible: Flow<Boolean>,
    paired: Flow<PairedSession?>,
) {
    var hadUsableNetwork: Boolean? = null
    combine(visible, paired, defaultNetwork(context)) { foreground, session, network ->
        observedNetwork.value = when {
            network == null -> ObservedNetwork.ABSENT
            network.blocked -> ObservedNetwork.BLOCKED
            network.validated -> ObservedNetwork.VALIDATED
            else -> ObservedNetwork.UNVALIDATED
        }
        session?.let { ForegroundConnection(it, foreground, network) }
    }.distinctUntilChanged().collectLatest { connection ->
        foregroundRefresh.cancelUnless(connection?.session)
        superRead.cancelUnless(connection?.session)
        authRecheck.cancelUnless(connection?.session)
        val usableNow = connection?.network != null && !connection.network.blocked
        val networkRecovered = hadUsableNetwork == false && usableNow
        hadUsableNetwork = usableNow
        if (connection == null) return@collectLatest
        if (!connection.visible) {
            if (networkRecovered && shouldKeepAliveRunning() && !keepAliveRunning.value) {
                ensureKeepAliveStarted()
            }
            return@collectLatest
        }
        api.rotateSyncTransport()
        cancelReadSync()
        if (!usableNow) {
            markOffline(connection.session)
        } else {
            stayConnected(connection.session)
        }
    }
}

private data class ForegroundConnection(
    val session: PairedSession,
    val visible: Boolean,
    val network: ActiveNetwork?,
)

internal fun defaultNetwork(context: Context): Flow<ActiveNetwork?> = callbackFlow {
    val manager = requireNotNull(context.getSystemService(ConnectivityManager::class.java))
    val callback = object : ConnectivityManager.NetworkCallback() {
        override fun onAvailable(network: Network) {
            trySend(NetworkEvent.Available(network))
        }

        override fun onCapabilitiesChanged(network: Network, networkCapabilities: NetworkCapabilities) {
            val validated = networkCapabilities.hasCapability(NetworkCapabilities.NET_CAPABILITY_VALIDATED)
            trySend(NetworkEvent.CapabilitiesChanged(network, validated))
        }

        override fun onBlockedStatusChanged(network: Network, blocked: Boolean) {
            trySend(NetworkEvent.BlockedChanged(network, blocked))
        }

        override fun onLost(network: Network) {
            trySend(NetworkEvent.Lost(network))
        }
    }
    val initial = manager.activeNetwork
    trySend(if (initial != null) NetworkEvent.Available(initial) else NetworkEvent.InitialOffline)
    manager.registerDefaultNetworkCallback(callback)
    if (initial != null && manager.activeNetwork == null) {
        trySend(NetworkEvent.Lost(initial))
    }
    awaitClose { manager.unregisterNetworkCallback(callback) }
}
    .buffer(Channel.UNLIMITED)
    .runningFold(null as ActiveNetwork?, ::reduceNetworkState)
    .drop(1)
    .distinctUntilChanged()

internal suspend fun CompanionRuntime.stayConnected(
    session: PairedSession,
    resyncCadence: DecisionResyncCadence = DecisionResyncCadence(),
) {
    val backoff = ReconnectBackoff()
    while (paired.value === session) {
        val window = TimeSource.Monotonic.markNow()
        val wakeGeneration = reconnectWakeGeneration.get()
        try {
            api.verifySession(session.credentials)
            requestSync()
            val sessionEnded = withTimeoutOrNull(AUTH_RECHECK_MILLIS) {
                coroutineScope {
                    var overviewJob: kotlinx.coroutines.Job? = null
                    val taskVersions = TaskVersionSync { feeds -> syncTasksAndCompleted(session, feeds) }
                    val taskJob = launch { taskVersions.run() }
                    val resyncJob = launch { resyncDecisions(session, resyncCadence) }
                    val streamJob = launch {
                        api.events(session.credentials).collect { event ->
                            hubStreamScope.value = session.scope
                            when (event.type) {
                                "super" -> {
                                    applyDecisions(
                                        session,
                                        nextVersion(session),
                                        projectPayload(Feed.SUPER, event.data),
                                        DecisionSource.STREAM,
                                    )
                                    // Settlement publishes a super frame; fetch the receipt so the
                                    // Toast follows the authoritative Hub outcome without blocking
                                    // the event stream.
                                    kickAutoPickReceiptPoll(session)
                                }
                                "state" -> apply(
                                    session,
                                    nextVersion(session),
                                    mapOf(Feed.STATE to projectPayload(Feed.STATE, event.data)),
                                )
                                "tasks-version" -> {
                                    taskVersions.onVersion(event.data.optString("version"))
                                }
                            }
                            if (event.type != "ping" && event.type != "tasks-version") {
                                if (overviewJob?.isActive != true) {
                                    overviewJob = this@coroutineScope.launch {
                                        delay(OVERVIEW_STEADY_INTERVAL_MILLIS)
                                        requestSync()
                                    }
                                }
                            }
                        }
                    }
                    val guardJob = launch {
                        paired.first { it !== session }
                        streamJob.cancel()
                    }
                    try {
                        streamJob.join()
                    } finally {
                        hubStreamScope.value = null
                        guardJob.cancel()
                        taskJob.cancel()
                        resyncJob.cancel()
                        overviewJob?.cancel()
                        streamJob.cancel()
                    }
                }
                if (paired.value !== session) return@withTimeoutOrNull true
                throw IOException("The Hub closed the event stream")
            }
            if (sessionEnded == true || paired.value !== session) return
            // Periodic authorization catches revocations on otherwise quiet streams.
            backoff.reset()
            continue
        } catch (error: IOException) {
            Log.i(SYNC_LOG_TAG, "Hub event stream disconnected: ${error.message}")
            if (handleConnectionError(session, error)) return
            // Evict any half-open pooled HTTP/2 connection left over from OS freeze or NAT drop.
            api.rotateSyncTransport()
        }
        val waitMillis = backoff.next(window.elapsedNow().inWholeMilliseconds, Random.nextDouble())
        if (awaitReconnectBackoff(waitMillis, sinceGeneration = wakeGeneration)) {
            backoff.reset()
        }
    }
}
