globalThis.duomuSearchTaskQuery = (() => {
  "use strict";

  const FILTER = { BLOCKED: "blocked", ACTIVE: "active", ENDED: "ended", HISTORY: "history" };
  const prefixes = new Map([
    ["等我", FILTER.BLOCKED], ["等我处理", FILTER.BLOCKED], ["待确认", FILTER.BLOCKED], ["blocked", FILTER.BLOCKED], ["status:blocked", FILTER.BLOCKED],
    ["进行中", FILTER.ACTIVE], ["在跑", FILTER.ACTIVE], ["active", FILTER.ACTIVE], ["running", FILTER.ACTIVE], ["status:active", FILTER.ACTIVE],
    ["已结束", FILTER.ENDED], ["已完成", FILTER.ENDED], ["ended", FILTER.ENDED], ["done", FILTER.ENDED], ["status:ended", FILTER.ENDED],
    ["已归档", FILTER.HISTORY], ["归档", FILTER.HISTORY], ["archived", FILTER.HISTORY], ["status:archived", FILTER.HISTORY],
  ]);

  function parse(raw) {
    const text = String(raw || "").trim();
    if (!text) return { status: "", textQuery: "" };
    const parts = text.split(/\s+/);
    const status = prefixes.get(parts[0].toLowerCase()) || "";
    return { status, textQuery: status ? parts.slice(1).join(" ") : text };
  }

  function bucket(status, ended) {
    if (ended || status === "done" || status === "gone" || status === "failed") return FILTER.ENDED;
    if (status === "blocked" || status === "muted-wait") return FILTER.BLOCKED;
    return FILTER.ACTIVE;
  }

  function matches(filter, task) {
    if (!filter) return true;
    // The archived query term selects persisted transcripts, not native archives.
    if (filter === FILTER.HISTORY) return !!task.history_id;
    return task.bucket === filter;
  }

  return { parse, bucket, matches };
})();
