/* Pure helpers for Agent session full-text search & context reader. */
((global) => {
  "use strict";

  const reEsc = (s) => String(s || "").replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  const defaultEsc = (s) => String(s ?? "")
    .replace(/&/g, "&amp;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;")
    .replace(/"/g, "&quot;");

  function splitTerms(query, caseSensitive = false) {
    const seen = new Set();
    const out = [];
    for (const raw of String(query || "").trim().split(/\s+/)) {
      if (!raw) continue;
      const key = caseSensitive ? raw : raw.toLowerCase();
      if (seen.has(key)) continue;
      seen.add(key);
      out.push(raw);
    }
    return out.sort((a, b) => b.length - a.length);
  }

  function highlightTermsHTML(text, query, caseSensitive = false, escFn = defaultEsc) {
    const src = String(text || "");
    const terms = splitTerms(query, caseSensitive);
    if (!src || !terms.length) return escFn(src);
    const re = new RegExp("(" + terms.map(reEsc).join("|") + ")", caseSensitive ? "g" : "gi");
    let out = "";
    let pos = 0;
    for (const m of src.matchAll(re)) {
      if (m.index > pos) out += escFn(src.slice(pos, m.index));
      if (!m[0]) continue;
      out += `<mark>${escFn(m[0])}</mark>`;
      pos = m.index + m[0].length;
    }
    if (pos < src.length) out += escFn(src.slice(pos));
    return out;
  }

  // Neutralize remote http(s) images in rendered historical Markdown so reading
  // old transcripts never triggers unintended outbound requests.
  function sanitizeContextMarkdownHTML(html, placeholderFn) {
    const src = String(html || "");
    if (!src) return "";
    const makeLabel = typeof placeholderFn === "function"
      ? placeholderFn
      : (alt) => `[外部图片已隐藏${alt ? "：" + alt : ""}]`;
    return src.replace(/<img\b([^>]*)>/gi, (full, attrs) => {
      const srcMatch = attrs.match(/\bsrc\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s>]+))/i);
      const url = (srcMatch && (srcMatch[1] ?? srcMatch[2] ?? srcMatch[3]) || "").trim();
      if (!/^https?:\/\//i.test(url) && !/^\/\//.test(url)) return full;
      const altMatch = attrs.match(/\balt\s*=\s*(?:"([^"]*)"|'([^']*)')/i);
      const alt = (altMatch && (altMatch[1] ?? altMatch[2]) || "").trim();
      return `<span class="tr-img-blocked">${defaultEsc(makeLabel(alt || "image"))}</span>`;
    });
  }

  function formatToolOutputLines(output, query, caseSensitive = false, matchLine = 0, escFn = defaultEsc, startLine = 1) {
    const normalized = String(output || "").replace(/\r\n/g, "\n");
    if (!normalized) return "";
    const baseLine = Number.isFinite(Number(startLine)) && Number(startLine) > 0 ? Math.floor(Number(startLine)) : 1;
    const lines = normalized.split("\n");
    return lines.map((line, idx) => {
      const num = baseLine + idx;
      const isHit = matchLine > 0 && num === matchLine;
      const content = highlightTermsHTML(line, query, caseSensitive, escFn);
      return `<div class="tr-code-line${isHit ? " is-hit" : ""}" data-line="${num}"><span class="tr-ln" aria-hidden="true">${num}</span><span class="tr-code-txt">${content || " "}</span></div>`;
    }).join("");
  }

  // Re-confirm a hit in fresh search results after a 409 generation conflict so
  // the context reader never fetches an unrelated or ambiguous record at a stale
  // byte offset. Returns null whenever the candidate set is truncated (hasMore),
  // empty, timestamp-mismatched, or ambiguous.
  function matchRelocatedHit(prevHit, freshHits, opts = {}) {
    if (!Array.isArray(freshHits) || !freshHits.length) return null;
    if (opts?.hasMore) return null;
    const norm = (s) => String(s || "").replace(/\s+/g, " ").trim();
    const prevRole = prevHit?.role || "";
    const prevTool = prevHit?.tool_name || "";
    const prevSnip = norm(prevHit?.snippet);
    const prevAt = Number(prevHit?.at || 0);
    const prevTurn = Number(prevHit?.turn || 0);
    const compatible = (h) => {
      if (prevRole && h.role !== prevRole) return false;
      if (prevTool && (h.tool_name || "") !== prevTool) return false;
      const candAt = Number(h.at || 0);
      if (prevAt > 0 && candAt > 0 && candAt !== prevAt) return false;
      return true;
    };

    const pickUnique = (candidates) => {
      if (candidates.length === 1) return candidates[0];
      if (candidates.length <= 1) return null;
      // Disambiguate strictly by timestamp and/or turn only if it yields a unique match.
      if (prevAt > 0) {
        const byAt = candidates.filter((h) => Number(h.at || 0) === prevAt);
        if (byAt.length === 1) return byAt[0];
        if (byAt.length > 1 && prevTurn > 0) {
          const byAtTurn = byAt.filter((h) => Number(h.turn || 0) === prevTurn);
          if (byAtTurn.length === 1) return byAtTurn[0];
        }
      } else if (prevTurn > 0) {
        const byTurn = candidates.filter((h) => Number(h.turn || 0) === prevTurn);
        if (byTurn.length === 1) return byTurn[0];
      }
      return null;
    };

    if (prevSnip) {
      const exact = freshHits.filter((h) => compatible(h) && norm(h.snippet) === prevSnip);
      if (exact.length > 0) return pickUnique(exact);
      const prefix = prevSnip.slice(0, 32);
      if (prefix.length >= 8) {
        const partial = freshHits.filter((h) => compatible(h) && norm(h.snippet).includes(prefix));
        if (partial.length > 0) return pickUnique(partial);
      }
      return null;
    }
    const byRole = freshHits.filter(compatible);
    return pickUnique(byRole);
  }

  function normalizeSessionRef(ref) {
    const s = String(ref || "");
    return s.startsWith("#/e/") ? "#/x/" + s.slice(4) : s;
  }

  function formatCoverageSummary(coverage, totalHits, tx, opts = {}) {
    const t = typeof tx === "function" ? tx : (_k, fb, vars) => {
      let s = fb;
      if (vars) for (const [k, v] of Object.entries(vars)) s = s.replaceAll(`{${k}}`, String(v));
      return s;
    };
    const matched = Number(coverage?.matched_sessions || 0);
    const indexed = Number(coverage?.indexed_sessions || 0);
    const offline = Number(coverage?.offline_machines || 0);
    const offlineCached = Math.min(offline, Math.max(0, Number(coverage?.offline_cached_machines || 0)));
    const offlineUncached = Math.max(0, offline - offlineCached);
    const timedOut = Math.max(0, Number(coverage?.timed_out_machines || 0));
    const failed = Math.max(0, Number(coverage?.failed_machines || 0));
    const unsupported = Math.max(0, Number(coverage?.unsupported_machines || 0));
    const uncertain = Boolean(coverage?.count_uncertain);
    const totalCount = Number(totalHits || 0);
    const incomplete = timedOut > 0 || failed > 0;
    const totalLabel = uncertain
      ? `~${totalCount}`
      : (opts?.totalCapped || incomplete)
        ? `${totalCount}+`
        : totalCount;
    const matchedLabel = matched === 1 ? t("search.matchedOneSession", "1 个会话")
      : t("search.matchedSessions", "{n} 个会话", { n: matched });
    let head = opts.omitTotal ? matchedLabel : t("tsearch.headAll", "找到 {total} 条命中 · {sessions} 个会话", {
      total: totalLabel,
      sessions: matched,
    });
    const notes = [];
    if (indexed > 0) {
      notes.push(t("tsearch.headCoverage", "已覆盖 {indexed} 个", { indexed }));
    }
    if (offlineCached > 0) {
      notes.push(t("tsearch.headOfflineCached", "{n} 台离线仅搜已缓存", { n: offlineCached }));
    }
    if (offlineUncached > 0) {
      notes.push(t("tsearch.headOffline", "{n} 台离线未纳入", { n: offlineUncached }));
    }
    if (timedOut > 0) {
      notes.push(t("tsearch.headTimedOut", "{n} 台超时未返回", { n: timedOut }));
    }
    if (failed > 0) {
      notes.push(t("tsearch.headFailed", "{n} 台查询失败", { n: failed }));
    }
    if (unsupported > 0) {
      notes.push(t("tsearch.headUnsupported", "{n} 台版本过旧未纳入", { n: unsupported }));
    }
    if (uncertain) {
      notes.push(t("tsearch.headCountUncertain", "计数可能含重复"));
    }
    if (notes.length) head += `（${notes.join(" · ")}）`;
    return head;
  }

  function buildSearchEndpoint(target) {
    if (!target) return "";
    if (target.sourceType === "pane" && target.paneId) {
      return `/api/panes/${encodeURIComponent(target.paneId)}/transcript/search`;
    }
    if (target.sourceType === "external" && target.extId) {
      return `/api/external/${encodeURIComponent(target.extId)}/transcript/search`;
    }
    if (target.session) {
      const params = new URLSearchParams({
        kind: target.kind || "claude",
        session: target.session,
      });
      if (target.cwd) params.set("cwd", target.cwd);
      if (target.machine) params.set("machine", target.machine);
      return `/api/transcript/search?${params.toString()}`;
    }
    return "";
  }

  function buildExcerptCopyText(item, meta = {}) {
    if (!item) return "";
    const parts = [];
    const header = [];
    if (meta.title) header.push(meta.title);
    if (item.turn) header.push(`#${item.turn}`);
    if (item.role === "tool") {
      header.push(item.tool_name ? `Tool: ${item.tool_name}` : "Tool");
    } else if (item.role === "user") {
      header.push("User");
    } else {
      header.push(meta.engineLabel || "Assistant");
    }
    if (header.length) parts.push(`[${header.join(" · ")}]`);
    if (item.role === "tool") {
      if (item.tool_input) parts.push(`$ ${item.tool_input}`);
      if (item.tool_output) parts.push(item.tool_output);
    } else if (item.text) {
      parts.push(item.text);
    }
    return parts.join("\n").trim();
  }

  function engineDisplayName(kind) {
    switch (String(kind || "").toLowerCase()) {
      case "claude": return "Claude Code";
      case "codex": return "Codex";
      case "agy":
      case "antigravity": return "Antigravity";
      default: return kind ? String(kind) : "Agent";
    }
  }

  const api = {
    splitTerms,
    highlightTermsHTML,
    sanitizeContextMarkdownHTML,
    formatToolOutputLines,
    matchRelocatedHit,
    normalizeSessionRef,
    formatCoverageSummary,
    buildSearchEndpoint,
    buildExcerptCopyText,
    engineDisplayName,
  };
  global.duomuTranscriptSearchModel = api;
  if (typeof module !== "undefined" && module.exports) module.exports = api;
})(typeof globalThis !== "undefined" ? globalThis : window);
