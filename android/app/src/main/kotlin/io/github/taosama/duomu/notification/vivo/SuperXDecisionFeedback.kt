package io.github.taosama.duomu.notification.vivo

import android.Manifest
import android.app.Notification
import android.app.NotificationManager
import android.content.Context
import android.content.pm.PackageManager
import android.graphics.drawable.Icon
import android.os.Bundle
import android.util.Log
import io.github.taosama.duomu.R
import io.github.taosama.duomu.diagnostics.PhoneRom
import io.github.taosama.duomu.diagnostics.deviceRom
import io.github.taosama.duomu.notification.COUNT_SEPARATOR
import io.github.taosama.duomu.notification.REMINDER_CHANNEL
import io.github.taosama.duomu.notification.ensureReminderChannel
import io.github.taosama.duomu.notification.noticeDigest
import io.github.taosama.duomu.sync.DecisionResult
import io.github.taosama.duomu.ui.Routes
import java.time.Duration

/** Legacy v0.1.4 feedback channel removed on startup after merging into [REMINDER_CHANNEL]. */
internal const val LEGACY_DECISION_FEEDBACK_CHANNEL = "collie_decision_feedback"
internal val DECISION_FEEDBACK_TIMEOUT: Duration = Duration.ofMinutes(3)
private const val FEEDBACK_PREFIX = "collie-decision-feedback/"
private const val FEEDBACK_ID = 3
private const val EXTRA_FEEDBACK_SCOPE = "collie.feedback.scope"
private const val EXTRA_FEEDBACK_DECISION_ID = "collie.feedback.decisionId"
private const val EXTRA_FEEDBACK_REQUIRES_OPEN = "collie.feedback.requiresOpen"

/**
 * Native feedback for SuperX option taps whose result is not confirmed (`操作未确认`) or whose
 * decision was already closed (`这条确认已处理`). Tapping it opens the original decision.
 *
 * Posted on [REMINDER_CHANNEL] (`IMPORTANCE_DEFAULT`) with its own tag and id so the reminder
 * render diff does not touch it, auto-cancels after [DECISION_FEEDBACK_TIMEOUT], keeps lockscreen
 * copy redacted via `VISIBILITY_PRIVATE` + `publicVersion`, and auto-settles unconfirmed notices
 * when a fresh Hub snapshot confirms the decision closed elsewhere.
 */
internal class SuperXDecisionFeedback(
    context: Context,
    private val romProvider: () -> PhoneRom = ::deviceRom,
) {
    private val app = context.applicationContext
    private val manager by lazy { requireNotNull(app.getSystemService(NotificationManager::class.java)) }
    private var lastAttempt = 0L
    private val lastAttempts = mutableMapOf<String, Long>()

    @Synchronized
    fun begin(): Long = ++lastAttempt

    /** A submission for [id] succeeded or closed in [scope]; earlier failures may no longer show. */
    @Synchronized
    fun settle(scope: String, id: String) {
        val key = key(scope, id)
        lastAttempts[key] = lastAttempt
        manager.cancel(FEEDBACK_PREFIX + key, FEEDBACK_ID)
    }

    /**
     * Withdraw unconfirmed feedback notices whose decisions are no longer open in a fresh snapshot
     * (e.g. answered on another device), while leaving explicit already-closed notices until tapped
     * or timed out.
     */
    @Synchronized
    fun reconcile(scope: String, openDecisionIds: Set<String>) {
        val posted = try {
            manager.activeNotifications
        } catch (error: RuntimeException) {
            Log.w(VivoSuperX.LOG_TAG, "Could not inspect decision feedback notices", error)
            return
        }
        posted
            .filter { it.id == FEEDBACK_ID && it.tag?.startsWith(FEEDBACK_PREFIX) == true }
            .forEach { record ->
                val extras = record.notification.extras
                val postedScope = extras.getString(EXTRA_FEEDBACK_SCOPE)
                val id = extras.getString(EXTRA_FEEDBACK_DECISION_ID)
                val requiresOpen = extras.getBoolean(EXTRA_FEEDBACK_REQUIRES_OPEN, true)
                when {
                    postedScope != null && postedScope != scope -> manager.cancel(record.tag, FEEDBACK_ID)
                    requiresOpen && id != null && id !in openDecisionIds -> settle(scope, id)
                }
            }
    }

    /** [result] is null when the receiver stopped waiting or the submission failed. */
    @Synchronized
    fun report(
        scope: String,
        id: String,
        attempt: Long,
        result: DecisionResult?,
        currentScope: String?,
        decisionTitle: String? = null,
    ) {
        val titleRes = when (result) {
            null, DecisionResult.UNVERIFIED, DecisionResult.STILL_OPEN, DecisionResult.CHANGED ->
                R.string.decision_feedback_unconfirmed
            DecisionResult.ALREADY_CLOSED -> R.string.decision_already_closed
            else -> return
        }
        val key = key(scope, id)
        val route = Routes.decision(id)
        if (scope != currentScope || route == null || attempt <= (lastAttempts[key] ?: 0L)) return
        if (app.checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED) return
        ensureReminderChannel(app, manager)
        val title = app.getString(titleRes)
        val review = app.getString(R.string.decision_feedback_review)
        val cleanTitle = decisionTitle?.trim().orEmpty()
        val privateBody = if (cleanTitle.isNotEmpty()) "$cleanTitle$COUNT_SEPARATOR$review" else review
        val smallIcon = Icon.createWithResource(app, R.drawable.ic_collie_notification)
        val publicVersion = Notification.Builder(app, REMINDER_CHANNEL)
            .setSmallIcon(smallIcon)
            .setContentTitle(title)
            .setContentText(review)
            .setVisibility(Notification.VISIBILITY_PUBLIC)
            .setLocalOnly(true)
            .build()
        val metadata = Bundle().apply {
            putString(EXTRA_FEEDBACK_SCOPE, scope)
            putString(EXTRA_FEEDBACK_DECISION_ID, id)
            putBoolean(EXTRA_FEEDBACK_REQUIRES_OPEN, result != DecisionResult.ALREADY_CLOSED)
        }
        val builder = Notification.Builder(app, REMINDER_CHANNEL)
            .setSmallIcon(smallIcon)
            .setContentTitle(title)
            .setContentText(privateBody)
            .setStyle(Notification.BigTextStyle().bigText(privateBody))
            .setContentIntent(Routes.pendingIntent(app, route, scope))
            .setAutoCancel(true)
            .setTimeoutAfter(DECISION_FEEDBACK_TIMEOUT.toMillis())
            .setVisibility(Notification.VISIBILITY_PRIVATE)
            .setPublicVersion(publicVersion)
            .setCategory(Notification.CATEGORY_STATUS)
            .setLocalOnly(true)
            .addExtras(metadata)
        val rom = romProvider()
        if (rom != PhoneRom.HYPER_OS && rom != PhoneRom.MIUI) {
            builder.setLargeIcon(Icon.createWithResource(app, R.mipmap.ic_collie))
        }
        try {
            manager.notify(FEEDBACK_PREFIX + key, FEEDBACK_ID, builder.build())
            lastAttempts[key] = attempt
        } catch (error: SecurityException) {
            Log.w(VivoSuperX.LOG_TAG, "Decision feedback rejected by permission", error)
        }
    }

    /** Unpair or notification loss: withdraw every feedback notice. */
    @Synchronized
    fun clear() {
        lastAttempts.clear()
        manager.activeNotifications
            .filter { it.id == FEEDBACK_ID && it.tag?.startsWith(FEEDBACK_PREFIX) == true }
            .forEach { manager.cancel(it.tag, FEEDBACK_ID) }
    }

    private fun key(scope: String, id: String) = noticeDigest("$scope:$id")
}
