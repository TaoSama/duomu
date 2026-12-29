package io.github.taosama.duomu.notification

import android.Manifest
import android.app.Application
import android.app.Notification
import android.app.NotificationManager
import io.github.taosama.duomu.data.BlockedPane
import io.github.taosama.duomu.data.Dashboard
import io.github.taosama.duomu.data.LeaderItem
import io.github.taosama.duomu.data.NodeItem
import io.github.taosama.duomu.data.PendingDecision
import io.github.taosama.duomu.data.TaskItem
import io.github.taosama.duomu.diagnostics.PhoneRom
import io.github.taosama.duomu.notification.vivo.SUPERX_THROTTLE_WINDOW
import io.github.taosama.duomu.notification.vivo.SuperXThrottle
import io.github.taosama.duomu.notification.vivo.VivoSuperX
import io.github.taosama.duomu.notification.vivo.VivoSuperXNotifier
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows
import org.robolectric.annotation.Config
import java.time.Instant

/**
 * The SuperX card hosted through the 10s update window must go as soon as it is no longer true:
 * its notice expired, its decision closed, or a count it shows lost its sample. The replacement is
 * still published only when the window flushes. Cases reproduce the implementation reviews.
 */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [36], application = Application::class)
class LiveNotificationsHostedCardTest {
    private val app get() = RuntimeEnvironment.getApplication()
    private val manager get() = app.getSystemService(NotificationManager::class.java)
    private val scope = "h".repeat(64)
    private val start = Instant.parse("2026-12-06T13:45:00Z")
    private val flushAt = start.plus(SUPERX_THROTTLE_WINDOW)
    private val p = VivoSuperX.PREFIX
    private var now = start
    private val posts = mutableListOf<Notification>()
    private val throttle by lazy { SuperXThrottle(app) { now } }
    private val store by lazy { StateEnteredStore(app) }
    private val notifications by lazy {
        LiveNotifications(
            context = app,
            nowProvider = { now },
            superxIsland = VivoSuperXNotifier(
                context = app,
                supportProbe = { true },
                sceneRegistrar = { _, _ -> true },
                cardPoster = { manager, notification ->
                    posts += notification
                    manager.notify(VivoSuperX.TAG, VivoSuperX.NOTIFICATION_ID, notification)
                },
                throttle = throttle,
                nowProvider = { now },
            ),
            canPromoteProvider = { true },
            romProvider = { PhoneRom.ORIGIN_OS },
            stateEntered = store,
            scheduleFreshness = { _, _, _ -> },
            clearFreshness = {},
        )
    }

    @Before
    fun grantNotifications() {
        Shadows.shadowOf(app).grantPermissions(Manifest.permission.POST_NOTIFICATIONS)
    }

    private fun running() = Dashboard(
        tasks = listOf(TaskItem("tasks/a.md", title = "任务 A", status = "work", updatedAt = start)),
        openTaskCount = 1,
        nodes = listOf(NodeItem("n1", "linux", online = true)),
        stateAvailable = true,
        pendingFetchedAt = start,
        stateFetchedAt = start,
        tasksFetchedAt = start,
        completedFetchedAt = start,
    )

    private fun decision(id: String, summary: String = "确认发版") =
        PendingDecision(id, summary = summary, options = listOf("继续", "取消"))

    private fun render(snapshot: Dashboard) = notifications.render(snapshot, scope, keepAliveRunning = true)
    private fun superXActive() = manager.activeNotifications.any { it.tag == VivoSuperX.TAG && it.id == VivoSuperX.NOTIFICATION_ID }
    private fun lastOperation() = posts.last().extras.getInt(p + "operation")
    private fun lastTemplate() = posts.last().extras.getInt(p + "template")
    private fun lastTitle() = posts.last().extras.getBundle(p + "baseInfos")?.getCharSequence(p + "baseInfos.title")?.toString()
    private fun lastCapsule() = posts.last().extras.getBundle(p + "shortInfos")?.getString(p + "shortInfos.coreInfoShort")
    private fun lastSubText() = posts.last().extras.getBundle(p + "infos")?.getString(p + "infos.dirSubText")
    private fun keepAliveBar(): Notification = manager.activeNotifications.single {
        it.tag == null && it.id == KeepAliveNotificationViews.NOTIFICATION_ID
    }.notification
    private fun inboxLines() = keepAliveBar().extras.getCharSequenceArray(Notification.EXTRA_TEXT_LINES)?.map(CharSequence::toString)

    /** R1 P1-2: an expired decision must not stay actionable inside the SuperX window. */
    @Test
    fun expiredDecisionMustNotStayActionableDuringSuperXThrottle() {
        val expiresAt = start.plusSeconds(5)
        val snapshot = running().copy(pending = listOf(decision("e42")), pendingFetchedAt = expiresAt.minus(noticeFreshness))
        assertEquals(expiresAt, render(snapshot))
        assertEquals(VivoSuperX.TEMPLATE_BUTTONS, lastTemplate())

        now = expiresAt
        assertEquals(flushAt, render(snapshot))
        assertEquals(VivoSuperX.OPERATION_END, lastOperation())
        assertEquals(2, posts.size)
        assertFalse(superXActive())
        assertEquals(listOf("打开 Duomu", "看最新任务"), keepAliveBar().actions.map { it.title.toString() })
        assertEquals("待回复 0 · 进行中 1 · 今日完成 0", inboxLines()?.first())

        now = start.plusSeconds(7)
        render(snapshot)
        assertEquals("no early post inside the window", 2, posts.size)

        now = flushAt
        render(snapshot)
        assertTrue(superXActive())
        assertEquals(VivoSuperX.OPERATION_CREATE, lastOperation())
        assertEquals(VivoSuperX.TEMPLATE_FOCUS, lastTemplate())
        assertTrue(keepAliveBar().actions.isNullOrEmpty())
    }

    /** R1 P1-3: expired samples withdraw transiently and keep the 7h55m handoff. */
    @Test
    fun staleSamplesMustPreserveSuperXHandoff() {
        render(running())
        throttle.forceExpire(scope)

        now = start.plus(noticeFreshness)
        render(running())
        assertFalse(superXActive())
        assertEquals(VivoSuperX.OPERATION_END, lastOperation())
        assertTrue(throttle.isExpired(scope))

        val recovered = running().copy(pendingFetchedAt = now, stateFetchedAt = now, tasksFetchedAt = now, completedFetchedAt = now)
        render(recovered)
        assertTrue(throttle.isExpired(scope))
        assertFalse(superXActive())
        assertEquals(listOf("打开 Duomu", "看最新任务"), keepAliveBar().actions.map { it.title.toString() })

        render(recovered.copy(tasks = emptyList(), openTaskCount = 0))
        assertFalse("only a fresh idle sample ends the handoff", throttle.isExpired(scope))
        render(recovered)
        assertTrue(superXActive())
        assertEquals(VivoSuperX.OPERATION_CREATE, lastOperation())
    }

    /**
     * R2 P1-2: the card kept while the target changes still leaves at its own expiry. e42 stays
     * open here; the variant where it closes is the R3 P1-1 case below.
     */
    @Test
    fun throttleStillSchedulesDisplayedDecisionExpiry() {
        notifications.setRemindersEnabled(false)
        val oldExpiry = start.plusSeconds(5)
        val old = running().copy(pending = listOf(decision("e42", "旧决策")), pendingFetchedAt = oldExpiry.minus(noticeFreshness))
        assertEquals(oldExpiry, render(old))

        now = start.plusSeconds(1)
        val replacement = old.copy(
            pending = listOf(decision("e42", "旧决策").copy(at = start), decision("e43", "新决策").copy(at = now)),
            pendingFetchedAt = now,
        )
        assertEquals(oldExpiry, render(replacement))
        assertTrue(superXActive())
        assertEquals(1, posts.size)

        now = oldExpiry
        assertEquals(flushAt, render(replacement))
        assertFalse(superXActive())
        assertEquals(VivoSuperX.OPERATION_END, lastOperation())

        now = flushAt
        render(replacement)
        assertTrue(superXActive())
        assertEquals(VivoSuperX.OPERATION_CREATE, lastOperation())
        assertEquals("新决策", lastTitle())
    }

    /** R2 control: a card refreshed with the same content stays until the window flushes. */
    @Test
    fun refreshedDecisionRemainsHostedUntilThrottleFlush() {
        notifications.setRemindersEnabled(false)
        val old = running().copy(pending = listOf(decision("e42", "旧决策").copy(at = start)),
            pendingFetchedAt = start.plusSeconds(5).minus(noticeFreshness))
        render(old)
        now = start.plusSeconds(1)
        render(old.copy(pendingFetchedAt = now))

        now = start.plusSeconds(2)
        val replacement = old.copy(
            pending = old.pending + decision("e43", "新决策").copy(at = now),
            pendingFetchedAt = now,
        )
        assertEquals(flushAt, render(replacement))
        now = start.plusSeconds(5)
        assertEquals(flushAt, render(replacement))
        assertTrue(superXActive())
        assertEquals(1, posts.size)

        now = flushAt
        render(replacement)
        assertEquals(VivoSuperX.OPERATION_UPDATE, lastOperation())
        assertEquals("新决策", lastTitle())
    }

    /** R3 P1-1: once the decision is closed its options leave at once, not at the window flush. */
    @Test
    fun resolvedDecisionWithdrawsBeforeThrottledRunningReplacement() {
        render(running().copy(pending = listOf(decision("e42"))))
        assertEquals(VivoSuperX.TEMPLATE_BUTTONS, lastTemplate())

        now = start.plusSeconds(1)
        val resolved = running().copy(pendingFetchedAt = now)
        assertEquals(flushAt, render(resolved))
        assertEquals(VivoSuperX.OPERATION_END, lastOperation())
        assertFalse(superXActive())

        now = flushAt
        render(resolved)
        assertEquals(VivoSuperX.OPERATION_CREATE, lastOperation())
        assertEquals(VivoSuperX.TEMPLATE_FOCUS, lastTemplate())
    }

    /** R3 P1-2: an expired 今日完成 must not stay on the vivo card through the window. */
    @Test
    fun vivoOmitsExpiredCompletedCountInsideThrottle() {
        val completedExpiry = start.plusSeconds(1)
        val snapshot = running().copy(completedFetchedAt = completedExpiry.minus(noticeFreshness))
        assertEquals(completedExpiry, render(snapshot))
        assertEquals("进行中 1 · 今日完成 0 · 在线 1/1", lastSubText())

        now = completedExpiry
        render(snapshot)
        assertFalse(superXActive())
        assertEquals(listOf("待确认 0 · 待回复 0 · 进行中 1"), inboxLines()?.take(1))

        now = flushAt
        render(snapshot)
        assertTrue(superXActive())
        assertEquals("进行中 1 · 在线 1/1", lastSubText())
    }

    /** Review r1 P1-3: an expired anomaly count must not stay on the running capsule in the window. */
    @Test
    fun throttleDoesNotKeepExpiredAnomalyCountOnRunningCapsule() {
        val leaderKey = "anomaly:leader:lead"
        // The leader anomaly entered long ago, so it is counted but no longer exclusive.
        store.sync(scope, setOf(leaderKey), start.minusSeconds(3_600))
        val superExpiry = start.plusSeconds(1)
        val snapshot = running().copy(
            leaders = listOf(LeaderItem("lead", state = "uncertain", updatedAt = start)),
            pendingFetchedAt = superExpiry.minus(noticeFreshness),
        )
        assertEquals(superExpiry, render(snapshot))
        assertEquals("进行中 1（异常 1）", posts.last().extras.getBundle(p + "shortInfos")?.getString(p + "shortInfos.coreInfoShort"))

        now = superExpiry
        assertEquals(flushAt, render(snapshot))
        assertFalse(superXActive())
        assertEquals(VivoSuperX.OPERATION_END, lastOperation())

        now = flushAt
        render(snapshot)
        assertEquals("进行中 1", posts.last().extras.getBundle(p + "shortInfos")?.getString(p + "shortInfos.coreInfoShort"))
    }

    /** Review r2 P1: one of two shown anomalies expiring (2→1) ends the running capsule at once. */
    @Test
    fun anExpiredLeaderMustLeaveTheCapsuleEvenWhenATaskAnomalyRemains() =
        assertPartialAnomalyExpiryEndsCard(start.minusSeconds(3_600), "进行中 1（异常 2）", "进行中 1（异常 1）")

    /** Review r2 P1: the same 2→1 drop on an exclusive anomaly capsule. */
    @Test
    fun partiallyExpiredExclusiveAnomaliesEndTheCardAtOnce() =
        assertPartialAnomalyExpiryEndsCard(start, "异常 2", "异常 1")

    private fun assertPartialAnomalyExpiryEndsCard(enteredAt: Instant, before: String, after: String) {
        store.sync(scope, setOf("anomaly:leader:lead", "anomaly:task:tasks/b.md"), enteredAt)
        val superExpiry = start.plusSeconds(1)
        val snapshot = running().copy(
            tasks = running().tasks + TaskItem("tasks/b.md", title = "任务 B", status = "offline", updatedAt = start),
            leaders = listOf(LeaderItem("lead", state = "uncertain", updatedAt = start)),
            pendingFetchedAt = superExpiry.minus(noticeFreshness),
        )
        render(snapshot)
        assertEquals(before, lastCapsule())

        // SUPER expires (leader gone), TASKS and the running primary stay fresh.
        now = superExpiry
        assertEquals(flushAt, render(snapshot))
        assertEquals(VivoSuperX.OPERATION_END, lastOperation())
        assertFalse(superXActive())

        now = flushAt
        render(snapshot)
        assertEquals(after, lastCapsule())
    }

    /** Review r1 pre-existing: a transient withdrawal must not let the next card skip the window. */
    @Test
    fun transientWithdrawalStillWaitsForTheWindow() {
        val expiry = start.plusSeconds(3)
        render(Dashboard(pending = listOf(decision("e42")), pendingFetchedAt = expiry.minus(noticeFreshness)))
        now = expiry
        render(Dashboard(pending = listOf(decision("e42")), pendingFetchedAt = expiry.minus(noticeFreshness)))
        assertEquals(VivoSuperX.OPERATION_END, lastOperation())

        now = start.plusSeconds(4)
        val fresh = Dashboard(pending = listOf(decision("e43", "新决策")), pendingFetchedAt = now)
        assertEquals(flushAt, render(fresh))
        assertEquals(2, posts.size)
        assertFalse(superXActive())

        now = flushAt
        render(fresh)
        assertEquals(VivoSuperX.OPERATION_CREATE, lastOperation())
        assertEquals("新决策", lastTitle())
    }

    /** Review r1 pre-existing: turning the island off ends the 7h55m handoff even with partial data. */
    @Test
    fun turningIslandOffEndsHandoffWithPartialSamples() {
        render(running())
        throttle.forceExpire(scope)
        notifications.setLiveEnabled(false)
        render(running().copy(stateFetchedAt = null))
        assertFalse(throttle.isExpired(scope))
    }

    @Test
    fun mixedCapsuleEndsWhenItsReplyExpiresDuringThrottle() {
        val snapshot = running().copy(
            pending = listOf(decision("e42")),
            blocked = listOf(BlockedPane("pane", sig = "current", at = start)),
            stateFetchedAt = start.plusSeconds(2).minus(noticeFreshness),
        )
        render(snapshot)
        assertEquals("待确认 2", lastCapsule())
        assertEquals("待确认 2", posts.last().extras.getCharSequence(Notification.EXTRA_TEXT)?.toString())
        now = start.plusSeconds(3)
        render(snapshot)
        assertEquals(VivoSuperX.OPERATION_END, lastOperation())
        assertTrue(inboxLines().orEmpty().first().startsWith("待确认 1"))
    }

    /** P0-4: dismissing a non-top decision (待确认 2→1) ends the stale island capsule inside the 10s window. */
    @Test
    fun dismissingNonPrimaryDecisionEndsStalePendingCountDuringThrottle() {
        notifications.setRemindersEnabled(false)
        val older = decision("e42", "旧决策").copy(at = start)
        val newer = decision("e43", "新决策").copy(at = start.plusSeconds(1))
        val twoPending = running().copy(pending = listOf(older, newer), pendingFetchedAt = start)
        render(twoPending)
        assertEquals("新决策", lastTitle())
        assertEquals("待确认 2", lastCapsule())
        assertEquals(1, posts.size)

        // Dismiss the non-top decision inside the 10s SuperX throttle window: the top card e43
        // still exists, but the capsule count dropped (2→1), so the stale card must END at once.
        now = start.plusSeconds(2)
        val onePending = twoPending.copy(pending = listOf(newer), pendingFetchedAt = now)
        assertEquals(flushAt, render(onePending))
        assertEquals(VivoSuperX.OPERATION_END, lastOperation())
        assertFalse(superXActive())
        assertEquals(2, posts.size)
        assertTrue(inboxLines().orEmpty().first().startsWith("待确认 1"))

        // Still inside the 10s window: must NOT post CREATE/UPDATE early.
        now = start.plusSeconds(6)
        assertEquals(flushAt, render(onePending))
        assertEquals(2, posts.size)
        assertFalse(superXActive())

        // Once the 10s window flushes, re-host e43 with the accurate 待确认 1 capsule.
        now = flushAt
        render(onePending)
        assertTrue(superXActive())
        assertEquals(VivoSuperX.OPERATION_CREATE, lastOperation())
        assertEquals("新决策", lastTitle())
        assertEquals("待确认 1", lastCapsule())
    }

    @Test
    fun droppingReplyOrInProgressCountEndsStaleCardDuringThrottle() {
        notifications.setRemindersEnabled(false)
        val twoTasks = running().copy(
            tasks = listOf(
                TaskItem("tasks/a.md", title = "任务 A", status = "work", updatedAt = start),
                TaskItem("tasks/b.md", title = "任务 B", status = "work", updatedAt = start.plusSeconds(1)),
            ),
            openTaskCount = 2,
        )
        render(twoTasks)
        assertEquals("进行中 2", lastCapsule())
        assertEquals(1, posts.size)

        // One task completes inside the 10s window (进行中 2 -> 1): stale card must END immediately.
        now = start.plusSeconds(2)
        val oneTask = twoTasks.copy(
            tasks = listOf(TaskItem("tasks/a.md", title = "任务 A", status = "work", updatedAt = start)),
            openTaskCount = 1,
            tasksFetchedAt = now,
        )
        assertEquals(flushAt, render(oneTask))
        assertEquals(VivoSuperX.OPERATION_END, lastOperation())
        assertFalse(superXActive())
        assertTrue(inboxLines().orEmpty().first().contains("进行中 1"))

        now = flushAt
        render(oneTask)
        assertTrue(superXActive())
        assertEquals(VivoSuperX.OPERATION_CREATE, lastOperation())
        assertEquals("进行中 1", lastCapsule())

        // Also verify awaitingReply drop (待回复 2 -> 1) ends the stale card inside the 10s window.
        now = flushAt.plusSeconds(11)
        val replyStart = now
        val twoReplies = oneTask.copy(
            blocked = listOf(
                BlockedPane("p1", title = "会话 1", summary = "请回复", at = replyStart),
                BlockedPane("p2", title = "会话 2", summary = "请回复", at = replyStart.plusSeconds(1)),
            ),
            pendingFetchedAt = replyStart,
            stateFetchedAt = replyStart,
            tasksFetchedAt = replyStart,
            completedFetchedAt = replyStart,
        )
        render(twoReplies)
        assertEquals("待回复 2", lastCapsule())

        now = replyStart.plusSeconds(2)
        val oneReply = twoReplies.copy(
            blocked = listOf(twoReplies.blocked.last()),
            stateFetchedAt = now,
        )
        assertEquals(replyStart.plus(SUPERX_THROTTLE_WINDOW), render(oneReply))
        assertEquals(VivoSuperX.OPERATION_END, lastOperation())
        assertFalse(superXActive())

        now = replyStart.plus(SUPERX_THROTTLE_WINDOW)
        render(oneReply)
        assertTrue(superXActive())
        assertEquals(VivoSuperX.OPERATION_CREATE, lastOperation())
        assertEquals("待回复 1", lastCapsule())
    }

    /** R2 P1-3: path dedup with a temporary task anomaly must not reset the leader anomaly age. */
    @Test
    fun temporaryTaskDedupPreservesLeaderAnomalyAge() {
        val path = "tasks/a.md"
        val leaderKey = "anomaly:leader:lead"
        val original = running().copy(leaders = listOf(LeaderItem("lead", state = "uncertain", taskPath = path, updatedAt = start)))
        fun plan(snapshot: Dashboard, at: Instant) =
            noticePlan(snapshot, NotificationSettings(), at, store.sync(scope, snapshot.anomalyKeys(), at))
        assertEquals(leaderKey, plan(original, start).primary?.key)

        val recovery = start.plusSeconds(600)
        val offline = original.tasks.single().copy(status = "offline", updatedAt = recovery, statusFetchedAt = recovery)
        val overlap = original.copy(tasks = listOf(offline), pendingFetchedAt = recovery, tasksFetchedAt = recovery)
        val during = plan(overlap, recovery)
        assertEquals("anomaly:task:$path", during.primary?.key)
        assertEquals(1, during.totalAnomalyCount)

        val later = recovery.plus(noticeFreshness)
        val afterExpiry = overlap.copy(
            tasks = listOf(offline, TaskItem("tasks/b.md", title = "任务 B", status = "work", updatedAt = later)),
            openTaskCount = 2,
            pendingFetchedAt = later,
            tasksFetchedAt = later,
        )
        val settled = plan(afterExpiry, later)
        assertEquals(1, settled.totalAnomalyCount)
        assertTrue("the leader keeps its age, so newer progress ends its exclusive window", settled.exclusiveAnomalies.isEmpty())
        assertNotEquals(leaderKey, settled.primary?.key)
        assertEquals(start, store.sync(scope, afterExpiry.anomalyKeys(), later)[leaderKey])
    }
}
