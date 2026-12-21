package io.github.taosama.duomu.notification.vivo

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.graphics.drawable.Icon
import android.util.Log
import io.github.taosama.duomu.R
import io.github.taosama.duomu.notification.Notice
import io.github.taosama.duomu.notification.NoticeCopy
import io.github.taosama.duomu.notification.NoticeKind
import io.github.taosama.duomu.notification.islandSubtitle
import io.github.taosama.duomu.notification.notificationButtons
import io.github.taosama.duomu.notification.notificationChannelEnabled
import io.github.taosama.duomu.notification.publicCopy
import io.github.taosama.duomu.notification.visibleCopy
import io.github.taosama.duomu.ui.Routes
import java.time.Instant

internal enum class SuperXPublishOutcome {
    /** Card posted (CREATE/UPDATE) to SuperX 4101 and actively hosted on the island. */
    POSTED,
    /** 4101 is still actively hosted, but inside the 10s throttle window (deferred flush scheduled). */
    THROTTLED,
    /** Supported vivo selfuse build degraded (8h ceiling handoff, scene rejected, or notify failed). */
    DEGRADED,
    /** Device/build does not support SuperX (Xiaomi, standard vivo build, AOSP). */
    UNSUPPORTED,
}

/**
 * Mirrors the primary Duomu attention [Notice] onto a vivo SuperX island card.
 *
 * This is a thin vendor adapter over the existing notification content and decision actions:
 * it never fetches data or talks to the Hub itself. [publishLive] is invoked from
 * `LiveNotifications`' render loop with the compact status capsule selected from the four web
 * aligned counters. When SuperX is unavailable (standard applicationId, pre-OriginOS-6 ROM,
 * or scene registration rejected) it returns false and the render loop skips the island surface;
 * the per-decision reminder cards and the four-counter keep-alive bar are published independently.
 * Card updates and withdrawal are driven by the same render diff that owns those notifications.
 *
 * The capability probe, the hidden scene-registration call and the binder post are constructor
 * seams with production defaults; unit tests inject recording fakes because the vivo framework
 * APIs do not exist under Robolectric.
 */
internal class VivoSuperXNotifier(
    private val context: Context,
    private val supportProbe: (Context) -> Boolean = ::defaultSuperXSupportProbe,
    private val sceneRegistrar: (NotificationManager, String) -> Boolean = ::registerSuperXScenes,
    private val cardPoster: (NotificationManager, Notification) -> Unit = { manager, notification ->
        manager.notify(VivoSuperX.TAG, VivoSuperX.NOTIFICATION_ID, notification)
    },
    private val throttle: SuperXThrottle = SuperXThrottle(context.applicationContext),
    private val nowProvider: () -> Instant = Instant::now,
    private val scene: String = defaultSuperXScene(context.applicationContext),
    private val cardStore: SuperXCardStore = SuperXCardStore(context.applicationContext),
) {

    private val app = context.applicationContext
    private val manager = requireNotNull(
        app.getSystemService(NotificationManager::class.java),
    ) { "NotificationManager unavailable" }

    private val brandIcon: Icon = Icon.createWithResource(app, R.mipmap.ic_collie)

    /**
     * One-shot capability gate for this process: configured selfuse package id + OriginOS generation.
     * The default probe spawns `getprop` on a selfuse build, so its result is cached for the
     * notifier's lifetime instead of re-probing on every card render.
     */
    internal val supported: Boolean by lazy { supportProbe(app) }

    /** Logical render tag of the card currently mirrored (the SuperX id itself is fixed). */
    private var activeTag: String? = null

    /**
     * Lazily opened monotonic clock: only initialized after [supported] passes on background
     * render/worker paths so Application startup and unsupported builds perform zero prefs I/O.
     */
    private val clock: SuperXCardClock by lazy { SuperXCardClock(cardStore) }

    /** Recipe of the last posted card, reused to emit the protocol END post with the same body. */
    private var lastCard: LastCard? = null

    /** Tag whose card was ended inside the 10s window; it falls back until the window flushes. */
    private var withdrawnTag: String? = null

    private data class LastCard(
        val spec: SuperXCardSpec,
        val publicCopy: NoticeCopy,
        val cardClick: PendingIntent,
        val buttonIntents: List<PendingIntent>,
        val capsuleBgColor: Int,
        val scope: String,
        val route: String,
    ) {
        val template: Int
            get() = if (spec.buttons.isNotEmpty()) VivoSuperX.TEMPLATE_BUTTONS else VivoSuperX.TEMPLATE_FOCUS

        fun toPersistedCard(app: Context): SuperXPersistedCard = SuperXPersistedCard(
            scope = scope,
            route = route,
            spec = spec,
            publicTitle = publicCopy.title.resolve(app),
            publicBody = publicCopy.body.resolve(app),
            capsuleBgColor = capsuleBgColor,
        )
    }

    /**
     * Build and post the SuperX mirror for [notice] bound to [scope].
     *
     * [capsule] is the compact island status text (e.g. `待确认 2`) produced from the same
     * web-aligned counters the home screen and keep-alive bar use. Respects the 10s throttle
     * window and the 8h continuous-session ceiling via [SuperXThrottle]. Inside the window the
     * card on screen stays only while [hostable]; otherwise it ends at once and the caller falls
     * back until the window flushes the new card.
     */
    fun publishLive(
        tag: String,
        notice: Notice,
        scope: String,
        capsule: String,
        runningMeta: String? = null,
        primaryGroupName: String? = null,
        hint: String? = null,
        isNewActivityBoundary: Boolean = false,
        hostable: Boolean = true,
        now: Instant = nowProvider(),
    ): SuperXPublishOutcome {
        if (!supported) return SuperXPublishOutcome.UNSUPPORTED
        ensureChannel()
        if (!notificationChannelEnabled(manager, VivoSuperX.CHANNEL_ID)) {
            endCard(canPostOrphan = false)
            activeTag = null
            lastCard = null
            return SuperXPublishOutcome.DEGRADED
        }
        when (throttle.evaluate(scope, isNewActivityBoundary = isNewActivityBoundary, now = now)) {
            SuperXThrottleDecision.HANDOFF_EXPIRED -> {
                endCard(canPostOrphan = true, scenesAlreadyRegistered = false)
                activeTag = null
                lastCard = null
                return SuperXPublishOutcome.DEGRADED
            }
            SuperXThrottleDecision.THROTTLED -> {
                if (activeTag == tag && lastCard != null) {
                    if (hostable) {
                        Log.i(VivoSuperX.LOG_TAG, "SuperX card kept until the update window flushes tag=$tag")
                        return SuperXPublishOutcome.THROTTLED
                    }
                    endCard(canPostOrphan = false)
                    activeTag = null
                    lastCard = null
                    withdrawnTag = tag
                }
                if (withdrawnTag == tag) return SuperXPublishOutcome.DEGRADED
                // No active card on screen yet; proceed to post once rather than leaving blank.
            }
            SuperXThrottleDecision.POST_NOW -> Unit
        }
        if (!sceneRegistrar(manager, app.packageName)) {
            // Preserve persisted skeleton & carrier so a subsequent render/withdraw can emit END
            // cleanly once scene registration succeeds again.
            activeTag = null
            lastCard = null
            return SuperXPublishOutcome.DEGRADED
        }
        return try {
            val buttons = notice.pending?.notificationButtons(
                ackLabel = app.getString(R.string.decision_acknowledged),
                openLabel = app.getString(R.string.decision_open),
            ).orEmpty()
            val buttonLabels = buttons.map { it.label }
            val copy = notice.visibleCopy(stale = false)
            val rawTitle = copy.title.resolve(app)
            val highlightTitle = if (notice.key == "running:groups") {
                val candidate = if (
                    !primaryGroupName.isNullOrBlank() &&
                    superXWidthUnits(rawTitle) > MAX_SUPERX_HIGHLIGHT_UNITS
                ) {
                    primaryGroupName
                } else {
                    rawTitle
                }
                capSuperXHighlight(candidate)
            } else {
                rawTitle
            }
            val subText = runningMeta ?: capsule
            val spec = buildSuperXCardSpec(
                title = rawTitle,
                body = notice.islandSubtitle().resolve(app),
                brand = app.getString(R.string.notification_brand),
                status = capsule,
                hint = hint ?: app.getString(R.string.notification_look),
                buttons = buttonLabels,
                highlightTitle = highlightTitle,
                subText = subText,
            )
            val capsuleBgColor = when (notice.kind) {
                NoticeKind.Decision -> VivoSuperX.CAPSULE_PENDING
                NoticeKind.Session -> VivoSuperX.CAPSULE_REPLY
                NoticeKind.Anomaly -> VivoSuperX.CAPSULE_ANOMALY
                else -> VivoSuperX.CAPSULE_BACKGROUND
            }
            val cardClick = Routes.pendingIntent(app, notice.route, scope)
            val buttonIntents = buttons.mapIndexed { index, button ->
                button.pendingIntent(
                    onSubmit = { action -> superXDecisionPendingIntent(app, scope, action, index) },
                    onOpen = { route -> Routes.pendingIntent(app, route, scope) },
                )
            }
            val publicCopy = notice.publicCopy(stale = false)
            val card = LastCard(spec, publicCopy, cardClick, buttonIntents, capsuleBgColor, scope, notice.route)
            val previousCard = lastCard
            if (activeTag == tag && previousCard != null && previousCard.template != card.template) {
                // OriginOS does not reliably mutate template 8 <-> 9 in place on UPDATE(1):
                // tear down the previous template with END(2) and open the new one with CREATE(0).
                val ended = endCard(canPostOrphan = false, scenesAlreadyRegistered = true)
                activeTag = null
                lastCard = null
                if (!ended) return SuperXPublishOutcome.DEGRADED
            } else if (activeTag == null && previousCard == null && hasOrphanCard()) {
                // Restarted process or in-place upgrade over an OriginOS-hosted card:
                // cleanly END the orphan with a strictly growing changedRecord before CREATE.
                val ended = endCard(canPostOrphan = true, scenesAlreadyRegistered = true)
                if (!ended) return SuperXPublishOutcome.DEGRADED
            }
            if (!syncSequenceFloor()) {
                Log.w(VivoSuperX.LOG_TAG, "SuperX post aborted: could not persist sequence floor")
                activeTag = null
                lastCard = null
                return SuperXPublishOutcome.DEGRADED
            }
            val persistedCard = card.toPersistedCard(app)
            val lifecycle = clock.forTag(activeTag, tag) { seq ->
                cardStore.commitHostedPost(seq, persistedCard)
            }
            if (lifecycle == null) {
                Log.w(VivoSuperX.LOG_TAG, "SuperX post aborted: sequence exhausted or storage commit failed")
                activeTag = null
                lastCard = null
                return SuperXPublishOutcome.DEGRADED
            }
            cardPoster(manager, buildCardNotification(card, lifecycle))
            activeTag = tag
            lastCard = card
            withdrawnTag = null
            throttle.recordPosted(scope, now)
            Log.i(
                VivoSuperX.LOG_TAG,
                "SuperX card posted tag=$tag pkg=${app.packageName} " +
                    "operation=${lifecycle.operation} record=${lifecycle.changedRecord} " +
                    "template=${card.template} buttons=${spec.buttons.size} title=${spec.title}",
            )
            SuperXPublishOutcome.POSTED
        } catch (error: SecurityException) {
            Log.w(VivoSuperX.LOG_TAG, "SuperX notify rejected by permission", error)
            activeTag = null
            lastCard = null
            SuperXPublishOutcome.DEGRADED
        } catch (error: RuntimeException) {
            Log.w(VivoSuperX.LOG_TAG, "SuperX card build or post failed", error)
            activeTag = null
            lastCard = null
            SuperXPublishOutcome.DEGRADED
        }
    }

    /**
     * Withdraw the mirrored card on a transient boundary (offline/stale) without resetting 8h. A
     * card ended inside the 10s window waits for the window like any other withdrawal.
     */
    fun withdrawTransient() {
        throttle.onTransientWithdraw()
        if (activeTag != null || lastCard != null) {
            withdrawnTag = activeTag
            endCard(canPostOrphan = false)
            activeTag = null
            lastCard = null
        } else if (supported) {
            endCard(canPostOrphan = true, scenesAlreadyRegistered = false)
        }
    }

    /** Withdraw the mirrored card on a real idle boundary, allowing a fresh 8h session next time. */
    fun onIdleBoundary() {
        throttle.onIdleBoundary()
        if (activeTag != null || lastCard != null) {
            endCard(canPostOrphan = false)
            activeTag = null
            lastCard = null
        } else if (supported) {
            endCard(canPostOrphan = true, scenesAlreadyRegistered = false)
        }
    }

    fun nextScheduledAt(scope: String, now: Instant = nowProvider()): Instant? =
        if (supported) throttle.nextScheduledAt(scope, now) else null

    fun isSessionExpiredOrDue(scope: String, now: Instant = nowProvider()): Boolean =
        supported && throttle.isExpiredOrDue(scope, now)

    /** Withdraw the mirrored card when its render tag leaves the desired set. */
    fun cancel(tag: String) {
        if (activeTag == tag) {
            endCard(canPostOrphan = false)
            activeTag = null
            lastCard = null
        }
    }

    fun isMirroring(tag: String): Boolean {
        if (activeTag != tag || !notificationChannelEnabled(manager, VivoSuperX.CHANNEL_ID)) return false
        return activeOrphanNotification() != null
    }

    /** Withdraw the mirrored card unconditionally (unpair / permission loss / clear). */
    fun clear() {
        throttle.clearAll()
        if (supported) {
            endCard(canPostOrphan = true, scenesAlreadyRegistered = false)
        }
        activeTag = null
        lastCard = null
        withdrawnTag = null
    }

    internal fun ensureChannel() {
        // Re-write name/description on every launch so localised labels stay current, matching
        // the ordinary notification channels; importance/visibility are fixed at creation.
        val channel = manager.getNotificationChannel(VivoSuperX.CHANNEL_ID)
            ?: NotificationChannel(
                VivoSuperX.CHANNEL_ID,
                app.getString(R.string.notification_superx_channel),
                NotificationManager.IMPORTANCE_HIGH,
            )
        channel.name = app.getString(R.string.notification_superx_channel)
        channel.description = app.getString(R.string.notification_superx_description)
        channel.lockscreenVisibility = Notification.VISIBILITY_PUBLIC
        manager.createNotificationChannel(channel)
    }

    /**
     * Build the carrier Notification for one lifecycle post. Create/update/end share the same
     * body assembly; only the lifecycle tokens differ.
     */
    private fun buildCardNotification(
        card: LastCard,
        lifecycle: SuperXCardLifecycle,
    ): Notification = Notification.Builder(app, VivoSuperX.CHANNEL_ID)
        .setSmallIcon(R.drawable.ic_collie_notification)
        .setContentTitle(card.publicCopy.title.resolve(app))
        .setContentText(card.publicCopy.body.resolve(app))
        .setContentIntent(card.cardClick)
        .setVisibility(Notification.VISIBILITY_PUBLIC)
        .setOngoing(true)
        .setOnlyAlertOnce(true)
        .addExtras(
            buildSuperXExtras(
                packageName = app.packageName,
                scene = scene,
                spec = card.spec,
                icon = brandIcon,
                cardClick = card.cardClick,
                buttonIntents = card.buttonIntents,
                lifecycle = lifecycle,
                capsuleBgColor = card.capsuleBgColor,
            ),
        )
        .build()

    private fun hasOrphanCard(): Boolean =
        supported && (
            cardStore.readHosted() != null ||
                activeOrphanNotification() != null ||
                cardStore.hasPendingHostedClear()
            )

    private fun activeOrphanNotification(): Notification? = try {
        manager.activeNotifications.firstOrNull { posted ->
            posted.tag == VivoSuperX.TAG && posted.id == VivoSuperX.NOTIFICATION_ID
        }?.notification
    } catch (error: RuntimeException) {
        Log.w(VivoSuperX.LOG_TAG, "Could not inspect the active SuperX card", error)
        null
    }

    private fun syncSequenceFloor(): Boolean {
        val persisted = cardStore.readSequence()
        val carrierRecord = activeOrphanNotification()?.let(::readOrphanChangedRecord) ?: 0
        return clock.raiseFloor(maxOf(persisted, carrierRecord))
    }

    private fun resolveOrphanEndCard(): LastCard? {
        if (!supported) return null
        val persisted = cardStore.readHosted()
        val orphan = if (persisted == null) activeOrphanNotification() else null
        val skeleton = persisted ?: orphan?.let { fallbackOrphanCard(app, it) } ?: return null
        val cardClick = Routes.pendingIntent(app, skeleton.route, skeleton.scope)
        val buttonIntents = List(skeleton.spec.buttons.size) { cardClick }
        return LastCard(
            spec = skeleton.spec,
            publicCopy = skeleton.toNoticeCopy(),
            cardClick = cardClick,
            buttonIntents = buttonIntents,
            capsuleBgColor = skeleton.capsuleBgColor,
            scope = skeleton.scope,
            route = skeleton.route,
        )
    }

    private fun endCard(
        canPostOrphan: Boolean = true,
        scenesAlreadyRegistered: Boolean = false,
    ): Boolean {
        if (!supported) return true
        if (lastCard == null && activeOrphanNotification() == null && cardStore.hasPendingHostedClear()) {
            // An earlier END in this process was already delivered and the carrier cancelled,
            // leaving only the persisted-skeleton clear unflushed to disk. Retry the flush
            // without emitting a duplicate END.
            return cardStore.clearHosted()
        }
        val card = lastCard ?: (if (canPostOrphan) resolveOrphanEndCard() else null) ?: return true
        ensureChannel()
        if (!scenesAlreadyRegistered && !sceneRegistrar(manager, app.packageName)) {
            Log.w(VivoSuperX.LOG_TAG, "SuperX end deferred: scene registration rejected")
            return false
        }
        if (!syncSequenceFloor()) {
            Log.w(VivoSuperX.LOG_TAG, "SuperX end aborted: could not persist sequence floor")
            return false
        }
        val persisted = card.toPersistedCard(app)
        val lifecycle = clock.end { seq -> cardStore.commitHostedPost(seq, persisted) }
        if (lifecycle == null) {
            Log.w(VivoSuperX.LOG_TAG, "SuperX end aborted: sequence exhausted or storage commit failed")
            return false
        }
        return try {
            cardPoster(manager, buildCardNotification(card, lifecycle))
            Log.i(
                VivoSuperX.LOG_TAG,
                "SuperX card ended operation=${lifecycle.operation} record=${lifecycle.changedRecord}",
            )
            cancelCarrier()
            val cleared = cardStore.clearHosted()
            if (!cleared) {
                Log.w(VivoSuperX.LOG_TAG, "SuperX end posted, but clearing hosted skeleton failed; retry pending")
            }
            cleared
        } catch (error: RuntimeException) {
            Log.w(VivoSuperX.LOG_TAG, "SuperX end post failed; keeping recovery state for retry", error)
            false
        }
    }

    private fun cancelCarrier() {
        try {
            // The system may rewrite the record tag to VIVO_SUPERX_TAG; cancel both forms.
            manager.cancel(VivoSuperX.TAG, VivoSuperX.NOTIFICATION_ID)
            manager.cancel(VivoSuperX.NOTIFICATION_ID)
        } catch (error: RuntimeException) {
            Log.w(VivoSuperX.LOG_TAG, "Could not cancel the SuperX card", error)
        }
    }
}
