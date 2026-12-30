// Frozen origin-session attribution for worker report rows.
//
// The hub snapshots the report's source session (title / localized agent
// name / frozen machine name / worker generation) onto the entry, so the row
// can name where the report came from even after the worker is replaced.
// Navigation must stay generation-safe: a live pane only by exact pane id,
// and a history record only when both worker name and creation time match.
(() => {
  "use strict";

  // Returns { kind: "pane" | "history", id } only on an exact match; null
  // means the source session cannot be located and the row stays inert.
  function resolveReportSource(rs, deps = {}) {
    if (!rs || typeof rs !== "object") return null;
    if (rs.pane_id) {
      const live = typeof deps.findPane === "function" ? deps.findPane(rs.pane_id) : null;
      if (live && live.pane_id === rs.pane_id) return { kind: "pane", id: rs.pane_id };
    }
    const rows = Array.isArray(deps.hist) ? deps.hist : [];
    const hit = rows.find((row) => row
      && row.name === rs.worker
      && rs.created_at
      && row.worker_created_at === rs.created_at);
    return hit && hit.id ? { kind: "history", id: hit.id } : null;
  }

  function reportSourceHref(rs, deps = {}) {
    const target = resolveReportSource(rs, deps);
    if (!target) return "";
    return `#/${target.kind === "pane" ? "p" : "h"}/${encodeURIComponent(target.id)}`;
  }

  function reportSourceOriginHTML(rs, esc) {
    if (!rs || typeof rs !== "object") return "";
    const title = String(rs.title ?? "").trim();
    const metadata = [rs.agent, rs.machine].map(value => String(value ?? "").trim()).filter(Boolean).join(" · ");
    if (!title && !metadata) return "";
    const prefix = globalThis.DuomuI18n?.t("chat.reportSourcePrefix", undefined, "来源会话：") ?? "来源会话：";
    const shortPrefix = globalThis.DuomuI18n?.t("chat.reportSourceShort", undefined, "来自 ") ?? "来自 ";
    const escapedTitle = esc(title);
    const titleHTML = title ? `<span class="report-source-title" title="${escapedTitle}">${escapedTitle}</span>` : "";
    const metaHTML = metadata ? `<span class="report-source-meta" title="${esc(metadata)}">${title ? " · " : ""}${esc(metadata)}</span>` : "";
    return `<span class="report-source"><span class="report-source-prefix"><span class="narrow-hide">${esc(prefix)}</span><span class="narrow-only">${esc(shortPrefix)}</span></span><span class="report-source-details">${titleHTML}${metaHTML}</span></span>`;
  }

  const api = {
    resolve: resolveReportSource,
    href: reportSourceHref,
    originHTML: reportSourceOriginHTML,
  };
  globalThis.duomuReportSource = api;
  if (typeof window !== "undefined") window.duomuReportSource = api;
})();
