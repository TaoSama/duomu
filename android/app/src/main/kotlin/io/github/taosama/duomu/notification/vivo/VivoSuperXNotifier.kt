package io.github.taosama.duomu.notification.vivo

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.graphics.drawable.Icon
import android.os.Bundle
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
 * Mirrors the primary Collie attention [Notice] onto a vivo SuperX island card.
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

    /** Monotonic operation/changedRecord tokens for create/update/end posts. */
    private val clock = SuperXCardClock()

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
    )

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
            endCard()
            activeTag = null
            lastCard = null
            return SuperXPublishOutcome.DEGRADED
        }
        when (throttle.evaluate(scope, isNewActivityBoundary = isNewActivityBoundary, now = now)) {
            SuperXThrottleDecision.HANDOFF_EXPIRED -> {
                endCard()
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
                    endCard()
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
            endCard()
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
            val lifecycle = clock.forTag(activeTag, tag)
            val card = LastCard(spec, notice.publicCopy(stale = false), cardClick, buttonIntents, capsuleBgColor)
            cardPoster(manager, buildCardNotification(card, lifecycle))
            activeTag = tag
            lastCard = card
            withdrawnTag = null
            throttle.recordPosted(scope, now)
            Log.i(
                VivoSuperX.LOG_TAG,
                "SuperX card posted tag=$tag pkg=${app.packageName} " +
                    "operation=${lifecycle.operation} record=${lifecycle.changedRecord} " +
                    "template=${if (spec.buttons.isNotEmpty()) VivoSuperX.TEMPLATE_BUTTONS else VivoSuperX.TEMPLATE_FOCUS} " +
                    "buttons=${spec.buttons.size} title=${spec.title}",
            )
            SuperXPublishOutcome.POSTED
        } catch (error: SecurityException) {
            Log.w(VivoSuperX.LOG_TAG, "SuperX notify rejected by permission", error)
            endCard()
            activeTag = null
            lastCard = null
            SuperXPublishOutcome.DEGRADED
        } catch (error: RuntimeException) {
            Log.w(VivoSuperX.LOG_TAG, "SuperX card build or post failed", error)
            endCard()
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
            endCard()
            activeTag = null
            lastCard = null
        } else if (supported) {
            cancelCarrier()
        }
    }

    /** Withdraw the mirrored card on a real idle boundary, allowing a fresh 8h session next time. */
    fun onIdleBoundary() {
        throttle.onIdleBoundary()
        if (activeTag != null || lastCard != null) {
            endCard()
            activeTag = null
            lastCard = null
        } else if (supported) {
            cancelCarrier()
        }
    }

    fun nextScheduledAt(scope: String, now: Instant = nowProvider()): Instant? =
        if (supported) throttle.nextScheduledAt(scope, now) else null

    fun isSessionExpiredOrDue(scope: String, now: Instant = nowProvider()): Boolean =
        supported && throttle.isExpiredOrDue(scope, now)

    /** Withdraw the mirrored card when its render tag leaves the desired set. */
    fun cancel(tag: String) {
        if (activeTag == tag) {
            endCard()
            activeTag = null
            lastCard = null
        }
    }

    fun isMirroring(tag: String): Boolean {
        if (activeTag != tag || !notificationChannelEnabled(manager, VivoSuperX.CHANNEL_ID)) return false
        return try {
            manager.activeNotifications.any { posted ->
                posted.tag == VivoSuperX.TAG && posted.id == VivoSuperX.NOTIFICATION_ID
            }
        } catch (error: RuntimeException) {
            Log.w(VivoSuperX.LOG_TAG, "Could not inspect the active SuperX card", error)
            false
        }
    }

    /** Withdraw the mirrored card unconditionally (unpair / permission loss / clear). */
    fun clear() {
        throttle.clearAll()
        endCard()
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
        .addExtras(buildExtras(card.spec, brandIcon, card.cardClick, card.buttonIntents, lifecycle, card.capsuleBgColor))
        .build()

    private fun endCard() {
        val card = lastCard
        if (card != null) {
            try {
                val lifecycle = clock.end()
                cardPoster(manager, buildCardNotification(card, lifecycle))
                Log.i(
                    VivoSuperX.LOG_TAG,
                    "SuperX card ended operation=${lifecycle.operation} record=${lifecycle.changedRecord}",
                )
            } catch (error: RuntimeException) {
                Log.w(VivoSuperX.LOG_TAG, "SuperX end post failed; cancelling carrier", error)
            }
        }
        cancelCarrier()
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

    /**
     * Assemble the full SuperX extras bundle. Field layout matches the protocol behaviour
     * verified on the target OriginOS 6 device: equal-length button icon list with nulls for
     * text-only buttons, and an explicit island.template equal to the top-level template
     * (otherwise tapping the capsule cannot resolve the expanded card and the island vanishes).
     */
    private fun buildExtras(
        spec: SuperXCardSpec,
        icon: Icon,
        cardClick: PendingIntent,
        buttonIntents: List<PendingIntent>,
        lifecycle: SuperXCardLifecycle,
        capsuleBgColor: Int,
    ): Bundle {
        val buttonCard = spec.buttons.isNotEmpty()
        val template = if (buttonCard) VivoSuperX.TEMPLATE_BUTTONS else VivoSuperX.TEMPLATE_FOCUS
        val p = VivoSuperX.PREFIX
        val islandPrefix = VivoSuperX.ISLAND_PREFIX

        val baseInfos = Bundle().apply {
            putParcelable(p + "baseInfos.icon", icon)
            putCharSequence(p + "baseInfos.title", spec.title)
            putCharSequence(p + "baseInfos.content", spec.content)
            if (buttonCard) putInt(p + "baseInfos.subInfo", BASE_SUB_INFO_NONE)
        }

        val infos = Bundle()
        if (buttonCard) {
            val buttonColors = ArrayList<Int>()
            val textColors = ArrayList<Int>()
            // The protocol indexes icon and text lists by position: text-only buttons occupy a
            // null icon slot. The element type must be nullable (Icon?) so add(null) compiles;
            // generic erasure keeps the null slot in the parceled ArrayList exactly like the
            // verified Java reference, and Bundle writes/reads null parcelables fine.
            val buttonIcons = ArrayList<Icon?>()
            spec.buttons.indices.forEach { index ->
                buttonColors.add(VivoSuperX.BUTTON_COLORS[index % VivoSuperX.BUTTON_COLORS.size])
                textColors.add(VivoSuperX.BUTTON_TEXT_COLOR)
                buttonIcons.add(null)
            }
            infos.putInt(p + "infos.btnType", VivoSuperX.BTN_TYPE_FILLED)
            infos.putStringArrayList(p + "infos.btnTextList", ArrayList(spec.buttons))
            infos.putParcelableArrayList(p + "infos.btnIconList", buttonIcons)
            infos.putIntegerArrayList(p + "infos.btnTextColorList", textColors)
            infos.putIntegerArrayList(p + "infos.btnColorList", buttonColors)
            infos.putParcelableArrayList(p + "infos.btnClickRespList", ArrayList(buttonIntents))
        } else {
            infos.putParcelable(p + "infos.dirIcon", icon)
            infos.putString(p + "infos.mainHighlightText", spec.highlight)
            infos.putString(p + "infos.mainNormalText", spec.normal)
            infos.putString(p + "infos.dirSubText", spec.sub)
            infos.putString(p + "infos.dirAssistText", spec.assist)
            infos.putInt(p + "infos.dirAssistType", ASSIST_TYPE_TEXT)
            // Template 5 compatibility fields.
            infos.putParcelable(p + "infos.navIcon", icon)
            infos.putString(p + "infos.navMsg", spec.sub)
        }

        val shortInfos = Bundle().apply {
            putParcelable(p + "shortInfos.icon", icon)
            putParcelable(p + "shortInfos.image", icon)
            putParcelable(p + "shortInfos.imageClickResp", cardClick)
            putString(p + "shortInfos.describeShort", spec.left)
            putString(p + "shortInfos.coreInfoShort", spec.right)
        }

        val capsule = Bundle().apply {
            putInt(p + "capsule.state", CAPSULE_STATE_NORMAL)
            putParcelable(p + "capsule.icon", icon)
            putString(p + "capsule.content", spec.right)
            putParcelable(p + "capsule.clickResp", cardClick)
        }

        val leftInfo = Bundle().apply {
            putParcelable(islandPrefix + "leftInfo.icon", icon)
            putCharSequence(islandPrefix + "leftInfo.content", spec.left)
        }
        val rightInfo = Bundle().apply {
            putCharSequence(islandPrefix + "rightInfo.capsuleContent", spec.right)
            putInt(islandPrefix + "rightInfo.capsuleBgColor", capsuleBgColor)
            putCharSequence(islandPrefix + "rightInfo.content", spec.right)
            putParcelable(islandPrefix + "rightInfo.icon", icon)
        }

        val eventInfo = """{"mode":"single","serviceCode":"$scene","source":"collie"}"""
        val island = Bundle().apply {
            putInt(islandPrefix + "leftTemplate", VivoSuperX.ISLAND_LEFT_ICON_TEXT)
            putBundle(islandPrefix + "leftInfo", leftInfo)
            putInt(islandPrefix + "rightTemplate", VivoSuperX.ISLAND_RIGHT_CAPSULE_TEXT)
            putBundle(islandPrefix + "rightInfo", rightInfo)
            putInt(islandPrefix + "islandClick", VivoSuperX.ISLAND_CLICK_SHOW_CARD)
            putParcelable(islandPrefix + "clickResp", cardClick)
            putInt(islandPrefix + "template", template)
            putBundle(islandPrefix + "baseInfos", baseInfos)
            putBundle(islandPrefix + "infos", infos)
            putInt(islandPrefix + "priority", ISLAND_PRIORITY)
            putInt(islandPrefix + "islandType", ISLAND_TYPE)
            putBoolean(islandPrefix + "forceShow", true)
            putBoolean(islandPrefix + "forceShowCard", false)
            putBoolean(islandPrefix + "dismissCard", false)
            putBoolean(islandPrefix + "showBarWhenCard", false)
            putString(islandPrefix + "landingInfo", """{"type":"app","pkn":"${app.packageName}"}""")
            putString(islandPrefix + "eventInfo", eventInfo)
            putString(islandPrefix + "callbackInfos", """{"serviceCodes":["$scene"]}""")
        }

        return Bundle().apply {
            putInt(p + "operation", lifecycle.operation)
            putBoolean(p + "showNotify", false)
            putInt(p + "template", template)
            putString(p + "scene", scene)
            putParcelable(p + "clickResp", cardClick)
            putBoolean(p + "sound", false)
            putBoolean(p + "disableInvertColor", true)
            putInt(p + "changedRecord", lifecycle.changedRecord)
            putInt(p + "displays", VivoSuperX.DISPLAY_BIT_STATUS_BAR)
            putBundle(p + "baseInfos", baseInfos)
            putBundle(p + "infos", infos)
            putBundle(p + "shortInfos", shortInfos)
            putBundle(p + "capsule", capsule)
            putBundle(p + "island", island)
            putString(p + "eventInfo", eventInfo)
        }
    }

    private companion object {
        const val BASE_SUB_INFO_NONE = 0
        const val ASSIST_TYPE_TEXT = 1
        const val CAPSULE_STATE_NORMAL = 1
        const val ISLAND_PRIORITY = 4
        const val ISLAND_TYPE = 2
    }
}
