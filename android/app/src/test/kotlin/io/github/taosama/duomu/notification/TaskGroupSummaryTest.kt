package io.github.taosama.duomu.notification

import io.github.taosama.duomu.data.ProjectItem
import io.github.taosama.duomu.data.TaskItem
import org.junit.Assert.assertEquals
import org.junit.Test
import java.time.Instant

class TaskGroupSummaryTest {

    private val t0 = Instant.parse("2026-12-06T03:46:00Z")

    @Test
    fun groupsTasksIdenticallyToWebTasksJsAndFormatsLabelFirstHeadline() {
        val collie = ProjectItem("p-collie", "collie")
        val other = ProjectItem("p-other", "other")
        val tasks = listOf(
            TaskItem("tasks/a.md", title = "android-keepalive-island", projects = listOf(collie, other), updatedAt = t0),
            TaskItem("tasks/b.md", title = "devbox-android-env", projects = listOf(collie), updatedAt = t0.minusSeconds(480)),
            TaskItem("tasks/c.md", title = "cleanup-test-threads", projects = listOf(collie), updatedAt = t0.minusSeconds(1560)),
            // Duplicate project IDs still classify as multi because web/tasks.js checks projects.length > 1.
            TaskItem("tasks/d.md", title = "dup-multi", projects = listOf(collie, collie), updatedAt = t0.minusSeconds(2000)),
            TaskItem("tasks/e.md", title = "unknown-task", projects = emptyList(), updatedAt = t0.minusSeconds(3000)),
        )

        val summary = summarizeTaskGroups(tasks)
        assertEquals(listOf("project:p-collie", "multi", "unknown"), summary.groups.map { it.key })
        assertEquals(listOf("collie", "跨项目", "未识别项目"), summary.groups.map { it.name })
        assertEquals(listOf(2, 2, 1), summary.groups.map { it.count })
        assertEquals("collie 2 · 跨项目 2 · 其余 1", summary.formatHeadline(restLabel = { "其余 $it" }))
        assertEquals(
            listOf("android-keepalive-island", "devbox-android-env", "cleanup-test-threads"),
            summary.recent.map { it.title },
        )
        assertEquals("跨项目", summary.recent.first().groupName)
    }

    @Test
    fun disambiguatesSharedProjectNamesWithContextAndOrdersSingleBeforeMultiBeforeUnknown() {
        val devbox = ProjectItem("id-1", "collie", context = "devbox")
        val mac = ProjectItem("id-2", "collie", context = "mac")
        val alpha = ProjectItem("id-3", "alpha")
        val tasks = listOf(
            TaskItem("tasks/u.md", title = "u", projects = emptyList()),
            TaskItem("tasks/m.md", title = "m", projects = listOf(devbox, alpha)),
            TaskItem("tasks/mac.md", title = "mac", projects = listOf(mac)),
            TaskItem("tasks/dev.md", title = "dev", projects = listOf(devbox)),
            TaskItem("tasks/a.md", title = "a", projects = listOf(alpha)),
        )

        val summary = summarizeTaskGroups(tasks)
        assertEquals(
            listOf("alpha", "collie · devbox", "collie · mac", "跨项目", "未识别项目"),
            summary.groups.map { it.name },
        )
        assertEquals("alpha 1 · collie · devbox 1 · 其余 3", summary.formatHeadline(restLabel = { "其余 $it" }))
    }

    @Test
    fun closedFollowupEntriesAreExcludedFromOpenGroups() {
        val collie = ProjectItem("p-collie", "collie")
        val tasks = listOf(
            TaskItem("tasks/open.md", title = "open", projects = listOf(collie), followupStatus = "open"),
            TaskItem("tasks/closed.md", title = "closed", projects = listOf(collie), followupStatus = "closed"),
        )
        val summary = summarizeTaskGroups(tasks, openTaskCount = 1)
        assertEquals(1, summary.totalCount)
        assertEquals("collie 1", summary.formatHeadline(restLabel = { "其余 $it" }))
    }

    @Test
    fun dropsParentDirectoryFromProjectContextKeepingOnlyMachineName() {
        val linux = ProjectItem("id-1", "collie", context = "~/Workspaces · linux")
        val hashed = ProjectItem("id-2", "collie", context = "Workspaces · 1a2b3c4d · mac")
        val dirOnly = ProjectItem("id-3", "collie", context = "~/Workspaces")
        val tasks = listOf(
            TaskItem("tasks/a.md", title = "a", projects = listOf(linux)),
            TaskItem("tasks/b.md", title = "b", projects = listOf(hashed)),
            TaskItem("tasks/c.md", title = "c", projects = listOf(dirOnly)),
        )

        val summary = summarizeTaskGroups(tasks)
        assertEquals(
            listOf("collie", "collie · linux", "collie · mac"),
            summary.groups.map { it.name },
        )
        assertEquals("linux", conciseProjectContext("~/Workspaces · linux"))
        assertEquals("mac", conciseProjectContext("Workspaces · 1a2b3c4d · mac"))
        assertEquals("linux", conciseProjectContext("linux"))
        assertEquals("", conciseProjectContext("~/Workspaces"))
        assertEquals("", conciseProjectContext("Workspaces · 1a2b3c4d"))
    }
}
