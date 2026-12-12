// Frozen origin-session attribution for worker report rows.
//
// The hub snapshots the report's source session (title / localized agent
// name / frozen machine name / worker generation) onto the entry, so the row
// can name where the report came from even after the worker is replaced.
// Navigation must stay generation-safe: a live pane only by exact pane id,
// and a history record only when both worker name and creation time match.
(() => {
  "use strict";

  const tx = (key, fallback, vars) => {
    if (globalThis.CollieI18n?.t) return globalThis.CollieI18n.t(key, vars, fallback);
    return fallback.replace(/\{(\w+)\}/g, (_, name) => (vars && vars[name] != null ? String(vars[name]) : ""));
  };

  function reportSourceLabel(rs) {
    if (!rs || typeof rs !== "object") return "";
    const where = [rs.title, rs.agent, rs.machine]
      .map((value) => String(value ?? "").trim())
      .filter(Boolean)
      .join(" · ");
    if (!where) return "";
    return tx("chat.reportSourceLine", "来源会话：{where}", { where });
  }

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
    const label = reportSourceLabel(rs);
    if (!label) return "";
    const escaped = esc(label);
    return `<span class="report-source" title="${escaped}">${escaped}</span>`;
  }

  const api = {
    label: reportSourceLabel,
    resolve: resolveReportSource,
    href: reportSourceHref,
    originHTML: reportSourceOriginHTML,
  };
  globalThis.collieReportSource = api;
  if (typeof window !== "undefined") window.collieReportSource = api;
})();
