package io.github.taosama.duomu.notification

import android.Manifest
import android.app.Notification
import android.app.NotificationManager
import android.content.Context
import android.content.pm.PackageManager
import android.service.notification.StatusBarNotification
import android.util.Log
import io.github.taosama.duomu.R
import io.github.taosama.duomu.data.Dashboard
import io.github.taosama.duomu.diagnostics.PhoneRom
import io.github.taosama.duomu.diagnostics.deviceRom
import io.github.taosama.duomu.notification.vivo.LEGACY_DECISION_FEEDBACK_CHANNEL
import io.github.taosama.duomu.notification.vivo.SuperXDecisionFeedback
import io.github.taosama.duomu.notification.vivo.SuperXPublishOutcome
import io.github.taosama.duomu.notification.vivo.VivoSuperX
import io.github.taosama.duomu.notification.vivo.VivoSuperXNotifier
import java.time.Duration
import java.time.Instant

internal const val LIVE_CHANNEL = "collie_activity"
internal const val REMINDER_CHANNEL = "collie_pending"
private const val LIVE_PREFIX = "collie-live/"
private const val REMINDER_PREFIX = "collie-pending/"
private const val NOTICE_ID = 1
private const val LOG_TAG = "DuomuNotifications"

data class NotificationPermissionStatus(
    val notificationsEnabled: Boolean,
    val keepAliveChannelVisible: Boolean,
    val reminderChannelVisible: Boolean,
    val liveChannelVisible: Boolean?,
    val superXChannelVisible: Boolean? = null,
    val supportsVivoLive: Boolean = false,
    val focusAllowed: Boolean? = null,
    /** ColorOS keeps promoted Live Updates behind a per-app switch that is off by default. */
    val promotionAllowed: Boolean? = null,
)

/**
 * Owns the Direction B Android notification surfaces (all existing channel IDs and importances
 * unchanged):
 * 1. Focus island carrier: vivo SuperX 4101 on selfuse OriginOS 6 builds, or Xiaomi `collie-live/<scope>`
 *    `BigTextStyle` when `canPromote` is true (withdrawn when probe fails, leaving no ordinary id=1).
 * 2. Independent native `BigTextStyle` reminders (`collie-pending/<digest>`) for pending decisions,
 *    active blocked replies, and vivo 10s-window / degraded new-anomaly fallbacks.
 * 3. Native ongoing id=2 sync notification (`Duomu 正在后台同步`), switching cleanly between compact
 *    single-line (when an island is active) and full `InboxStyle` (when falling back / handed off).
 */
class LiveNotifications internal constructor(
    context: Context,
    private val nowProvider: () -> Instant = Instant::now,
    private val superxIsland: VivoSuperXNotifier = VivoSuperXNotifier(context.applicationContext),
    private val canPromoteProvider: (NotificationManager) -> Boolean = StandardLiveNotification::canPromote,
    private val promotionAllowedProvider: (NotificationManager) -> Boolean = NotificationManager::canPostPromotedNotifications,
    private val focusAllowedProvider: (Context) -> Boolean? = ::queryXiaomiFocusAllowed,
    private val focusKeysProvider: (Context) -> Set<String>? = ::queryXiaomiFocusKeys,
    private val romProvider: () -> PhoneRom = ::deviceRom,
    private val stateEntered: StateEnteredStore = StateEnteredStore(context.applicationContext),
    private val scheduleFreshness: (String, Instant?, Instant) -> Unit = NotificationFreshnessWork(
        context.applicationContext,
    )::schedule,
    private val clearFreshness: () -> Unit = NotificationFreshnessWork(
        context.applicationContext,
    )::clear,
) {
    constructor(context: Context) : this(
        context = context,
        nowProvider = Instant::now,
        superxIsland = VivoSuperXNotifier(context.applicationContext),
    )

    private val app = context.applicationContext
    private val manager by lazy {
        requireNotNull(app.getSystemService(NotificationManager::class.java)).also(::createChannels)
    }
    private val preferences = NotificationPreferences(app)
    internal val decisionFeedback = SuperXDecisionFeedback(app, romProvider)
    private val lastPublished = mutableMapOf<String, Publication>()
    private var lastPrimaryBoundaryKey: String? = null

    @Volatile private var barState = KeepAliveBarState()

    private var lastBarSignature: BarSignature? = null
    private var observedPromotedLive: Boolean = false
    private val focusRecovery = FocusRecoveryGate()

    val settings = preferences.settings

    fun setLiveEnabled(enabled: Boolean) = preferences.setLiveEnabled(enabled)
    fun setLiveRunningEnabled(enabled: Boolean) = preferences.setLiveRunningEnabled(enabled)
    fun setRemindersEnabled(enabled: Boolean) = preferences.setRemindersEnabled(enabled)
    fun setKeepAliveEnabled(enabled: Boolean) = preferences.setKeepAliveEnabled(enabled)

    private fun useLargeBrandIcon(): Boolean {
        val rom = romProvider()
        // Obey #t23425: Xiaomi ordinary notifications keep the fixed App icon (no paw-less largeIcon).
        return rom != PhoneRom.HYPER_OS && rom != PhoneRom.MIUI
    }

    /** Current ongoing FGS notification before the first render lands. */
    fun keepAliveNotification(): Notification = barState.build(app, useLargeBrandIcon())

    internal val supportsVivoLive: Boolean get() = superxIsland.supported

    fun permissionStatus(): NotificationPermissionStatus = NotificationPermissionStatus(
        notificationsEnabled = hasPermission() && manager.areNotificationsEnabled(),
        keepAliveChannelVisible = notificationChannelEnabled(manager, KEEPALIVE_CHANNEL),
        reminderChannelVisible = notificationChannelEnabled(manager, REMINDER_CHANNEL),
        liveChannelVisible = notificationChannelVisibility(manager, LIVE_CHANNEL),
        superXChannelVisible = if (supportsVivoLive) {
            notificationChannelVisibility(manager, VivoSuperX.CHANNEL_ID)
        } else null,
        supportsVivoLive = supportsVivoLive,
        focusAllowed = if (romProvider().isXiaomi) focusAllowedProvider(app) else null,
        promotionAllowed = if (romProvider() == PhoneRom.COLOR_OS) promotionAllowedProvider(manager) else null,
    )

    @Synchronized
    fun render(
        snapshot: Dashboard,
        scope: String,
        keepAliveRunning: Boolean = false,
        offline: Boolean = false,
    ): Instant? {
        val dismissed = preferences.bind(scope)
        val permission = permissionStatus()
        if (!permission.notificationsEnabled) {
            clear()
            return null
        }

        val currentSettings = settings.value
        val now = nowProvider()
        if (!offline && isFresh(snapshot.pendingFetchedAt, now)) {
            decisionFeedback.reconcile(scope, snapshot.pending.mapTo(hashSetOf()) { it.id })
        }
        val counts = snapshot.notificationCounts(now, offline)
        val barActive = keepAliveRunning && currentSettings.keepAliveEnabled
        val anomalyEnteredAt = stateEntered.sync(scope, snapshot.anomalyKeys(), now)
        val remindersAllowed = currentSettings.remindersEnabled && permission.reminderChannelVisible

        val plan = noticePlan(
            snapshot = snapshot,
            settings = currentSettings.copy(remindersEnabled = remindersAllowed),
            now = now,
            anomalyEnteredAt = anomalyEnteredAt,
        ) { noticeDigest(it) in dismissed }

        val activeRecords = activeNoticeRecords()
        val active = activeRecords.keys
        val liveTag = LIVE_PREFIX + scope
        val activeLive = activeRecords[liveTag]
        val currentlyPromoted = activeLive != null &&
            (activeLive.notification.flags and Notification.FLAG_PROMOTED_ONGOING) != 0
        if (currentlyPromoted) observedPromotedLive = true

        val canPromote = canPromoteProvider(manager)
        val focusAllowed = focusAllowedProvider(app)
        val promoteLive = canPromote && romProvider() != PhoneRom.ORIGIN_OS && focusAllowed != false
        val focusKeys = if (focusAllowed == true) focusKeysProvider(app) else null
        val inFocusList = activeLive?.let { sbn -> focusKeys?.let { sbn.key in it } }
        if (inFocusList == true || focusAllowed == false) focusRecovery.reset()

        val selected = selectStatusCapsule(counts.values, plan.exclusiveAnomalies.size, counts.available)
        val capsule = selected.text(app, plan.totalAnomalyCount)

        // Step 1: Host island surface first so id=2 knows whether an island is active and reminders
        // know whether vivo 4101 is inside its 10s throttle window or handed off.
        var islandHostingActive = false
        var vivoFallbackForAnomaly = false
        var focusRecoveryRetryAt: Instant? = null
        val desiredLive: Publication? = plan.primary
            ?.takeIf { !offline }
            ?.let { primary ->
                val running = primary.key == "running:groups"
                val shownPending = if (selected.tone == CapsuleTone.Pending) counts.values.pendingConfirm else 0
                val shownReply = when (selected.tone) {
                    CapsuleTone.Pending, CapsuleTone.Reply -> selected.count - shownPending
                    else -> 0
                }
                Publication(
                    notice = if (primary.kind.requiresAttention && shownPending + shownReply > 0) {
                        primary.copy(count = selected.count)
                    } else primary,
                    live = true,
                    promoted = promoteLive,
                    focusAllowed = focusAllowed,
                    capsule = capsule,
                    runningMeta = counts.join(app, RUNNING_META_FIELDS).takeIf { running },
                    shownFields = setOfNotNull(selected.field, CountField.REPLY.takeIf { shownReply > 0 }) +
                        (if (running) RUNNING_META_FIELDS.filter(counts::has) else emptyList()),
                    capsuleTone = selected.tone,
                    shownAnomalies = selected.tone.shownAnomalies(plan.exclusiveAnomalies.size, plan.totalAnomalyCount),
                    shownPending = shownPending,
                    shownReply = shownReply,
                    shownInProgress = if (selected.tone == CapsuleTone.Running || running) counts.values.inProgress else 0,
                )
            }

        if (desiredLive == null) {
            manager.cancel(liveTag, NOTICE_ID)
            lastPublished.remove(liveTag)
            observedPromotedLive = false
            focusRecovery.reset()
            if (!offline && plan.canWithdrawPrimary) {
                superxIsland.onIdleBoundary()
                lastPrimaryBoundaryKey = null
            } else {
                superxIsland.withdrawTransient()
            }
        } else {
            val previous = lastPublished[liveTag]
            val primary = desiredLive.notice
            val isNewBoundary = primary.kind in setOf(NoticeKind.Decision, NoticeKind.Session, NoticeKind.Anomaly) &&
                primary.key != lastPrimaryBoundaryKey
            val superxHint = primary.summaryTag(app)
            val superxOutcome = if (
                previous != null &&
                desiredLive.matchesRecentlyPublished(previous) &&
                superxIsland.isMirroring(liveTag) &&
                !superxIsland.isSessionExpiredOrDue(scope, now)
            ) {
                SuperXPublishOutcome.POSTED
            } else {
                superxIsland.publishLive(
                    tag = liveTag,
                    notice = primary,
                    scope = scope,
                    capsule = desiredLive.capsule,
                    runningMeta = desiredLive.runningMeta,
                    primaryGroupName = plan.groupSummary.groups.firstOrNull()?.name,
                    hint = superxHint,
                    isNewActivityBoundary = isNewBoundary,
                    hostable = previous?.canStayHosted(snapshot, counts, plan, now) == true,
                    now = now,
                )
            }
            when (superxOutcome) {
                SuperXPublishOutcome.POSTED, SuperXPublishOutcome.THROTTLED -> {
                    manager.cancel(liveTag, NOTICE_ID)
                    if (superxOutcome == SuperXPublishOutcome.POSTED) {
                        lastPublished[liveTag] = desiredLive
                    } else {
                        vivoFallbackForAnomaly = true
                    }
                    lastPrimaryBoundaryKey = primary.key
                    observedPromotedLive = false
                    focusRecovery.reset()
                    islandHostingActive = true
                }
                SuperXPublishOutcome.DEGRADED, SuperXPublishOutcome.UNSUPPORTED -> {
                    if (superxOutcome == SuperXPublishOutcome.DEGRADED) {
                        vivoFallbackForAnomaly = true
                    }
                    // OriginOS does not render standard Android 16 promoted id=1 as an island, and
                    // a degraded vivo 4101 (e.g. 8h handoff) hands off to id=2 InboxStyle whenever
                    // keep-alive id=2 is active. When keep-alive is off (!barActive), keep a
                    // non-promoted native BigTextStyle id=1 so running tasks remain visible.
                    val allowPromoted = superxOutcome == SuperXPublishOutcome.UNSUPPORTED && promoteLive
                    if (allowPromoted || !barActive) {
                        val lostObservedPromotion = allowPromoted &&
                            liveTag in active &&
                            desiredLive.focusAllowed == true &&
                            observedPromotedLive &&
                            !currentlyPromoted
                        val missingFromXiaomiFocus = allowPromoted && inFocusList == false && focusRecovery.canAttempt(now)
                        val focusRecovered = allowPromoted &&
                            desiredLive.focusAllowed == true &&
                            liveTag in active &&
                            (previous?.focusAllowed == false || lostObservedPromotion || missingFromXiaomiFocus)
                        val unchanged = !focusRecovered &&
                            previous != null &&
                            desiredLive.matchesRecentlyPublished(previous) &&
                            liveTag in active
                        if (!unchanged) {
                            val liveNotification = StandardLiveNotification.build(
                                context = app,
                                notice = primary,
                                scope = scope,
                                capsule = desiredLive.capsule,
                                runningMeta = desiredLive.runningMeta,
                                stale = false,
                                promoted = allowPromoted,
                                silent = focusRecovered || previous?.promoted == false,
                            )
                            if (focusRecovered) {
                                observedPromotedLive = false
                                focusRecovery.recordAttempt(now)
                                manager.cancel(liveTag, NOTICE_ID)
                            }
                            if (notify(liveTag, NOTICE_ID, liveNotification)) {
                                lastPublished[liveTag] = desiredLive
                                lastPrimaryBoundaryKey = primary.key
                            }
                        }
                        if (allowPromoted && inFocusList == false && !focusRecovery.canAttempt(now)) {
                            focusRecoveryRetryAt = focusRecovery.nextAllowedAt()?.takeIf { now.isBefore(it) }
                        }
                        islandHostingActive = allowPromoted &&
                            (liveTag in active || lastPublished[liveTag] == desiredLive)
                    } else {
                        // Probe failed / promotion disabled: withdraw id=1 completely so id=2
                        // upgrades to the full native InboxStyle without leaving a duplicate id=1.
                        manager.cancel(liveTag, NOTICE_ID)
                        lastPublished.remove(liveTag)
                        observedPromotedLive = false
                        focusRecovery.reset()
                    }
                }
            }
        }

        // Step 2: Independent native BigTextStyle reminders (including vivo 10s-window / degraded
        // fallback for new exclusive anomalies).
        val desiredReminders = buildMap<String, Publication> {
            plan.reminders.forEach { notice ->
                val tag = REMINDER_PREFIX + noticeDigest(scope + ":" + noticeDigest(notice.key))
                put(tag, Publication(notice = notice, live = false))
            }
            if (remindersAllowed && vivoFallbackForAnomaly && !offline) {
                plan.exclusiveAnomalies
                    .filter { noticeDigest(it.key) !in dismissed }
                    .forEach { anomaly ->
                        val tag = REMINDER_PREFIX + noticeDigest(scope + ":" + noticeDigest(anomaly.key))
                        put(tag, Publication(notice = anomaly, live = false))
                    }
            }
        }
        val activeReminderTags = active.filter { it.startsWith(REMINDER_PREFIX) }.toSet()
        val trackedReminderTags = lastPublished.keys.filter { it.startsWith(REMINDER_PREFIX) }.toSet()
        for (tag in (activeReminderTags + trackedReminderTags) - desiredReminders.keys) {
            manager.cancel(tag, NOTICE_ID)
            lastPublished.remove(tag)
        }
        val largeBrandIcon = useLargeBrandIcon()
        for ((tag, publication) in desiredReminders) {
            val previous = lastPublished[tag]
            if (previous != null && publication.matchesRecentlyPublished(previous) && tag in active) continue
            val timeout = publication.expiry?.let { Duration.between(now, it).toMillis() }
            if (timeout != null && timeout <= 0) continue
            val notification = DecisionNotificationViews.build(
                context = app,
                notice = publication.notice,
                scope = scope,
                timeoutMillis = timeout,
                deleteIntent = deleteIntent(app, scope, noticeDigest(publication.notice.key), publication.expiry),
                useLargeBrandIcon = largeBrandIcon,
            )
            if (notify(tag, NOTICE_ID, notification)) {
                lastPublished[tag] = publication
            }
        }

        // Step 3: Publish id=2 ongoing native sync notification LAST with exact islandHostingActive.
        val nextBar = KeepAliveBarState(
            counts = counts,
            offline = offline,
            expandedFallback = !islandHostingActive,
            groupSummary = plan.groupSummary,
            anomalyCount = plan.totalAnomalyCount,
            exclusiveAnomalyCount = plan.exclusiveAnomalies.size,
            scope = scope,
        )
        publishKeepAliveBar(nextBar, barActive, permission.keepAliveChannelVisible, largeBrandIcon)

        // Each shown count drops when its feed expires; a card kept through the SuperX window
        // must also be withdrawn when its own notice expires.
        val countsDeadline = counts.expiresAt?.takeIf { desiredLive != null || barActive }
        val hostedDeadline = lastPublished[liveTag]?.notice?.freshUntil
            ?.takeIf { it != plan.primary?.freshUntil && now.isBefore(it) && superxIsland.isMirroring(liveTag) }
        val superxDeadline = superxIsland.nextScheduledAt(scope, now)
        val nextChangeAt = listOfNotNull(
            plan.nextChangeAt, countsDeadline, hostedDeadline, superxDeadline, focusRecoveryRetryAt,
        ).minOrNull()
        scheduleFreshness(scope, nextChangeAt, now)
        return nextChangeAt
    }

    @Synchronized
    fun clear() {
        for (tag in activeNoticeRecords().keys + lastPublished.keys) manager.cancel(tag, NOTICE_ID)
        manager.cancel(KeepAliveNotificationViews.NOTIFICATION_ID)
        lastPublished.clear()
        lastBarSignature = null
        lastPrimaryBoundaryKey = null
        observedPromotedLive = false
        focusRecovery.reset()
        barState = KeepAliveBarState()
        clearFreshness()
        superxIsland.clear()
        stateEntered.clear()
        decisionFeedback.clear()
    }

    @Synchronized
    fun forgetSession() {
        clear()
        preferences.forgetSession()
    }

    private fun publishKeepAliveBar(
        state: KeepAliveBarState,
        active: Boolean,
        channelVisible: Boolean,
        useLargeBrandIcon: Boolean,
    ) {
        barState = state
        if (!active || !channelVisible) {
            manager.cancel(KeepAliveNotificationViews.NOTIFICATION_ID)
            lastBarSignature = null
            return
        }
        val signature = state.signature(app)
        if (signature == lastBarSignature) return
        // Only commit lastBarSignature after notify() actually succeeds.
        if (notify(null, KeepAliveNotificationViews.NOTIFICATION_ID, state.build(app, useLargeBrandIcon))) {
            lastBarSignature = signature
        }
    }

    private fun activeNoticeRecords(): Map<String, StatusBarNotification> = buildMap {
        manager.activeNotifications.forEach { posted ->
            val tag = posted.tag
            if (tag != null && posted.id == NOTICE_ID &&
                (tag.startsWith(LIVE_PREFIX) || tag.startsWith(REMINDER_PREFIX))
            ) {
                put(tag, posted)
            }
        }
    }

    private fun hasPermission() =
        app.checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) == PackageManager.PERMISSION_GRANTED

    private fun notify(tag: String?, id: Int, notification: Notification): Boolean {
        if (!hasPermission()) return false
        return try {
            manager.notify(tag, id, notification)
            true
        } catch (error: SecurityException) {
            Log.w(LOG_TAG, "Notification post rejected by permission", error)
            false
        }
    }

    private fun createChannels(manager: NotificationManager) {
        KeepAliveNotificationViews.ensureChannel(app)
        ensureLiveChannel(app, manager)
        ensureReminderChannel(app, manager)
        manager.deleteNotificationChannel(LEGACY_DECISION_FEEDBACK_CHANNEL)
        if (superxIsland.supported) superxIsland.ensureChannel()
    }
}

internal fun Notice.summaryTag(context: Context): String = context.getString(
    when (kind) {
        NoticeKind.Decision -> R.string.live_summary_pending
        NoticeKind.Session -> R.string.live_summary_reply
        NoticeKind.Anomaly -> R.string.live_summary_anomaly
        NoticeKind.Running, NoticeKind.LongTask -> R.string.live_summary_running
    },
)
