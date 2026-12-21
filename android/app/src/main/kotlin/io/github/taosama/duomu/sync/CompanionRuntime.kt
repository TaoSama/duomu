package io.github.taosama.duomu.sync

import android.content.Context
import android.net.ConnectivityManager
import android.util.Log
import io.github.taosama.duomu.R
import io.github.taosama.duomu.data.CredentialStore
import io.github.taosama.duomu.data.Dashboard
import io.github.taosama.duomu.data.HubApi
import io.github.taosama.duomu.data.HubCredentials
import io.github.taosama.duomu.data.HubHttpException
import io.github.taosama.duomu.data.activeBlocked
import io.github.taosama.duomu.notification.LiveNotifications
import io.github.taosama.duomu.ui.Routes
import io.github.taosama.duomu.widget.updateMailboxWidgets
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.collectLatest
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.async
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeoutOrNull
import org.json.JSONObject
import java.io.IOException
import java.time.Duration
import java.time.Instant
import java.util.concurrent.atomic.AtomicLong
import java.util.concurrent.atomic.AtomicReference

enum class SyncStatus { UNPAIRED, CONNECTING, SYNCED, OFFLINE }

data class CompanionState(
    val dashboard: Dashboard = Dashboard(),
    val origin: String? = null,
    val status: SyncStatus = SyncStatus.UNPAIRED,
    val lastSyncAt: Instant? = null,
    val message: String? = null,
    val scopeKey: String? = null,
    val busy: Boolean = true,
    val decisionPhases: Map<String, DecisionPhase> = emptyMap(),
)

class CompanionRuntime(internal val context: Context, internal val api: HubApi = HubApi()) : KeepAliveRuntimeBinding {
    internal val appScope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
    internal val fetch = HubSnapshotSync(api)
    private val credentials = CredentialStore(context)
    private val cache = SnapshotCache(context)
    internal val auth = Mutex()
    internal val lock = Mutex()
    private val firstLoad = CompletableDeferred<Unit>()
    private val mutableState = MutableStateFlow(CompanionState())
    val state = mutableState.asStateFlow()
    internal val paired = MutableStateFlow<PairedSession?>(null)
    internal val visible = MutableStateFlow(false)
    private val surfaceChanges = MutableStateFlow(0L)
    private var surfaceTimer: Job? = null
    internal val work = SyncWork(context)
    private val refreshLock = Mutex()
    private val readSync = ReadSyncQueue(appScope) { runQueuedReadSync() }
    internal val foregroundRefresh = ForegroundDecisionRefresh(appScope)
    internal val superRead = SharedSuperRead(appScope) { session -> paired.value === session }
    internal val authRecheck = SessionAuthRecheck(appScope) { session -> paired.value === session }
    internal var unauthorizedRecheckDelayMillis: Long = SyncPolicy.UNAUTHORIZED_RECHECK_DELAY_MILLIS
    internal var overviewRecoveryFeedTimeoutMillis: Long = OVERVIEW_RECOVERY_FEED_TIMEOUT_MILLIS
    private val autoPickCursorStore = AutoPickCursorStore(context)
    internal val autoPickReceipts = AutoPickReceiptSyncer(api, autoPickCursorStore)
    internal val autoPickReceiptLock = Mutex()
    val notifications = LiveNotifications(context)
    internal val keepAlive = KeepAliveController(context, onStartRejected = ::onKeepAliveStartRejected)
    internal val keepAliveRunning = keepAlive.running
    internal val hubStreamScope = MutableStateFlow<String?>(null)
    internal val observedNetwork = MutableStateFlow<ObservedNetwork?>(null)
    internal val reconnectWakeGeneration = AtomicLong(0L)
    internal val backoffWakeup = AtomicReference<CompletableDeferred<Unit>?>(null)

    init {
        appScope.launch { restore() }
        appScope.launch {
            surfaceChanges.collectLatest {
                awaitReady()
                renderSurfaces()
            }
        }
        appScope.launch {
            notifications.settings.collect {
                refreshSurfaces()
                awaitReady()
                updateKeepAliveService()
            }
        }
        appScope.launch { keepAlive.running.collect { refreshSurfaces() } }
        appScope.launch {
            val foreground = combine(visible, keepAlive.running) { isVisible, running -> isVisible || running }
            observeForeground(context, foreground, paired)
        }
    }

    override val isReady: Boolean get() = firstLoad.isCompleted

    override fun shouldKeepAliveRunning() = paired.value != null && notifications.settings.value.keepAliveEnabled
    override fun keepAliveNotification() = notifications.keepAliveNotification()
    override fun onKeepAliveForegroundChanged(running: Boolean, attemptToken: Long?) =
        if (running) keepAlive.onForegroundEntered(attemptToken) else keepAlive.onForegroundStopped(attemptToken)

    override fun onKeepAliveStartFailed(attemptToken: Long?): Boolean = keepAlive.onForegroundStartFailed(attemptToken)

    override fun isCurrentKeepAliveAttempt(attemptToken: Long): Boolean = keepAlive.isCurrentAttempt(attemptToken)
    override fun canAcceptKeepAliveAttempt(attemptToken: Long): Boolean = keepAlive.canAcceptAttempt(attemptToken)

    private fun updateKeepAliveService() = ensureKeepAliveStarted()

    override suspend fun awaitReady() = firstLoad.await()

    private suspend fun restore() {
        val saved = try {
            credentials.load()
        } catch (error: Exception) {
            Log.w(TAG, "Could not restore the Hub credentials", error)
            null
        }
        lock.withLock {
            if (saved == null) {
                clearCache()
                work.cancelSyncWork()
                notifications.forgetSession()
                mutableState.value = CompanionState(busy = false)
                updateKeepAliveService()
            } else {
                val session = PairedSession(saved)
                session.snapshot = try {
                    cache.read(session.scope) ?: session.snapshot
                } catch (error: Exception) {
                    Log.w(TAG, "Could not restore the Hub snapshot", error)
                    clearCache()
                    session.snapshot
                }
                paired.value = session
                val online = context.getSystemService(ConnectivityManager::class.java)?.activeNetwork != null
                publish(session, if (online) SyncStatus.CONNECTING else SyncStatus.OFFLINE)
            }
            firstLoad.complete(Unit)
            refreshSurfaces()
            updateKeepAliveService()
        }
    }

    suspend fun pair(origin: String, code: String, name: String) = withContext(Dispatchers.IO) {
        awaitReady()
        auth.withLock {
            check(paired.value == null) { context.getString(R.string.runtime_pair_already_connected) }
            lock.withLock { mutableState.value = CompanionState(busy = true) }
            try {
                val result = api.pair(origin, code, name)
                lock.withLock {
                    credentials.save(result)
                    clearCache()
                    val session = PairedSession(result)
                    paired.value = session
                    publish(session, SyncStatus.CONNECTING)
                    work.queue(session.scope)
                }
            } finally {
                withContext(NonCancellable) {
                    lock.withLock {
                        mutableState.value = mutableState.value.copy(busy = false)
                        refreshSurfaces()
                        updateKeepAliveService()
                    }
                }
            }
        }
    }

    suspend fun unpair(localOnly: Boolean = false) = withContext(Dispatchers.IO) {
        awaitReady()
        auth.withLock {
            val session = paired.value ?: return@withLock
            if (!localOnly) {
                try {
                    api.revoke(session.credentials)
                } catch (error: HubHttpException) {
                    if (error.status != 401 && error.status != 404) throw error
                }
            }
            invalidate(
                session,
                context.getString(if (localOnly) R.string.runtime_unpaired_local else R.string.runtime_unpaired),
            )
        }
    }

    fun setForeground(isVisible: Boolean) {
        val becameVisible = isVisible && !visible.value
        visible.value = isVisible
        if (isVisible) refreshSurfaces()
        if (becameVisible) {
            wakeReconnect()
            paired.value?.let(::refreshDecisionsOnForeground)
        }
        if (isReady) updateKeepAliveService()
    }

    internal fun cancelReadSync() = readSync.cancel()

    fun requestSync() = readSync.request()

    private suspend fun runQueuedReadSync() {
        awaitReady()
        val session = paired.value ?: return
        lock.withLock { if (paired.value === session) mutableState.value = mutableState.value.copy(busy = true) }
        try {
            if (!refresh(session.scope) && paired.value === session) work.queue(session.scope)
        } finally {
            withContext(NonCancellable) {
                lock.withLock { if (paired.value === session) mutableState.value = mutableState.value.copy(busy = false) }
            }
        }
    }

    fun refreshSurfaces() {
        synchronized(surfaceChanges) { surfaceChanges.value += 1 }
    }

    internal suspend fun refresh(expectedScope: String): Boolean {
        awaitReady()
        return refreshLock.withLock {
            val session = paired.value?.takeIf { it.scope == expectedScope }
            if (session == null) {
                work.cancel(expectedScope)
                return@withLock true
            }
            try {
                if (state.value.status == SyncStatus.OFFLINE) api.rotateSyncTransport()
                val overview = nextVersion(session)
                val results = withTimeoutOrNull(36_000L) {
                    coroutineScope {
                        val overviewRead = async { fetch.readOverview(session.credentials) { scheduleAuthRecheck(session) } }
                        applyCore(session)
                        apply(session, overview, overviewRead.await())
                        val details = nextVersion(session)
                        withTimeoutOrNull(6_000L) {
                            apply(
                                session,
                                details,
                                fetch.readDetails(session.credentials, state.value.dashboard) { scheduleAuthRecheck(session) },
                            )
                        }
                        withTimeoutOrNull(AUTO_PICK_RECEIPT_REFRESH_TIMEOUT_MILLIS) { pollAutoPickReceipts(session) }
                    }
                    true
                } ?: false
                if (!results) markOffline(session)
                results
            } catch (error: IOException) {
                handleConnectionError(session, error)
            }
        }
    }

    internal suspend fun nextVersion(session: PairedSession): Long = lock.withLock { session.versions.start() }

    internal suspend fun apply(
        session: PairedSession,
        version: Long,
        payloads: Map<Feed, JSONObject>,
    ): Boolean = lock.withLock {
        if (paired.value !== session) return@withLock false
        val changes = payloads.filterKeys { session.versions.accepts(it, version) }
        if (changes.isEmpty()) return@withLock false
        save(session, session.snapshot.applyChanges(changes, session.settled, Instant.now()))
        val status = if (Feed.SUPER in changes || changes[Feed.STATE]?.optBoolean("ok") == true) {
            SyncStatus.SYNCED
        } else state.value.status
        publish(session, status)
        true
    }

    internal suspend fun markOffline(session: PairedSession) = lock.withLock {
        if (paired.value === session && mutableState.value.status != SyncStatus.OFFLINE) {
            publish(session, SyncStatus.OFFLINE)
            work.queue(session.scope)
        }
    }

    internal fun expireMessage(): String = context.getString(R.string.runtime_pair_expired)

    internal suspend fun handleConnectionError(session: PairedSession, error: IOException): Boolean {
        if (error is HubHttpException && error.status == 401) {
            if (paired.value !== session) return true
            return when (confirmSessionAuth(session)) {
                SessionAuthStatus.REVOKED -> {
                    invalidate(session, expireMessage())
                    true
                }
                SessionAuthStatus.VALID -> paired.value !== session
                SessionAuthStatus.UNREACHABLE -> {
                    if (paired.value !== session) return true
                    markOffline(session)
                    false
                }
            }
        }
        if (paired.value !== session) return true
        markOffline(session)
        return false
    }

    suspend fun acknowledge(id: String, expectedScope: String): DecisionResult = submit(DecisionAction(id), expectedScope)
    suspend fun decide(id: String, choice: String, expectedScope: String): DecisionResult = submit(DecisionAction(id, choice), expectedScope)
    suspend fun reply(id: String, text: String, expectedScope: String, delegated: Boolean = false): DecisionResult =
        text.trim().takeIf { it.isNotEmpty() }?.let { submit(DecisionAction(id, reply = it, delegated = delegated), expectedScope) } ?: DecisionResult.STILL_OPEN

    private suspend fun submit(action: DecisionAction, expectedScope: String): DecisionResult {
        awaitReady()
        val session = paired.value?.takeIf { it.scope == expectedScope } ?: return DecisionResult.SESSION_CHANGED
        if (Routes.decision(action.id) == null) return DecisionResult.CHANGED
        // Once accepted, a write must be reconciled even if its caller leaves the screen.
        return appScope.async { submitInSession(session, action) }.await()
    }

    private suspend fun submitInSession(session: PairedSession, action: DecisionAction): DecisionResult {
        val id = action.id
        val dashboard = lock.withLock {
            if (paired.value !== session) return DecisionResult.SESSION_CHANGED
            val current = state.value.dashboard
            val pending = current.pending.find { it.id == id } ?: return DecisionResult.ALREADY_CLOSED
            if (!action.matches(pending)) return DecisionResult.CHANGED
            if (!session.checks.begin(id)) return DecisionResult.IN_FLIGHT
            updateDecisionPhase(id, DecisionPhase.CHECKING)
            current
        }
        try {
            val protocol = CheckProtocol(
                readDecision = { api.decision(session.credentials, it) },
                refreshPending = { refreshPending(session, it) },
                postDecision = {
                    auth.withLock {
                        val current = lock.withLock {
                            (paired.value === session).also { valid ->
                                if (valid) updateDecisionPhase(id, DecisionPhase.SUBMITTING)
                            }
                        }
                        if (current) api.submitDecision(session.credentials, it.id, it.choice, it.trimmedReply)
                        current
                    }
                },
                isCurrent = { paired.value === session },
            )
            val result = withTimeoutOrNull(DECISION_TIMEOUT_MILLIS) {
                protocol.run(action, SyncPolicy.checkIsFresh(Instant.now(), dashboard.pendingFetchedAt))
            } ?: DecisionResult.UNVERIFIED
            when (result) {
                DecisionResult.ACKNOWLEDGED, DecisionResult.CHOSEN, DecisionResult.REPLIED, DecisionResult.DELEGATED -> settle(session, id)
                DecisionResult.UNVERIFIED -> {
                    markOffline(session)
                    if (paired.value === session) work.queue(session.scope)
                }
                else -> Unit
            }
            return if (paired.value === session) result else DecisionResult.SESSION_CHANGED
        } catch (error: HubHttpException) {
            return if (handleConnectionError(session, error)) DecisionResult.SESSION_CHANGED else DecisionResult.UNVERIFIED
        } finally {
            withContext(NonCancellable) {
                lock.withLock {
                    session.checks.end(id)
                    if (paired.value === session) updateDecisionPhase(id, null)
                }
            }
        }
    }

    private fun updateDecisionPhase(id: String, phase: DecisionPhase?) {
        val state = mutableState.value
        val phases = if (phase == null) state.decisionPhases - id else state.decisionPhases + (id to phase)
        mutableState.value = state.copy(decisionPhases = phases)
    }

    private suspend fun settle(session: PairedSession, id: String) = lock.withLock {
        if (paired.value !== session) return@withLock
        session.settled.add(id)
        notifications.decisionFeedback.settle(session.scope, id)
        session.versions.accepts(Feed.SUPER, session.versions.start())
        val feeds = session.snapshot.feeds.toMutableMap()
        feeds[Feed.SUPER]?.let { previous ->
            feeds[Feed.SUPER] = previous.copy(payload = discardSettled(previous.payload, session.settled))
        }
        save(session, session.snapshot.copy(feeds = feeds))
        publish(session, SyncStatus.SYNCED)
        work.queue(session.scope)
    }

    internal suspend fun invalidate(session: PairedSession, text: String) = lock.withLock {
        if (paired.value !== session) return@withLock
        paired.value = null
        foregroundRefresh.cancel(session)
        superRead.cancel(session)
        authRecheck.cancel(session)
        var message = text
        try {
            credentials.clear()
        } catch (error: Exception) {
            Log.e(TAG, "Could not delete the Hub credentials", error)
            message = context.getString(R.string.runtime_unpair_credentials_failed)
        }
        clearCache()
        work.cancel(session.scope)
        notifications.forgetSession()
        autoPickCursorStore.clear()
        mutableState.value = CompanionState(message = message, busy = false)
        refreshSurfaces()
        updateKeepAliveService()
    }

    private fun save(session: PairedSession, snapshot: CachedSnapshot) {
        try {
            cache.write(session.scope, snapshot)
        } catch (error: IOException) {
            Log.w(TAG, "Could not persist the Hub snapshot", error)
        }
        session.snapshot = snapshot
    }

    private fun clearCache() {
        try {
            cache.clear()
        } catch (error: IOException) {
            Log.w(TAG, "Could not delete the Hub snapshot", error)
        }
    }

    private fun publish(session: PairedSession, status: SyncStatus) {
        val dashboard = session.snapshot.project()
        val previous = mutableState.value.takeIf { it.scopeKey == session.scope }
        mutableState.value = CompanionState(
            dashboard = dashboard,
            origin = session.credentials.origin,
            status = status,
            lastSyncAt = dashboard.pendingFetchedAt,
            scopeKey = session.scope,
            busy = previous?.busy ?: false,
            decisionPhases = previous?.decisionPhases.orEmpty(),
        )
        val active = dashboard.pending.isNotEmpty() || dashboard.activeBlocked.isNotEmpty() ||
            dashboard.leaders.any { it.active && it.parent.isBlank() } || dashboard.tasks.any { it.status == "work" }
        if (active != session.activeSchedule) {
            work.periodic(session.scope, active)
            session.activeSchedule = active
        }
        refreshSurfaces()
    }

    internal suspend fun renderSurfaces() {
        lock.withLock {
            val current = state.value
            val scope = current.scopeKey
            val deadline = if (scope == null) {
                notifications.clear()
                null
            } else {
                notifications.render(current.dashboard, scope, keepAlive.running.value, current.status == SyncStatus.OFFLINE)
            }
            surfaceTimer?.cancel()
            surfaceTimer = deadline?.let {
                appScope.launch {
                    delay(Duration.between(Instant.now(), it).toMillis().coerceAtLeast(100))
                    refreshSurfaces()
                }
            }
        }
        try {
            updateMailboxWidgets(context)
        } catch (error: CancellationException) {
            throw error
        } catch (error: Exception) {
            Log.w(TAG, "Could not update the widgets", error)
        }
    }

    private companion object {
        const val TAG = "DuomuSync"
        const val DECISION_TIMEOUT_MILLIS = 8_000L
    }
}
