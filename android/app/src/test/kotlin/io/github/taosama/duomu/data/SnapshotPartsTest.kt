package io.github.taosama.duomu.data

import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.time.Duration
import java.time.Instant
import java.time.ZoneId
import java.time.ZoneOffset

class SnapshotPartsTest {
    private val now = Instant.parse("2026-12-03T09:00:00Z")

    @Test
    fun pendingNullAndOmittedLeadersAreAuthoritativeClears() {
        val populated = SnapshotParts(superView = json("""
            {
              "pending": [
                {"id":"e10","at":"2026-12-03T16:00:00+08:00","summary":"合并回执","check":true,"explicit":true},
                {"id":"e11","at":"2026-12-03T08:00:00Z","options":["  照原文  ","重试"],"require_choice":true},
                {"id":"e10","check":true}
              ],
              "leaders":[{"id":"l2","state":"running","title":"工作流"}],
              "workbench":true
            }
        """), pendingFetchedAt = now)
        val current = populated.project(now)
        assertEquals(listOf("e10", "e11"), current.pending.map { it.id })
        assertEquals(now.minusSeconds(3600), current.pending.first().at)
        assertEquals("  照原文  ", current.pending.last().options.first())
        assertTrue(current.pending.first().canAcknowledge)
        assertTrue(current.pending.last().requireChoice)
        assertFalse(current.pending.last().copy(check = true).canAcknowledge)
        assertFalse(current.pending.first().copy(options = listOf("继续")).canAcknowledge)
        assertTrue(current.workbenchEnabled)
        val leader = current.leaders.single()
        assertEquals("l2", leader.id)
        assertTrue(leader.active)
        assertTrue(leader.copy(state = "waiting_human").active)
        assertFalse(leader.copy(state = "completed").active)

        val cleared = populated.copy(superView = json("""{"pending":null,"workers":[]}""")).project(now)
        assertTrue(cleared.pending.isEmpty())
        assertTrue(cleared.leaders.isEmpty())
    }

    @Test
    fun expiryDatesApplyOnlyToOrdinaryOptionsAndDoNotOverrideHubPresence() {
        val dashboard = SnapshotParts(superView = json("""
            {"pending":[
              {"id":"e10","at":"2026-11-24T09:00:00Z","options":["继续"]},
              {"id":"e11","at":"2026-11-24T09:00:00Z","check":true},
              {"id":"e12","at":"2026-11-24T09:00:00Z","options":["继续"],"require_choice":true},
              {"id":"e13","at":"2026-11-26T09:00:00Z","options":["继续"]},
              {"id":"e14","at":"0001-01-01T00:00:00Z","options":["继续"]}
            ]}
        """)).project(now)
        assertEquals(listOf("e10", "e11", "e12", "e13", "e14"), dashboard.pending.map { it.id })
        assertEquals(Instant.parse("2026-12-01T09:00:00Z"), dashboard.pending.first().expiresAt)
        assertNull(dashboard.pending[1].expiresAt)
        assertNull(dashboard.pending[2].expiresAt)
        assertNull(dashboard.pending.last().at)
    }

    @Test
    fun attentionIncludesOnlyMainPendingAndUnmutedPromptsAcrossMachines() {
        val snapshot = SnapshotParts(
            superView = json("""{"pending":[{"id":"main"}],"other_pending":[{"id":"other"}]}"""),
            state = json("""
                {"ok":true,"agents":[
                  {"pane_id":"p","status":"blocked"},
                  {"pane_id":"p@remote","machine":"remote","status":"blocked","archived":true},
                  {"pane_id":"quiet","status":"blocked","quiet_ask":true},
                  {"pane_id":"muted","status":"blocked","ask_muted":true}
                ]}
            """),
        ).project(now)
        assertEquals(listOf("p", "p@remote"), snapshot.blocked.map { it.id })
        assertEquals(3, snapshot.statusCounts().attentionTotal)
    }

    @Test
    fun failedStateKeepsPanesButUpdatesNodeOnlineStatus() {
        val lastGood = json("""
            {
              "ok":true,
              "agents":[
                {"pane_id":"worker:1","status":"working","machine":""},
                {"pane_id":"worker:2@runner","status":"blocked","machine":"runner","name":"runner-test"},
                {"pane_id":"worker:3@runner","status":"blocked","machine":"runner","archived":true}
              ],
              "machines":[{"id":"","name":"Hub","local":true,"online":false},{"id":"runner","name":"Runner","online":true}]
            }
        """)
        val parts = SnapshotParts(
            state = lastGood,
            stateFetchedAt = now,
            asks = mapOf("worker:2@runner" to json("""
                {"asking":true,"sig":"current","approval":{"title":"运行测试","question":"检查日志？","screen":"完整终端文本"}}
            """)),
        )
        val healthy = parts.project(now)
        assertTrue(healthy.stateAvailable)
        assertEquals(LOCAL_NODE_ID, healthy.nodes.first().id)
        assertTrue(healthy.nodes.first().online)
        assertEquals(1, healthy.nodes.first().sessions)
        // Archived blocked panes still count toward 待你回复, matching web panePrompts(),
        // while activeBlocked excludes them so reminders/widgets/ask details stay unpolluted.
        assertEquals(
            listOf("worker:2@runner", "worker:3@runner"),
            healthy.blocked.map { it.id },
        )
        assertEquals(2, healthy.statusCounts().awaitingReply)
        assertEquals(listOf("worker:2@runner"), healthy.activeBlocked.map { it.id })
        assertTrue(healthy.blocked.first { it.id == "worker:3@runner" }.archived)
        val asked = healthy.blocked.first { it.id == "worker:2@runner" }
        assertEquals("检查日志？", asked.summary)
        assertEquals("current", asked.sig)

        val failed = parts.copy(
            state = json("""{"ok":false,"error":"unavailable","agents":[],"machines":[{"id":"","local":true},{"id":"runner","name":"Runner","online":false}]}"""),
            lastGoodState = lastGood,
        ).project(now.plusSeconds(4))
        assertFalse(failed.stateAvailable)
        assertTrue(failed.nodes.none { it.online })
        assertTrue(failed.blocked.map { it.id }.contains("worker:2@runner"))
        assertEquals(now, failed.stateFetchedAt)

        val withoutAsk = parts.copy(asks = mapOf("worker:2@runner" to json("""{"asking":false}"""))).project(now)
        val unasked = withoutAsk.blocked.first { it.id == "worker:2@runner" }
        assertEquals("runner-test", unasked.title)
        assertEquals("", unasked.sig)
    }

    @Test
    fun quietAsksStayWorkingAndOutOfTerminalBlockers() {
        val state = json("""
            {"ok":true,"agents":[
              {"name":"reviewer","pane_id":"worker:1","status":"blocked","quiet_ask":true},
              {"name":"ordinary","pane_id":"worker:2","status":"blocked"}
            ]}
        """)
        val parts = SnapshotParts(
            state = state,
            memory = json("""{"files":[{"name":"tasks/check.md","text":"# Check reviewer"}]}"""),
            superView = json("""{"workers":[
                {"name":"reviewer","pane_id":"worker:1","status":"blocked","quiet_ask":true}
            ]}"""),
        )
        val result = parts.project(now)
        assertEquals(listOf("worker:2"), result.blocked.map { it.id })
        assertEquals("work", result.tasks.single().status)
        assertEquals("work", parts.copy(state = null).project(now).tasks.single().status)
        val observed = observeStateDialogs(state, null, null, now).getJSONObject("observed_dialogs")
        assertFalse(observed.has("worker:1"))
        assertTrue(observed.has("worker:2"))
    }

    @Test
    fun statusAndQuietAskPairByFresherFrameAndPreserveUnmatchedPanes() {
        val t1 = now.minusSeconds(10)
        val t2 = now
        val memory = json("""
            {
              "files": [{"name": "tasks/check.md", "text": "# Check"}],
              "followup": {"tasks/check.md": {"worker": "reviewer", "worker_created": "2026-12-03T08:00:00Z"}}
            }
        """)
        val staleBlockedState = json("""
            {
              "ok": true,
              "agents": [
                {"name": "reviewer", "pane_id": "worker:1", "session": "s1", "status": "blocked", "quiet_ask": false},
                {"name": "external", "pane_id": "other:2", "status": "blocked", "quiet_ask": false}
              ]
            }
        """)
        // Newer super with quiet_ask=true clears stale non-quiet blocked worker without hiding unrelated panes.
        val quietSuper = json("""
            {"workers": [
              {"name": "reviewer", "pane_id": "worker:1", "session": "s1", "status": "blocked", "quiet_ask": true, "created_at": "2026-12-03T08:00:00Z"}
            ]}
        """)
        val quietProjection = SnapshotParts(
            state = staleBlockedState,
            memory = memory,
            superView = quietSuper,
            pendingFetchedAt = t2,
            stateFetchedAt = t1,
            tasksFetchedAt = t2,
        ).project(now)
        assertEquals("work", quietProjection.tasks.single().status)
        assertEquals(listOf("other:2"), quietProjection.blocked.map { it.id })

        // Newer super escalating from quiet_ask=true to real blocked (quiet_ask=false) uses super's pair.
        val staleQuietState = json("""
            {"ok": true, "agents": [
              {"name": "reviewer", "pane_id": "worker:1", "session": "s1", "status": "blocked", "quiet_ask": true}
            ]}
        """)
        val escalatedSuper = json("""
            {"workers": [
              {"name": "reviewer", "pane_id": "worker:1", "session": "s1", "status": "blocked", "quiet_ask": false, "created_at": "2026-12-03T08:00:00Z"}
            ]}
        """)
        val escalated = SnapshotParts(
            state = staleQuietState,
            memory = memory,
            superView = escalatedSuper,
            pendingFetchedAt = t2,
            stateFetchedAt = t1,
            tasksFetchedAt = t2,
        ).project(now)
        assertEquals("wait", escalated.tasks.single().status)
        assertEquals(listOf("worker:1"), escalated.blocked.map { it.id })

        // Blank pane status falls back to super's (status, quiet_ask) pair instead of mixing pane.quiet_ask.
        val blankPaneState = json("""
            {"ok": true, "agents": [
              {"name": "reviewer", "pane_id": "worker:1", "session": "s1", "status": "", "quiet_ask": false}
            ]}
        """)
        val blankPaneFallback = SnapshotParts(
            state = blankPaneState,
            memory = memory,
            superView = quietSuper,
            pendingFetchedAt = t1,
            stateFetchedAt = t2,
            tasksFetchedAt = t2,
        ).project(now)
        assertEquals("work", blankPaneFallback.tasks.single().status)
        assertTrue(blankPaneFallback.blocked.isEmpty())

        // Session mismatch on the same pane_id does not let a worker override an unrelated pane.
        val mismatchedSessionSuper = json("""
            {"workers": [
              {"name": "reviewer", "pane_id": "worker:1", "session": "s2", "status": "working", "created_at": "2026-12-03T08:00:00Z"}
            ]}
        """)
        val mismatched = SnapshotParts(
            state = staleBlockedState,
            memory = memory,
            superView = mismatchedSessionSuper,
            pendingFetchedAt = t2,
            stateFetchedAt = t1,
            tasksFetchedAt = t2,
        ).project(now)
        assertEquals(listOf("worker:1", "other:2"), mismatched.blocked.map { it.id })
    }

    @Test
    fun tasksMatchCurrentWorkersByGenerationAndDeliveriesByExactPath() {
        val taskData = json("""
            {
              "files":[
                {"name":"tasks/companion.md","text":"# companion · 伴侣任务（#t42）\n- 目标：覆盖通知。收尾。\n- 下一步：核对构建\n- 12:20 待你确认","projects":[{"id":"project","name":"组件"}]},
                {"name":"tasks/legacy.md","text":"# legacy\n- 目标：整理收件箱。核对通知。\n- next compile-bot\n- 12:20 待发版"},
                {"name":"tasks/done/completed.md"},
                {"name":"tasks/sub/hidden.md"},
                {"name":"tasks/halted.md","text":"# 已停","projects":[]},
                {"name":"tasks/settled.md","text":"# 回执任务\n- 12:20 待你确认"}
              ],
              "followup":{
                "tasks/companion.md":{"status":"waiting","decision":"e80","worker":"review","worker_created":"2026-12-02T09:00:00Z","long":true,"next_at":"2026-12-04T09:00:00+08:00"},
                "tasks/halted.md":{"status":"closed","closed_at":"2026-12-03T08:00:00Z"},
                "tasks/settled.md":{"status":"waiting","decision":"e79","waiting":true}
              }
            }
        """)
        val superView = json("""
            {
              "pending":[{"id":"e80","task":"review","summary":"确认交付","check":true}],
              "workers":[
                {"name":"review","pane_id":"p:1@old","created_at":"2026-12-02T09:00:00Z","status":"idle","ended":true},
                {"name":"review","pane_id":"p:2@new","created_at":"2026-12-03T09:00:00Z","status":"working"},
                {"name":"compile-bot","pane_id":"p:5@runner","created_at":"2026-12-02T09:00:00Z","status":"compacting"}
              ]
            }
        """)
        val delivery = json("""
            {
              "status":"current",
              "pr":{"title":"编译通过","number":42,"base":"main","head_ref":"feat/app","files":3},
              "branch":{"name":"feat/app","sha":"f00"},
              "change":{"title":"应用构建","head":"f00","base":"e00"},
              "artifacts":[{"path":"/tmp/report.html","kind":"html","name":"报告","version":"f00","old":true,"captured":"2026-12-03T08:45:00Z"}]
            }
        """)
        val dashboard = SnapshotParts(
            memory = taskData, superView = superView, pendingFetchedAt = now, tasksFetchedAt = now,
            deliveries = mapOf("tasks/companion.md" to delivery),
        ).project(now)
        val (task, legacy, settled) = dashboard.tasks
        assertEquals(listOf("wait", "work", "idle"), dashboard.tasks.map { it.status })
        assertEquals("伴侣任务", task.title)
        assertEquals("核对构建", task.summary)
        assertTrue(task.long)
        assertEquals("e80", task.decision)
        assertEquals(Instant.parse("2026-12-04T01:00:00Z"), task.nextAt)
        assertEquals("old", task.machineId)
        assertEquals("PR #42 · 编译通过", task.delivery?.summary)
        assertEquals(true, task.delivery?.artifacts?.single()?.old)
        assertEquals("组件", task.projects.single().name)
        assertEquals("tasks/companion.md", dashboard.pending.single().taskPath)
        assertEquals("伴侣任务", dashboard.pending.single().displayTitle)
        assertEquals("确认交付", dashboard.pending.single().summary)
        assertEquals("old", dashboard.pending.single().machineId)
        assertEquals("整理收件箱", legacy.title)
        assertEquals("runner", legacy.machineId)
        assertEquals("", settled.decision)
        assertNull(legacy.delivery)
        // Web task panel counts every root tasks/<name>.md file regardless of followup state;
        // tasks/done/ and nested paths are excluded by the same path predicate.
        assertEquals(4, dashboard.openTaskCount)
        assertEquals(4, dashboard.statusCounts().inProgress)
    }

    @Test
    fun projectsInboxChannelsWorkflowAndEnabledTimersFromRealWireShapes() {
        val dashboard = SnapshotParts(
            superView = json("""
                {"leaders":[{"id":"run-1","parent":"root","pane":"p:3@runner","state":"running",
                 "child_counts":{"completed":3,"total":5},"progress":{"state":"observed","observed_at":"2026-12-03T08:30:00Z",
                  "runs":[{"run":"wf_alpha","state":"running","started":16,"completed":13,"failed":2,"total":20},
                          {"run":"wf_unknown","state":"running","started":2,"completed":1,"failed":0,"partial":true}]
                 }}]}
            """),
            state = json("""{"ok":true,"agents":[{"pane_id":"p:3@runner","machine":"runner"}],"machines":[{"id":"runner","name":"Runner","online":true}]}"""),
            inbox = json("""
                {"convs":[
                  {"id":"chat:demo","ext":"chat","chat":"demo","name":"评审","at_me":true,"unread":3},
                  {"id":"chat:hidden","ext":"chat","chat":"hidden","hidden":true,"unread":8}
                ],"channels":{"github":{"label":"GitHub","on":true,"view":{"items":[
                  {"id":"pr_42","title":"检查更新","repo":"demo/sample","unread":true},
                  {"id":"pr_99","title":"归档","unread":true,"done_at":"2026-12-03T08:00:00Z"}
                ]}}}}
            """),
            timers = json("""
                {"timers":[{"id":"b","spec":"every 3h","text":"稍后提醒","enabled":false},
                           {"id":"a","spec":"weekdays 17:15","text":"检查构建","enabled":true,"next_run":"2026-12-03T17:15:00+08:00"},
                           {"id":"c","spec":"daily 18:00","text":"记录状态","enabled":true,"next_run":"2026-12-03T18:00:00+08:00"}]}
            """),
        ).project(now)
        val leader = dashboard.leaders.single()
        assertEquals(ChildCounts(3, 5), leader.children)
        assertEquals("runner", leader.machineId)
        assertEquals(now.minusSeconds(1800), leader.updatedAt)
        assertEquals("observed", leader.progress?.state)
        val runs = requireNotNull(leader.progress).runs
        assertEquals(13, runs.first().completed)
        assertEquals(2, runs.first().failed)
        assertEquals(20, runs.first().total)
        assertTrue(runs.last().partial)
        assertNull(runs.last().total)
        assertEquals(listOf("chat:demo", "github:pr_42"), dashboard.inbox.map { it.id })
        assertEquals("pr_42", dashboard.inbox.last().chat)
        assertEquals("GitHub", dashboard.inboxChannels.single().label)
        assertEquals(listOf("a", "c", "b"), dashboard.timers.map { it.id })
        assertEquals(Instant.parse("2026-12-03T09:15:00Z"), dashboard.timers.first().nextRun)
    }

    @Test
    fun completedUsesLocalMidnightAndDropsCachedPriorDay() {
        val data = json("""
            {"tasks":[
              {"path":"tasks/done/first.md","title":"提案","at":"2026-12-02T16:00:00Z"},
              {"path":"tasks/done/last.md","title":"交付","at":"2026-12-03T15:59:59Z"},
              {"path":"tasks/done/next.md","title":"核对","at":"2026-12-03T16:00:00Z"},
              {"path":"tasks/just-closed.md","title":"刚关闭","at":"2026-12-03T00:00:00Z"},
              {"path":"notes/other.md","title":"非任务","at":"2026-12-03T00:00:00Z"},
              {"path":"tasks/done/../escaped.md","title":"无效路径","at":"2026-12-03T00:00:00Z"}
            ]}
        """)
        val snapshot = SnapshotParts(completed = data)
        val zone = ZoneOffset.ofHours(8)
        assertEquals(
            listOf("tasks/done/last.md", "tasks/just-closed.md", "tasks/done/first.md"),
            snapshot.project(now, zone).completed.map { it.path },
        )
        assertEquals(
            listOf("tasks/done/next.md"),
            snapshot.project(now.plus(Duration.ofDays(1)), zone).completed.map { it.path },
        )
        val dst = localDayWindow(Instant.parse("2026-03-08T16:00:00Z"), ZoneId.of("America/New_York"))
        assertEquals("2026-03-08T00:00:00-05:00", dst.from)
        assertEquals("2026-03-09T00:00:00-04:00", dst.to)
        assertEquals(Duration.ofHours(23), Duration.between(Instant.parse(dst.from), Instant.parse(dst.to)))
    }

    @Test
    fun compactSuperPayloadPreservesServerActivityAndSanitizesFields() {
        val compact = json("""
            {
              "pending": [{"id":"e10","at":"2026-12-03T08:50:00Z","summary":"确认发版","options":["继续","取消"]}],
              "workers": [{"name":"w1","kind":"codex","status":"blocked","pane_id":"w1:p1","created_at":"2026-12-03T08:00:00Z"}],
              "leaders": [{"id":"l1","state":"running","title":"发布","card":"e9","pane":"w1:p1"}],
              "workbench": true,
              "activity": {
                "cards": {"e9":"2026-12-03T08:40:00Z","bad":"not-a-timestamp"},
                "dialogs": {
                  "w1:p1": {"at":"2026-12-03T08:45:00Z","sig":"sig-1","done":false,"secret":"drop-me"},
                  "w2:p2": {"at":"2026-12-03T08:46:00Z","sig":"sig-2","done":true}
                }
              }
            }
        """)
        val projected = io.github.taosama.duomu.sync.projectPayload(io.github.taosama.duomu.sync.Feed.SUPER, compact)
        val activity = projected.getJSONObject("activity")
        assertEquals("2026-12-03T08:40:00Z", activity.getJSONObject("cards").getString("e9"))
        assertFalse(activity.getJSONObject("cards").has("bad"))
        val dialog = activity.getJSONObject("dialogs").getJSONObject("w1:p1")
        assertEquals("sig-1", dialog.getString("sig"))
        assertFalse(dialog.has("secret"))

        val state = json("""
            {
              "ok": true,
              "agents": [{"pane_id":"w1:p1","status":"blocked","name":"w1","machine":""}],
              "machines": [{"id":"","name":"Hub","local":true,"online":true}]
            }
        """)
        val dashboard = SnapshotParts(superView = projected, state = state, pendingFetchedAt = now, stateFetchedAt = now)
            .project(now)
        assertEquals(listOf("e10"), dashboard.pending.map { it.id })
        assertEquals(Instant.parse("2026-12-03T08:40:00Z"), dashboard.leaders.single().updatedAt)
        assertEquals("sig-1", dashboard.blocked.single().sig)
        assertEquals(Instant.parse("2026-12-03T08:45:00Z"), dashboard.blocked.single().at)
        assertTrue(dashboard.workbenchEnabled)

        // Legacy Hub payload with entries and no prebuilt activity still projects identically.
        val legacy = json("""
            {
              "leaders": [{"id":"l1","state":"running","title":"发布","card":"e9","pane":"w1:p1"}],
              "entries": [
                {"id":"e9","at":"2026-12-03T08:40:00Z"},
                {"id":"e12","at":"2026-12-03T08:45:00Z","ask":{"pane":"w1:p1","sig":"sig-1"}}
              ]
            }
        """)
        val legacyActivity = projectSuperActivity(legacy)
        assertEquals("2026-12-03T08:40:00Z", legacyActivity.getJSONObject("cards").getString("e9"))
        assertEquals("sig-1", legacyActivity.getJSONObject("dialogs").getJSONObject("w1:p1").getString("sig"))
    }

    private fun json(source: String) = JSONObject(source.trimIndent())
}
