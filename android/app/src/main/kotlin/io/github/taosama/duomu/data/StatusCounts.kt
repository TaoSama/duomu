package io.github.taosama.duomu.data

/**
 * The four counters shared by the home cards, the keep-alive notification bar and the SuperX
 * capsule. Each field uses the exact predicate the web UI uses:
 * - [pendingConfirm]: super `pending` entries — web "待你确认";
 * - [awaitingReply]: blocked panes without quiet_ask or ask_muted — web "待你回复" (archived panes included);
 * - [inProgress]: root task files matching `tasks/[^/]+\.md` — web task panel "进行中";
 * - [completedToday]: archived task files completed inside the local midnight window — web "今日完成".
 */
data class CompanionStatusCounts(
    val pendingConfirm: Int,
    val awaitingReply: Int,
    val inProgress: Int,
    val completedToday: Int,
    val onlineComputers: Int,
    val totalComputers: Int,
) {
    val attentionTotal: Int get() = pendingConfirm + awaitingReply
}

fun Dashboard.statusCounts(): CompanionStatusCounts = CompanionStatusCounts(
    pendingConfirm = pending.size,
    awaitingReply = blocked.size,
    inProgress = openTaskCount,
    completedToday = completed.size,
    onlineComputers = onlineComputerCount,
    totalComputers = nodes.size,
)
