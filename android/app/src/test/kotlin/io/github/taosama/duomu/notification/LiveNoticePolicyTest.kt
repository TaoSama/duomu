package io.github.taosama.duomu.notification

import io.github.taosama.duomu.R
import io.github.taosama.duomu.data.BlockedPane
import io.github.taosama.duomu.data.ChildCounts
import io.github.taosama.duomu.data.Dashboard
import io.github.taosama.duomu.data.LeaderItem
import io.github.taosama.duomu.data.LeaderProgress
import io.github.taosama.duomu.data.PendingDecision
import io.github.taosama.duomu.data.TaskItem
import io.github.taosama.duomu.data.WorkflowRun
import io.github.taosama.duomu.data.statusCounts
import io.github.taosama.duomu.sync.CachedSnapshot
import io.github.taosama.duomu.sync.Feed
import io.github.taosama.duomu.sync.applyChanges
import io.github.taosama.duomu.sync.project
import org.json.JSONObject
import java.time.Duration
import java.time.Instant
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class LiveNoticePolicyTest {
    private val now = Instant.parse("2026-12-03T09:06:00Z")
    private val settings = NotificationSettings()
    private val fresh = Dashboard(pendingFetchedAt = now, stateFetchedAt = now, tasksFetchedAt = now)

    @Test
    fun `decision outranks session reply which outranks anomaly and running group summary`() {
        val snapshot = fresh.copy(
            pending = listOf(
                PendingDecision("e42", summary = "核对结果", at = now.minusSeconds(30), check = true),
                PendingDecision("e41", at = now.minusSeconds(60)),
            ),
            blocked = listOf(BlockedPane("pane@node", sig = "current", at = now)),
            leaders = listOf(workflow("flow", 3, 5)),
            tasks = listOf(TaskItem("tasks/current.md", status = "work", updatedAt = now)),
            openTaskCount = 1,
        )
        val plan = noticePlan(snapshot, settings, now)
        assertEquals("decision:e42", plan.primary?.key)
        assertEquals("e42", plan.primary?.pending?.id)
        assertEquals(2, plan.primary?.count)
        assertEquals(listOf("#/d/pane/pane%40node", "#/d/e42", "#/d/e41"), plan.reminders.map { it.route })

        val noPending = noticePlan(snapshot.copy(pending = emptyList()), settings, now)
        assertEquals("#/d/pane/pane%40node", noPending.primary?.route)
        assertEquals(1, noPending.primary?.count)
    }

    @Test
    fun `dismissed ordinary reminder leaves the automatic activity and its count`() {
        val snapshot = fresh.copy(pending = listOf(PendingDecision("e41")))
        val plan = noticePlan(snapshot, settings, now) { it == "decision:e41" }
        assertEquals("decision:e41", plan.primary?.key)
        assertTrue(plan.reminders.isEmpty())
    }

    @Test
    fun `running open tasks aggregate into group summary and exclusive anomaly outranks running`() {
        val older = TaskItem("tasks/older.md", title = "old", status = "work", updatedAt = now.minusSeconds(40))
        val newer = TaskItem("tasks/latest.md", title = "latest", status = "work", updatedAt = now)
        val stalled = TaskItem("tasks/lost.md", title = "devbox-workers-gone", status = "offline", updatedAt = now.minusSeconds(10))

        val running = requireNotNull(noticePlan(fresh.copy(tasks = listOf(older, newer), openTaskCount = 2), settings, now).primary)
        assertEquals("running:groups", running.key)
        assertEquals(NoticeKind.Running, running.kind)
        assertEquals("latest", running.summary)
        assertEquals(2, running.count)

        // Exclusive anomaly within 15m outranks running group summary.
        val withAnomaly = fresh.copy(tasks = listOf(older, newer, stalled), openTaskCount = 3)
        val anomalyPlan = noticePlan(withAnomaly, settings, now, anomalyEnteredAt = mapOf("anomaly:task:tasks/lost.md" to now))
        assertEquals("anomaly:task:tasks/lost.md", anomalyPlan.primary?.key)
        assertEquals(NoticeKind.Anomaly, anomalyPlan.primary?.kind)
        assertEquals(1, anomalyPlan.exclusiveAnomalies.size)
        assertEquals(now.plus(noticeFreshness), anomalyPlan.nextChangeAt)

        // When less than noticeFreshness remains in the 15m exclusive window, nextChangeAt hits that transition.
        val nearDemotion = noticePlan(
            withAnomaly,
            settings,
            now,
            anomalyEnteredAt = mapOf("anomaly:task:tasks/lost.md" to now.minus(Duration.ofMinutes(12))),
        )
        assertEquals(now.plus(Duration.ofMinutes(3)), nearDemotion.nextChangeAt)

        // Past 15m with newer task progress: anomaly demotes and running group summary returns.
        val later = now.plus(Duration.ofMinutes(16))
        val demotedSnapshot = fresh.copy(
            pendingFetchedAt = later,
            stateFetchedAt = later,
            tasksFetchedAt = later,
            tasks = listOf(older, newer.copy(updatedAt = later), stalled),
            openTaskCount = 3,
        )
        val demotedPlan = noticePlan(demotedSnapshot, settings, later, anomalyEnteredAt = mapOf("anomaly:task:tasks/lost.md" to now))
        assertEquals("running:groups", demotedPlan.primary?.key)
        assertEquals(0, demotedPlan.exclusiveAnomalies.size)
        assertEquals(1, demotedPlan.totalAnomalyCount)
    }

    @Test
    fun `unmeasured active workflow has running state and shares one title with its bound task`() {
        val leader = LeaderItem("root", state = "running")
        val snapshot = fresh.copy(leaders = listOf(leader))
        val byItself = requireNotNull(noticePlan(snapshot, settings, now).primary)
        assertEquals("leader:root", byItself.key)
        assertEquals(NoticeKind.Running, byItself.kind)
        val task = TaskItem("tasks/current.md", status = "work")
        val bound = snapshot.copy(leaders = listOf(leader.copy(taskPath = task.path)), tasks = listOf(task))
        assertEquals(1, noticePlan(bound, settings, now).primary?.count)
    }

    @Test
    fun `latest snapshots renew the live activity and offline state remains past former hard expiry`() {
        val task = TaskItem("tasks/companion.md", status = "work", long = true, updatedAt = now)
        val snapshot = fresh.copy(tasks = listOf(task), openTaskCount = 1)
        val later = now.plus(Duration.ofMinutes(46))
        val stale = noticePlan(snapshot, settings, later)
        assertNull("an expired candidate is not offered as the primary", stale.primary)
        assertNull(stale.nextChangeAt)

        val renewedSnapshot = snapshot.copy(tasksFetchedAt = later)
        val renewed = noticePlan(renewedSnapshot, settings, later)
        assertEquals("running:groups", renewed.primary?.key)
        assertEquals(false, renewed.primary?.isStale(later))
        assertEquals(later.plus(noticeFreshness), renewed.nextChangeAt)
        assertNull(noticePlan(renewedSnapshot.copy(tasks = emptyList(), openTaskCount = 0), settings, later).primary)
    }

    @Test
    fun `a fresh memory response cannot renew older worker activity`() {
        val task = TaskItem(
            "tasks/companion.md", status = "work", statusFetchedAt = now.minus(noticeFreshness),
        )
        val plan = noticePlan(fresh.copy(tasks = listOf(task)), settings, now)
        assertNull(plan.primary)
        assertNull(plan.nextChangeAt)
    }

    @Test
    fun `stale attention stays redacted until server confirms it cleared`() {
        val at = now.minus(Duration.ofDays(7)).plusSeconds(60)
        val snapshot = fresh.copy(pending = listOf(PendingDecision("e12", at = at, options = listOf("答复"))))
        val plan = noticePlan(snapshot, settings, now)
        assertEquals(now.plus(noticeFreshness), plan.nextChangeAt)
        assertEquals(false, plan.primary?.isStale(now.plusSeconds(61)))
        val staleAt = now.plus(Duration.ofMinutes(46))
        val stale = noticePlan(snapshot, settings, staleAt)
        assertNull(stale.primary)
        val notice = requireNotNull(plan.primary)
        assertEquals("decision:e12", notice.key)
        assertTrue(notice.isStale(staleAt))
        assertEquals(NoticeText.Resource(R.string.notification_stale_title), notice.visibleCopy(true).title)
        assertEquals(NoticeText.Resource(R.string.notification_stale_short_description), notice.publicCopy(true).body)
        assertTrue(stale.reminders.isEmpty())
        assertNull(stale.nextChangeAt)
        assertNull(noticePlan(snapshot.copy(pendingFetchedAt = staleAt, pending = emptyList()), settings, staleAt).primary)
    }

    @Test
    fun `missing samples after restart cannot withdraw an existing activity`() {
        val unknown = fresh.copy(stateFetchedAt = null, tasksFetchedAt = null)
        assertFalse(noticePlan(unknown, settings, now).canWithdrawPrimary)
        assertTrue(noticePlan(unknown, settings.copy(liveEnabled = false), now).canWithdrawPrimary)
        assertTrue(noticePlan(fresh, settings, now).canWithdrawPrimary)
    }

    @Test
    fun `known run creates segments from observed counts and tracks successful work only`() {
        val leader = LeaderItem(
            "leader", state = "running", card = "e55",
            progress = LeaderProgress(
                observedAt = now, state = "observed",
                runs = listOf(WorkflowRun("wf_review", started = 15, completed = 13, failed = 2, total = 20)),
            ),
        )
        val notice = requireNotNull(noticePlan(fresh.copy(leaders = listOf(leader)), settings, now).primary)
        val progress = requireNotNull(notice.progress)
        assertEquals(65, progress.percent)
        assertEquals(listOf(15, 5), progress.segments)
        assertEquals(listOf(15), progress.boundaryPoints)
        assertEquals(2, progress.failed)
        assertEquals(
            NoticeText.Resource(R.string.notification_workflow_progress_failed, listOf(13, 20, 2)),
            notice.visibleCopy(false).body,
        )
    }

    @Test
    fun `ambiguous partial and inconsistent work uses explicit child counts or indeterminate`() {
        val known = WorkflowRun("wf_review", completed = 13, started = 15, total = 20, failed = 2)
        fun leader(progress: LeaderProgress) = LeaderItem("leader", state = "running", progress = progress)
        val sources = listOf(
            LeaderProgress(runs = listOf(known.copy(partial = true))),
            LeaderProgress(runs = listOf(known.copy(total = null))),
            LeaderProgress(runs = listOf(known.copy(failed = 3))),
            LeaderProgress(runs = listOf(known, known.copy(id = "wf_followup"))),
            LeaderProgress(runs = listOf(known), state = "binding"),
        )
        for (source in sources) {
            assertNull(measuredProgress(leader(source)))
            val children = measuredProgress(leader(source).copy(children = ChildCounts(2, 5)))
            assertEquals(ProgressUnit.ChildSessions, children?.unit)
            assertEquals(2, children?.completed)
            assertEquals(5, children?.total)
        }
        val current = LeaderProgress(runs = listOf(known.copy(state = "completed"), known.copy(id = "wf_next")))
        assertEquals(13, measuredProgress(leader(current))?.completed)
    }

    @Test
    fun `private card uses the crisp summary headline while lock screen copy stays generic`() {
        val pending = PendingDecision(
            "e89", task = "worker", taskTitle = "页面构建", summary = "话题三选一，推荐 B",
        )
        val terminal = BlockedPane("root-pane", title = "Private terminal", summary = "Conversation body")
        val task = TaskItem("tasks/secret.md", title = "Private work", summary = "Internal instruction", status = "work")
        val subjects = listOf(
            fresh.copy(pending = listOf(pending)),
            fresh.copy(blocked = listOf(terminal)),
            fresh.copy(tasks = listOf(task)),
        ).map { requireNotNull(noticePlan(it, settings, now).primary) }
        val private = subjects.first().visibleCopy(false)
        assertEquals(NoticeText.Literal("话题三选一"), private.title)
        assertEquals(NoticeText.Literal("话题三选一，推荐 B"), private.body)
        val public = subjects.map { it.publicCopy(false) }
        assertEquals(
            listOf(
                NoticeText.Resource(R.string.notification_public_attention, listOf(1)),
                NoticeText.Resource(R.string.notification_public_reply, listOf(1)),
                NoticeText.Resource(R.string.notification_public_running),
            ),
            public.map { it.body },
        )
        assertTrue(public.all { it.title == NoticeText.Resource(R.string.notification_brand) })
    }

    @Test
    fun `archived blocked panes still count toward status counts but stay out of reminders and live notices`() {
        val archived = BlockedPane("archived-pane@node", sig = "sig1", at = now, archived = true)
        val snapshot = fresh.copy(blocked = listOf(archived))
        assertEquals(1, snapshot.statusCounts().awaitingReply)
        val plan = noticePlan(snapshot, settings, now)
        assertNull(plan.primary)
        assertTrue(plan.reminders.isEmpty())

        val active = BlockedPane("active-pane@node", sig = "sig2", at = now, archived = false)
        val mixed = fresh.copy(blocked = listOf(active, archived))
        assertEquals(2, mixed.statusCounts().awaitingReply)
        val mixedPlan = noticePlan(mixed, settings, now)
        assertEquals("#/d/pane/active-pane%40node", mixedPlan.primary?.route)
        assertEquals(1, mixedPlan.primary?.count)
        assertEquals(listOf("#/d/pane/active-pane%40node"), mixedPlan.reminders.map { it.route })
    }

    @Test
    fun `ordinary reminder alerts independently even when the live activity shows the same single decision`() {
        val snapshot = fresh.copy(pending = listOf(PendingDecision("e41")))
        val both = noticePlan(snapshot, settings, now)
        assertEquals("decision:e41", both.primary?.key)
        assertEquals("decision:e41", both.reminders.single().key)

        val remindersOnly = noticePlan(snapshot, settings.copy(liveEnabled = false), now)
        assertNull(remindersOnly.primary)
        assertEquals("decision:e41", remindersOnly.reminders.single().key)

        val liveOnly = noticePlan(snapshot, settings.copy(remindersEnabled = false), now)
        assertEquals("decision:e41", liveOnly.primary?.key)
        assertTrue(liveOnly.reminders.isEmpty())
    }

    @Test
    fun `disabling live running skips running cards while keeping attention and anomaly cards`() {
        val runningTask = TaskItem("tasks/a.md", title = "任务 A", status = "work", updatedAt = now)
        val noRunning = settings.copy(liveRunningEnabled = false)

        // Running task group summary is skipped, while groupSummary stays intact for keep-alive id=2.
        val taskOnly = noticePlan(fresh.copy(tasks = listOf(runningTask), openTaskCount = 1), noRunning, now)
        assertNull(taskOnly.primary)
        assertEquals(1, taskOnly.groupSummary.totalCount)
        assertTrue(taskOnly.canWithdrawPrimary)

        // Active leader fallback is also skipped.
        val leaderOnly = noticePlan(fresh.copy(leaders = listOf(LeaderItem("root", state = "running"))), noRunning, now)
        assertNull(leaderOnly.primary)
        assertTrue(leaderOnly.canWithdrawPrimary)

        // Pending decision, blocked session, and exclusive anomaly stay unaffected.
        val withDecision = noticePlan(
            fresh.copy(pending = listOf(PendingDecision("e42", summary = "确认")), tasks = listOf(runningTask), openTaskCount = 1),
            noRunning,
            now,
        )
        assertEquals("decision:e42", withDecision.primary?.key)
        assertEquals(1, withDecision.reminders.size)

        val withSession = noticePlan(
            fresh.copy(blocked = listOf(BlockedPane("pane@node", sig = "s1", at = now)), tasks = listOf(runningTask), openTaskCount = 1),
            noRunning,
            now,
        )
        assertEquals(NoticeKind.Session, withSession.primary?.kind)

        val stalled = TaskItem("tasks/lost.md", title = "lost", status = "offline", updatedAt = now)
        val withAnomaly = noticePlan(
            fresh.copy(tasks = listOf(runningTask, stalled), openTaskCount = 2),
            noRunning,
            now,
            anomalyEnteredAt = mapOf("anomaly:task:tasks/lost.md" to now),
        )
        assertEquals("anomaly:task:tasks/lost.md", withAnomaly.primary?.key)
        assertEquals(NoticeKind.Anomaly, withAnomaly.primary?.kind)
    }

    @Test
    fun `disabling live running preserves missing-sample withdrawal guard until samples are complete`() {
        val noRunning = settings.copy(liveRunningEnabled = false)

        // Missing samples keep canWithdrawPrimary=false so an unverified attention card is not dropped.
        val unknownEmpty = fresh.copy(stateFetchedAt = null, tasksFetchedAt = null)
        assertFalse(noticePlan(unknownEmpty, noRunning, now).canWithdrawPrimary)

        val partialTask = Dashboard(
            tasksFetchedAt = now,
            tasks = listOf(TaskItem("tasks/a.md", title = "任务 A", status = "work", updatedAt = now)),
            openTaskCount = 1,
        )
        val partialPlan = noticePlan(partialTask, noRunning, now)
        assertNull(partialPlan.primary)
        assertFalse(partialPlan.canWithdrawPrimary)

        // With complete samples, disabling live running sets primary=null and allows immediate withdrawal.
        val completePlan = noticePlan(
            fresh.copy(tasks = listOf(TaskItem("tasks/a.md", title = "任务 A", status = "work", updatedAt = now)), openTaskCount = 1),
            noRunning,
            now,
        )
        assertNull(completePlan.primary)
        assertTrue(completePlan.canWithdrawPrimary)
    }

    @Test
    fun `expired higher priority decision does not displace a fresh session`() {
        val snapshot = fresh.copy(
            pending = listOf(PendingDecision("e42")),
            pendingFetchedAt = now.minus(noticeFreshness),
            blocked = listOf(BlockedPane(id = "fresh-pane", title = "当前会话")),
        )
        assertEquals(NoticeKind.Session, noticePlan(snapshot, settings, now).primary?.kind)
    }

    /** Review r1 pre-existing: an anomaly counted but not shown as the primary still expires on time. */
    @Test
    fun `non primary task anomaly expiry schedules the next render`() {
        val expiry = now.plusSeconds(1)
        val task = TaskItem("tasks/a.md", status = "offline", statusFetchedAt = expiry.minus(noticeFreshness))
        val plan = noticePlan(fresh.copy(tasks = listOf(task)), settings.copy(liveEnabled = false), now)
        assertEquals(1, plan.totalAnomalyCount)
        assertEquals(expiry, plan.nextChangeAt)
    }

    /** R1 P1-4: an expired task anomaly must not hide a fresh leader anomaly on the same path. */
    @Test
    fun staleTaskMustNotHideFreshLeaderAnomaly() {
        val expired = now.minus(noticeFreshness)
        val path = "tasks/a.md"
        val leader = LeaderItem("lead", state = "uncertain", taskPath = path, updatedAt = now)
        val task = TaskItem(path, title = "任务 A", status = "offline", updatedAt = expired)
        val snapshot = fresh.copy(tasks = listOf(task), leaders = listOf(leader))

        val staleFeed = snapshot.copy(tasksFetchedAt = expired)
        val staleStatus = snapshot.copy(tasks = listOf(task.copy(statusFetchedAt = expired)))
        for (partial in listOf(staleFeed, staleStatus)) {
            val plan = noticePlan(partial, settings, now)
            assertEquals("anomaly:leader:lead", plan.primary?.key)
            assertEquals(1, plan.totalAnomalyCount)
            assertTrue("anomaly:leader:lead" in partial.anomalyKeys())
        }
        assertEquals("anomaly:task:$path", noticePlan(snapshot, settings, now).primary?.key)
    }

    @Test
    fun freshnessWindowTightenedToSevenMinutesToOutlastWorstCaseFullSync() {
        assertEquals(Duration.ofMinutes(7), noticeFreshness)
        val snapshot = fresh.copy(pending = listOf(PendingDecision("e42", check = true)))
        assertEquals("decision:e42", noticePlan(snapshot, settings, now.plus(Duration.ofMinutes(6)).plusSeconds(59)).primary?.key)
        assertNull(noticePlan(snapshot, settings, now.plus(Duration.ofMinutes(7))).primary)
    }

    @Test
    fun superConfirmedBlockerDrivesSessionNoticeAndLocalDialogEvenWhenStateIsStale() {
        val staleStateAt = now.minus(Duration.ofMinutes(8))
        val superAt = now.minusSeconds(10)
        val memory = JSONObject(
            """
            {
              "files": [{"name": "tasks/worker.md", "text": "# Worker\n- w-run"}],
              "followup": {
                "tasks/worker.md": {"status": "active", "worker": "w-run", "worker_created": "2026-12-03T08:00:00Z"}
              }
            }
            """.trimIndent(),
        )
        val staleState = JSONObject(
            """
            {
              "ok": true,
              "agents": [
                {"pane_id": "p:1", "name": "w-run", "session": "s1", "status": "working", "machine": ""},
                {"pane_id": "p:ordinary", "name": "shell-agent", "status": "blocked", "machine": ""}
              ],
              "machines": [{"id": "", "name": "Hub", "local": true, "online": true}]
            }
            """.trimIndent(),
        )
        val failedState = JSONObject("""{"ok": false, "agents": [], "machines": [{"id": "", "local": true}]}""")
        fun superWith(status: String) = JSONObject(
            """
            {
              "pending": [],
              "workers": [
                {"name": "w-run", "pane_id": "p:1", "session": "s1", "status": "$status", "quiet_ask": false, "created_at": "2026-12-03T08:00:00Z"}
              ]
            }
            """.trimIndent(),
        )

        val blockedSnapshot = CachedSnapshot(emptyMap(), null)
            .applyChanges(mapOf(Feed.STATE to staleState), emptySet(), staleStateAt)
            .applyChanges(mapOf(Feed.STATE to failedState), emptySet(), staleStateAt.plusSeconds(30))
            .applyChanges(mapOf(Feed.TASKS to memory, Feed.SUPER to superWith("blocked")), emptySet(), superAt)
        val dashboard = blockedSnapshot.project(now)

        assertEquals("wait", dashboard.tasks.single().status)
        val workerPane = dashboard.blocked.first { it.id == "p:1" }
        val ordinaryPane = dashboard.blocked.first { it.id == "p:ordinary" }
        assertEquals(superAt, workerPane.at)
        assertEquals(superAt, workerPane.statusFetchedAt)
        assertEquals(staleStateAt, ordinaryPane.statusFetchedAt)

        val plan = noticePlan(dashboard, settings, now)
        assertEquals(NoticeKind.Session, plan.primary?.kind)
        assertEquals("terminal:p:1:", plan.primary?.key)
        assertEquals(superAt, plan.primary?.fetchedAt)
        assertEquals(superAt, plan.primary?.updatedAt)
        assertEquals(listOf("terminal:p:1:"), plan.reminders.map { it.key })
        assertEquals(superAt.plus(noticeFreshness), plan.nextChangeAt)

        // Clearing via SUPER drops the local dialog observation, and a subsequent block gets a new timestamp.
        val clearedAt = now.minusSeconds(5)
        val clearedSnapshot = blockedSnapshot.applyChanges(mapOf(Feed.SUPER to superWith("working")), emptySet(), clearedAt)
        val clearedDash = clearedSnapshot.project(now)
        assertFalse(clearedDash.blocked.any { it.id == "p:1" })
        assertTrue(noticePlan(clearedDash, settings, now).reminders.isEmpty())

        val reblockedAt = now.minusSeconds(2)
        val reblockedDash = clearedSnapshot
            .applyChanges(mapOf(Feed.SUPER to superWith("blocked")), emptySet(), reblockedAt)
            .project(now)
        assertEquals(reblockedAt, reblockedDash.blocked.first { it.id == "p:1" }.at)
        assertEquals(reblockedAt, noticePlan(reblockedDash, settings, now).primary?.updatedAt)
    }

    private fun workflow(id: String, completed: Int, total: Int, updatedAt: Instant = now) = LeaderItem(
        id, state = "running", updatedAt = updatedAt,
        progress = LeaderProgress(
            observedAt = updatedAt, state = "observed",
            runs = listOf(WorkflowRun(id, started = completed, completed = completed, total = total)),
        ),
    )
}
