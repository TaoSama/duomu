duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get larkConvExt() { return larkConvExt; },
    get larkWorkerVisible() { return larkWorkerVisible; },
    get larkMatchesTerms() { return larkMatchesTerms; },
    get partitionLarkTaskRows() { return partitionLarkTaskRows; },
    get placeLarkGroup() { return placeLarkGroup; },
    get LARK_TASK_FOLD_KEY() { return LARK_TASK_FOLD_KEY; },
    get LARK_TASK_FADE_MS() { return LARK_TASK_FADE_MS; },
  };

  // Feishu message tasks run under the larkx connector or the built-in lark
  // bot; a worker's Conv is "<ext>:<chat>", so the prefix identifies the family.
  const LARK_EXT_IDS = ["larkx", "lark-bot"];
  const LARK_TASK_FOLD_KEY = "lark:tasks";
  // A finished task stays in the folder for this long, then the row fades out.
  const LARK_TASK_FADE_MS = 2 * 60 * 1000;

  const larkConvExt = (conv) => {
    const id = String(conv || "").split(":")[0];
    return LARK_EXT_IDS.includes(id) ? id : "";
  };

  // Searchable text for a Feishu task. The browser only ever receives the
  // worker summary, which carries title/topic/conv_name but never the full Task
  // body, so the haystack is built from those real summary fields plus the row's
  // own text; matching worker.task would always be undefined in production.
  function larkMatchesTerms(worker, row, terms) {
    if (!terms || !terms.length) return true;
    const hay = [
      row?.name, row?.presentation?.sub, row?.term, row?.cwd, row?.session,
      worker?.name, worker?.conv_name, worker?.conv, worker?.title, worker?.topic,
    ].filter((v) => v != null).join(" ").toLowerCase();
    return terms.every((word) => hay.includes(word));
  }

  // Live Feishu workers always show. An ended one shows only inside the fade
  // window measured from the hub's ended_at, so every tab counts down the same
  // way; a record without ended_at (older data) cannot be timed and stays out.
  const larkWorkerVisible = (worker, now = Date.now()) => {
    if (!larkConvExt(worker?.conv)) return false;
    if (!worker.ended) return true;
    const at = Date.parse(worker.ended_at || "");
    return Number.isFinite(at) && now - at <= LARK_TASK_FADE_MS;
  };

  // Split the current sidebar rows into Feishu folder members and the rest.
  // Live members keep their existing pane row (keyed by pane_id); a worker
  // whose pane is already reclaimed but still inside the fade window is handed
  // back separately so the caller can build a short-lived ended row.
  // Blocked (needs-you) and pinned rows stay in their own groups. isAttnRow
  // decides "needs you": in status view a muted-wait row carries bucket "idle"
  // yet is still a blocked decision (statusIsBlocked), so the caller injects
  // that predicate instead of relying on the bucket alone. isWorkerPinned
  // recovers the persisted hub pin from the worker's machine/kind/session even
  // after its pane row has been reclaimed, when no live row is left to read it.
  function partitionLarkTaskRows(workers, rows, now = Date.now(),
    isAttnRow = (row) => row.bucket === "attn", isWorkerPinned = () => false) {
    const all = workers || [];
    // Pin membership is decided BEFORE the ended-at fade filter: a pinned
    // Feishu worker survives past the two-minute window instead of vanishing
    // from 置顶 when its end time ages out.
    const pinnedCandidates = all.filter((w) => larkConvExt(w.conv) && isWorkerPinned(w));
    const visible = all.filter((w) => larkWorkerVisible(w, now) && !isWorkerPinned(w));
    const byPane = new Map();
    for (const w of visible) {
      if (w.pane_id) byPane.set(w.pane_id, w);
    }
    // Pane-level pinned/attention metadata, keyed the same way as live rows so
    // ended workers whose pane row still exists inherit its exclusion.
    const paneExcluded = new Set();
    for (const row of rows) {
      if (byPane.has(row.id) && (row.pinned || isAttnRow(row))) {
        paneExcluded.add(row.id);
      }
    }
    const movedIds = new Set();
    const live = [];
    for (const row of rows) {
      const worker = byPane.get(row.id);
      if (!worker) continue;
      if (isAttnRow(row) || row.pinned) continue;
      movedIds.add(row.id);
      live.push({ row, worker });
    }
    const livePaneIds = new Set(live.map(({ row }) => row.id));
    const hasNoLivePane = (w) =>
      !livePaneIds.has(w.pane_id) && !(w.pane_id && paneExcluded.has(w.pane_id));
    // Ended workers inside the fade window whose live pane row is gone get a
    // short-lived ended row in the folder.
    const ended = visible.filter((w) => w.ended && hasNoLivePane(w));
    // A pinned worker only needs a synthetic row once its pane row is truly
    // gone; while the pane still renders, the existing pinned row already sits
    // in 置顶 and must not be duplicated here.
    const renderedPaneIds = new Set(rows.map((r) => r.id));
    const pinnedOrphans = pinnedCandidates.filter((w) => !w.pane_id || !renderedPaneIds.has(w.pane_id));
    return { live, ended, movedIds, pinnedOrphans };
  }

  // Slot the virtual folder directly below 置顶. An empty 置顶 renders no
  // group, so the folder takes the same relative slot right below 需要你;
  // when neither group is present it leads the sidebar.
  function placeLarkGroup(groups, larkGroup) {
    if (!larkGroup) return groups;
    const pinnedAt = groups.findIndex((g) => g.key === "pinned");
    if (pinnedAt >= 0) {
      groups.splice(pinnedAt + 1, 0, larkGroup);
      return groups;
    }
    const attnAt = groups.findIndex((g) => g.key === "attn");
    groups.splice(attnAt < 0 ? 0 : attnAt + 1, 0, larkGroup);
    return groups;
  }
});
