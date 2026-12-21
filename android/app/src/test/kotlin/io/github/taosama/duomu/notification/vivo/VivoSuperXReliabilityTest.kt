package io.github.taosama.duomu.notification.vivo

import android.app.Application
import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.content.Context
import android.content.ContextWrapper
import android.content.SharedPreferences
import android.os.Bundle
import io.github.taosama.duomu.data.PendingDecision
import io.github.taosama.duomu.notification.Notice
import io.github.taosama.duomu.notification.NoticeKind
import io.github.taosama.duomu.ui.Routes
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config
import java.time.Instant

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [36], manifest = Config.NONE, application = Application::class)
class VivoSuperXReliabilityTest {

    private val app get() = RuntimeEnvironment.getApplication()
    private val manager get() = requireNotNull(app.getSystemService(NotificationManager::class.java))
    private val scope = "b".repeat(64)
    private val tag = "collie-live/$scope"
    private var clockNow = Instant.parse("2026-12-21T06:00:00Z")

    private fun decisionNotice(count: Int): Notice = Notice(
        key = "decision-e201",
        kind = NoticeKind.Decision,
        route = Routes.decision("e201")!!,
        fetchedAt = clockNow,
        updatedAt = clockNow,
        title = "批准接入？",
        summary = "确认操作",
        pending = PendingDecision("e201", summary = "确认操作", options = listOf("同意", "拒绝")),
        count = count,
    )

    private fun runningNotice(count: Int): Notice = Notice(
        key = "running:groups",
        kind = NoticeKind.Running,
        route = Routes.home(),
        fetchedAt = clockNow,
        updatedAt = clockNow,
        title = "duomu $count",
        summary = "后台运行中",
        count = count,
    )

    private fun postLegacyCarrier(changedRecord: Int) {
        manager.createNotificationChannel(
            NotificationChannel(VivoSuperX.CHANNEL_ID, "Duomu", NotificationManager.IMPORTANCE_HIGH),
        )
        val baseInfos = Bundle().apply {
            putCharSequence(P + "baseInfos.title", "旧版本卡片")
            putCharSequence(P + "baseInfos.content", "待确认 2")
        }
        val shortInfos = Bundle().apply {
            putString(P + "shortInfos.coreInfoShort", "待确认 2")
        }
        val extras = Bundle().apply {
            putInt(P + "operation", VivoSuperX.OPERATION_UPDATE)
            putInt(P + "changedRecord", changedRecord)
            putInt(P + "template", VivoSuperX.TEMPLATE_FOCUS)
            putBundle(P + "baseInfos", baseInfos)
            putBundle(P + "shortInfos", shortInfos)
        }
        val carrier = Notification.Builder(app, VivoSuperX.CHANNEL_ID)
            .setSmallIcon(android.R.drawable.ic_dialog_info)
            .setContentTitle("Duomu")
            .setContentText("待确认 2")
            .addExtras(extras)
            .build()
        manager.notify(VivoSuperX.TAG, VivoSuperX.NOTIFICATION_ID, carrier)
    }

    private fun activeSuperXCount(): Int = manager.activeNotifications.count {
        it.tag == VivoSuperX.TAG && it.id == VivoSuperX.NOTIFICATION_ID
    }

    /** P1-1: In-place upgrade over a legacy 4101 carrier with changedRecord=20 must emit END(21) and CREATE(22). */
    @Test
    fun inPlaceUpgradeUsesLegacyCarrierChangedRecordAsSequenceFloor() {
        postLegacyCarrier(changedRecord = 20)
        val posts = mutableListOf<Notification>()
        val notifier = VivoSuperXNotifier(
            context = app,
            supportProbe = { true },
            sceneRegistrar = { _, _ -> true },
            cardPoster = { mgr, notification ->
                posts += notification
                mgr.notify(VivoSuperX.TAG, VivoSuperX.NOTIFICATION_ID, notification)
            },
            throttle = SuperXThrottle(app) { clockNow },
            nowProvider = { clockNow },
            scene = "COURSE",
        )

        assertEquals(
            SuperXPublishOutcome.POSTED,
            notifier.publishLive(tag, runningNotice(count = 1), scope, "进行中 1"),
        )
        assertEquals(2, posts.size)
        assertEquals(VivoSuperX.OPERATION_END, posts[0].extras.getInt(P + "operation"))
        assertEquals(21, posts[0].extras.getInt(P + "changedRecord"))
        assertEquals(VivoSuperX.OPERATION_CREATE, posts[1].extras.getInt(P + "operation"))
        assertEquals(22, posts[1].extras.getInt(P + "changedRecord"))
    }

    /** P1-2a: Scene rejection during orphan withdrawal must preserve skeleton & carrier for later END retry. */
    @Test
    fun sceneRejectionDuringWithdrawPreservesSkeletonAndCarrierUntilRetrySucceeds() {
        val process1Posts = mutableListOf<Notification>()
        val process1 = VivoSuperXNotifier(
            context = app,
            supportProbe = { true },
            sceneRegistrar = { _, _ -> true },
            cardPoster = { mgr, notification ->
                process1Posts += notification
                mgr.notify(VivoSuperX.TAG, VivoSuperX.NOTIFICATION_ID, notification)
            },
            throttle = SuperXThrottle(app) { clockNow },
            nowProvider = { clockNow },
            scene = "COURSE",
        )
        assertEquals(
            SuperXPublishOutcome.POSTED,
            process1.publishLive(tag, decisionNotice(count = 2), scope, "待确认 2"),
        )
        assertEquals(1, activeSuperXCount())

        var allowScenes = false
        val process2Posts = mutableListOf<Notification>()
        val process2 = VivoSuperXNotifier(
            context = app,
            supportProbe = { true },
            sceneRegistrar = { _, _ -> allowScenes },
            cardPoster = { mgr, notification ->
                process2Posts += notification
                mgr.notify(VivoSuperX.TAG, VivoSuperX.NOTIFICATION_ID, notification)
            },
            throttle = SuperXThrottle(app) { clockNow },
            nowProvider = { clockNow },
            scene = "COURSE",
        )

        // Rejected scene registration must NOT wipe the hosted skeleton or cancel the carrier.
        process2.withdrawTransient()
        assertTrue(process2Posts.isEmpty())
        assertEquals(1, activeSuperXCount())
        assertNotNull(SuperXCardStore(app).readHosted())

        // Once scenes are accepted again, a subsequent withdrawal emits END(2) and clears carrier.
        allowScenes = true
        process2.withdrawTransient()
        assertEquals(1, process2Posts.size)
        assertEquals(VivoSuperX.OPERATION_END, process2Posts[0].extras.getInt(P + "operation"))
        assertEquals(2, process2Posts[0].extras.getInt(P + "changedRecord"))
        assertEquals(0, activeSuperXCount())
    }

    /** P1-2b: Failed END during 8 -> 9 template switch must degrade without emitting CREATE or wiping skeleton. */
    @Test
    fun failedEndDuringTemplateSwitchDegradesWithoutCreateAndRetriesCleanly() {
        var failEndOnce = false
        val posts = mutableListOf<Notification>()
        val notifier = VivoSuperXNotifier(
            context = app,
            supportProbe = { true },
            sceneRegistrar = { _, _ -> true },
            cardPoster = { mgr, notification ->
                val op = notification.extras.getInt(P + "operation")
                if (failEndOnce && op == VivoSuperX.OPERATION_END) {
                    failEndOnce = false
                    throw IllegalStateException("simulated binder failure on END")
                }
                posts += notification
                mgr.notify(VivoSuperX.TAG, VivoSuperX.NOTIFICATION_ID, notification)
            },
            throttle = SuperXThrottle(app) { clockNow },
            nowProvider = { clockNow },
            scene = "COURSE",
        )

        assertEquals(
            SuperXPublishOutcome.POSTED,
            notifier.publishLive(tag, decisionNotice(count = 2), scope, "待确认 2"),
        )
        assertEquals(1, posts.size)

        // Switch 8 -> 9 fails on END: must NOT send CREATE, must keep carrier & skeleton for retry.
        clockNow = clockNow.plusSeconds(11)
        failEndOnce = true
        assertEquals(
            SuperXPublishOutcome.DEGRADED,
            notifier.publishLive(tag, runningNotice(count = 1), scope, "进行中 1"),
        )
        assertEquals(1, posts.size)
        assertEquals(1, activeSuperXCount())
        assertNotNull(SuperXCardStore(app).readHosted())

        // Retry after transient failure emits END(template 8) with strictly higher record, then CREATE(template 9).
        clockNow = clockNow.plusSeconds(11)
        assertEquals(
            SuperXPublishOutcome.POSTED,
            notifier.publishLive(tag, runningNotice(count = 1), scope, "进行中 1"),
        )
        assertEquals(3, posts.size)
        assertEquals(VivoSuperX.OPERATION_END, posts[1].extras.getInt(P + "operation"))
        assertEquals(VivoSuperX.TEMPLATE_BUTTONS, posts[1].extras.getInt(P + "template"))
        assertTrue(posts[1].extras.getInt(P + "changedRecord") > 1)
        assertEquals(VivoSuperX.OPERATION_CREATE, posts[2].extras.getInt(P + "operation"))
        assertEquals(VivoSuperX.TEMPLATE_FOCUS, posts[2].extras.getInt(P + "template"))
        assertTrue(
            posts[2].extras.getInt(P + "changedRecord") > posts[1].extras.getInt(P + "changedRecord"),
        )
    }

    /** P1-2c: Commit failure on disk must abort notification post and degrade instead of sending unpersisted record. */
    @Test
    fun storageCommitFailureAbortsPostAndDegrades() {
        val failingContext = FailingCommitPrefsContext(app)
        val posts = mutableListOf<Notification>()
        val notifier = VivoSuperXNotifier(
            context = failingContext,
            supportProbe = { true },
            sceneRegistrar = { _, _ -> true },
            cardPoster = { _, notification -> posts += notification },
            throttle = SuperXThrottle(app) { clockNow },
            nowProvider = { clockNow },
            scene = "COURSE",
        )

        assertEquals(
            SuperXPublishOutcome.DEGRADED,
            notifier.publishLive(tag, decisionNotice(count = 1), scope, "待确认 1"),
        )
        assertTrue("cardPoster must not run when durable commit fails", posts.isEmpty())
    }

    /** P1-3a: Sequence exhaustion at Int.MAX_VALUE must degrade and never wrap changedRecord back to 1. */
    @Test
    fun exhaustedSequenceDegradesInsteadOfWrappingToOne() {
        app.getSharedPreferences("collie_superx_card_state", Context.MODE_PRIVATE)
            .edit()
            .putInt("changed_record", Int.MAX_VALUE)
            .commit()

        val posts = mutableListOf<Notification>()
        val notifier = VivoSuperXNotifier(
            context = app,
            supportProbe = { true },
            sceneRegistrar = { _, _ -> true },
            cardPoster = { _, notification -> posts += notification },
            throttle = SuperXThrottle(app) { clockNow },
            nowProvider = { clockNow },
            scene = "COURSE",
        )

        assertEquals(
            SuperXPublishOutcome.DEGRADED,
            notifier.publishLive(tag, runningNotice(count = 1), scope, "进行中 1"),
        )
        assertTrue("must never emit wrapped changedRecord=1 after Int.MAX_VALUE", posts.isEmpty())
    }

    /** P1-3b: Corrupted SharedPreferences value types must not crash construction, withdrawal, or rendering. */
    @Test
    fun corruptedSharedPreferencesDoNotCrashStartupOrRendering() {
        app.getSharedPreferences("collie_superx_card_state", Context.MODE_PRIVATE)
            .edit()
            .putString("changed_record", "not-an-int")
            .putString("hosted", "yes")
            .putInt("title", 12345)
            .putString("capsule_bg", "blue")
            .commit()

        // Unsupported notifier construction and calls must never throw or touch card-state prefs.
        val noPrefsAccess = object : ContextWrapper(app) {
            override fun getApplicationContext(): Context = this
            override fun getSharedPreferences(name: String, mode: Int): SharedPreferences {
                if (name == "collie_superx_card_state") {
                    throw AssertionError("unsupported build must not open SuperX card-state prefs")
                }
                return super.getSharedPreferences(name, mode)
            }
        }
        val unsupported = VivoSuperXNotifier(noPrefsAccess, supportProbe = { false })
        assertEquals(
            SuperXPublishOutcome.UNSUPPORTED,
            unsupported.publishLive(tag, runningNotice(count = 1), scope, "进行中 1"),
        )
        unsupported.withdrawTransient()
        unsupported.onIdleBoundary()
        unsupported.clear()

        // Supported notifier recovers cleanly without ClassCastException.
        val posts = mutableListOf<Notification>()
        val supported = VivoSuperXNotifier(
            context = app,
            supportProbe = { true },
            sceneRegistrar = { _, _ -> true },
            cardPoster = { mgr, notification ->
                posts += notification
                mgr.notify(VivoSuperX.TAG, VivoSuperX.NOTIFICATION_ID, notification)
            },
            throttle = SuperXThrottle(app) { clockNow },
            nowProvider = { clockNow },
            scene = "COURSE",
        )
        supported.withdrawTransient()
        assertEquals(
            SuperXPublishOutcome.POSTED,
            supported.publishLive(tag, runningNotice(count = 1), scope, "进行中 1"),
        )
        assertEquals(1, posts.size)
        assertTrue(posts[0].extras.getInt(P + "changedRecord") >= 1)
    }

    /** R2 P2-1: Failing clearHosted() commit after END must not silently report clean end or proceed to CREATE. */
    @Test
    fun failedClearHostedCommitAfterEndDegradesAndRetriesFlushWhenStorageRecovers() {
        var failClearHostedCommit = false
        val selectiveContext = SelectiveFailingCommitPrefsContext(app) { isClearHosted ->
            isClearHosted && failClearHostedCommit
        }
        val posts = mutableListOf<Notification>()
        val notifier = VivoSuperXNotifier(
            context = selectiveContext,
            supportProbe = { true },
            sceneRegistrar = { _, _ -> true },
            cardPoster = { mgr, notification ->
                posts += notification
                mgr.notify(VivoSuperX.TAG, VivoSuperX.NOTIFICATION_ID, notification)
            },
            throttle = SuperXThrottle(app) { clockNow },
            nowProvider = { clockNow },
            scene = "COURSE",
        )

        assertEquals(
            SuperXPublishOutcome.POSTED,
            notifier.publishLive(tag, decisionNotice(count = 2), scope, "待确认 2"),
        )
        assertEquals(1, posts.size)

        // Template switch 8 -> 9: END(2) posts, but clearHosted() commit fails -> must degrade
        // without issuing CREATE so storage failure is observable and retried.
        clockNow = clockNow.plusSeconds(11)
        failClearHostedCommit = true
        assertEquals(
            SuperXPublishOutcome.DEGRADED,
            notifier.publishLive(tag, runningNotice(count = 1), scope, "进行中 1"),
        )
        assertEquals(2, posts.size)
        assertEquals(VivoSuperX.OPERATION_END, posts[1].extras.getInt(P + "operation"))
        assertEquals(0, activeSuperXCount())

        // Once storage recovers, next publish flushes the pending clear and posts CREATE(3)
        // without emitting a redundant duplicate END in the same process.
        failClearHostedCommit = false
        clockNow = clockNow.plusSeconds(11)
        assertEquals(
            SuperXPublishOutcome.POSTED,
            notifier.publishLive(tag, runningNotice(count = 1), scope, "进行中 1"),
        )
        assertEquals(3, posts.size)
        assertEquals(VivoSuperX.OPERATION_CREATE, posts[2].extras.getInt(P + "operation"))
        assertEquals(3, posts[2].extras.getInt(P + "changedRecord"))
    }

    private class SelectiveFailingCommitPrefsContext(
        base: Context,
        private val shouldFailCommit: (isClearHosted: Boolean) -> Boolean,
    ) : ContextWrapper(base) {
        override fun getApplicationContext(): Context = this

        override fun getSharedPreferences(name: String, mode: Int): SharedPreferences {
            val delegate = super.getSharedPreferences(name, mode)
            if (name != "collie_superx_card_state") return delegate
            return object : SharedPreferences by delegate {
                override fun edit(): SharedPreferences.Editor = SelectiveEditor(delegate.edit(), shouldFailCommit)
            }
        }

        private class SelectiveEditor(
            private val delegate: SharedPreferences.Editor,
            private val shouldFailCommit: (isClearHosted: Boolean) -> Boolean,
        ) : SharedPreferences.Editor {
            private var clearingHosted = false
            override fun putString(key: String?, value: String?): SharedPreferences.Editor = apply { delegate.putString(key, value) }
            override fun putStringSet(key: String?, values: MutableSet<String>?): SharedPreferences.Editor = apply { delegate.putStringSet(key, values) }
            override fun putInt(key: String?, value: Int): SharedPreferences.Editor = apply { delegate.putInt(key, value) }
            override fun putLong(key: String?, value: Long): SharedPreferences.Editor = apply { delegate.putLong(key, value) }
            override fun putFloat(key: String?, value: Float): SharedPreferences.Editor = apply { delegate.putFloat(key, value) }
            override fun putBoolean(key: String?, value: Boolean): SharedPreferences.Editor = apply {
                if (key == "hosted" && !value) clearingHosted = true
                delegate.putBoolean(key, value)
            }
            override fun remove(key: String?): SharedPreferences.Editor = apply { delegate.remove(key) }
            override fun clear(): SharedPreferences.Editor = apply { delegate.clear() }
            override fun commit(): Boolean = if (shouldFailCommit(clearingHosted)) false else delegate.commit()
            override fun apply() = delegate.apply()
        }
    }

    private class FailingCommitPrefsContext(base: Context) : ContextWrapper(base) {
        override fun getApplicationContext(): Context = this

        override fun getSharedPreferences(name: String, mode: Int): SharedPreferences {
            val delegate = super.getSharedPreferences(name, mode)
            if (name != "collie_superx_card_state") return delegate
            return object : SharedPreferences by delegate {
                override fun edit(): SharedPreferences.Editor = FailingEditor(delegate.edit())
            }
        }

        private class FailingEditor(private val delegate: SharedPreferences.Editor) : SharedPreferences.Editor {
            override fun putString(key: String?, value: String?): SharedPreferences.Editor = apply { delegate.putString(key, value) }
            override fun putStringSet(key: String?, values: MutableSet<String>?): SharedPreferences.Editor = apply { delegate.putStringSet(key, values) }
            override fun putInt(key: String?, value: Int): SharedPreferences.Editor = apply { delegate.putInt(key, value) }
            override fun putLong(key: String?, value: Long): SharedPreferences.Editor = apply { delegate.putLong(key, value) }
            override fun putFloat(key: String?, value: Float): SharedPreferences.Editor = apply { delegate.putFloat(key, value) }
            override fun putBoolean(key: String?, value: Boolean): SharedPreferences.Editor = apply { delegate.putBoolean(key, value) }
            override fun remove(key: String?): SharedPreferences.Editor = apply { delegate.remove(key) }
            override fun clear(): SharedPreferences.Editor = apply { delegate.clear() }
            override fun commit(): Boolean = false
            override fun apply() = Unit
        }
    }

    private companion object {
        const val P = VivoSuperX.PREFIX
    }
}
