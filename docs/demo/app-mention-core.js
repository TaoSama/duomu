duomuApp.register(function* (shared) {
  "use strict";
  const STATUS_RANK = { blocked: 0, working: 1, idle: 2, ended: 3 };
  yield {
    mentionStatusCategory: statusCategory, mentionStatusText: statusText, mentionName, mentionFileIcon: fileIcon,
    mentionSessionCandidates: sessionCandidates, mentionFuzzy: fuzzy, mentionTokens: findTokens,
    mentionTokenAt: tokenAt, mentionPreview: preview, mentionRenderText: renderText, mentionParseSent: parseSent,
    prepareMentionRefs: prepareRefs, mentionQueryFiles: queryFiles, mentionLegacyFiles: legacyFiles,
    mentionStatusRank: STATUS_RANK,
    mentionCommittedToken(token) { return sessionCandidates().find((s) => s.token === token) || fileRefs.get(token) || null; },
    mentionRegisterFile(token, ref) { fileRefs.set(token, { ...ref, token }); },
  };

  const fileRefs = new Map(), fileQueries = new Map();
  const FILE_QUERY_TTL = 10_000, FILE_QUERY_MAX = 64, MAX_REFS = 8;
  const STATUS_ZH = { blocked: "待确认", working: "进行中", idle: "空闲", ended: "已结束" };
  const WORKING = new Set(["working", "compacting", "waiting", "starting", "retrying", "error"]);
  const SENTENCE_PUNCT = new Set(Array.from("，。、；：！？,;!?"));
  const EXTRA_START = new Set(Array.from("…—－·～￥"));
  const BRACKETS = new Map([
    ["(", ")"], ["[", "]"], ["<", ">"],
    ["（", "）"], ["【", "】"], ["「", "」"], ["『", "』"],
    ["《", "》"], ["〈", "〉"], ["“", "”"], ["‘", "’"],
  ]);
  const CLOSING_BRACKETS = new Set(BRACKETS.values());
  const WHITESPACE = /\s/u, CONTROL_CHARS = /[\u0000-\u001f\u007f-\u009f]/u;

  function tokenStartChar(ch) {
    return !ch || WHITESPACE.test(ch) || SENTENCE_PUNCT.has(ch) || EXTRA_START.has(ch) || BRACKETS.has(ch) || CLOSING_BRACKETS.has(ch);
  }
  function tokenEndChar(ch) {
    return WHITESPACE.test(ch) || CONTROL_CHARS.test(ch) || SENTENCE_PUNCT.has(ch);
  }
  function scanTokenSpans(text) {
    const raw = String(text || ""), tokens = [];
    let offset = 0, previous = "", start = -1, brackets = [];
    const finish = (end) => {
      tokens.push({ start, end, token: raw.slice(start, end) });
      start = -1;
      brackets = [];
    };
    for (const ch of raw) {
      const at = offset;
      offset += ch.length;
      if (start >= 0) {
        if (tokenEndChar(ch)) finish(at);
        else if (BRACKETS.has(ch)) brackets.push(BRACKETS.get(ch));
        else if (CLOSING_BRACKETS.has(ch)) {
          if (brackets.at(-1) !== ch) finish(at);
          else brackets.pop();
        }
      }
      if (start < 0 && ch === "@" && tokenStartChar(previous)) start = at;
      previous = ch;
    }
    if (start >= 0) finish(offset);
    return tokens;
  }
  function tokenAt(text, pos) {
    const raw = String(text || "");
    if (!raw.includes("@")) return null;
    return scanTokenSpans(raw).find((token) => pos > token.start && pos <= token.end) || null;
  }

  function statusCategory(status, ended = false) {
    if (ended || ["done", "gone", "failed", "ended", "已完成", "已退出", "启动失败", "已结束", "失败", "已离开", "已停止"].includes(status)) return "ended";
    if (["blocked", "待确认", "等你确认"].includes(status)) return "blocked";
    if (WORKING.has(status) || ["进行中", "工作中", "正在压缩上下文", "在等后台任务", "启动中", "重试中", "运行出错", "运行中", "等待中"].includes(status)) return "working";
    return "idle";
  }
  function statusText(category) { return STATUS_ZH[category] || STATUS_ZH.idle; }
  const clip = (value, max) => Array.from(String(value || "")).slice(0, max).join("");
  function mentionName(value) {
    const clean = String(value || "").trim().replace(/^@+/, "").replace(/[\s/\\]+/g, "-")
      .replace(/[\u0000-\u001f\u007f，。、；：！？（）()【】\[\]<>,;!?]+/g, "");
    return clip(clean, 48) || "会话";
  }
  function fileIcon(path, directory = false) {
    if (directory || String(path).endsWith("/")) return "folder";
    const ext = String(path).split(".").pop().toLowerCase();
    if (["go", "js", "ts", "css", "html", "json", "sh", "py", "rs"].includes(ext)) return "file-code";
    if (["md", "txt", "yaml", "yml", "toml", "mod"].includes(ext)) return "file-text";
    if (shared.IMG_EXT?.test(path)) return "image";
    return "file";
  }
  function sessionCandidates() {
    const out = [], used = new Set(), seenPane = new Set(), seenSession = new Set();
    const workers = shared.sup?.workers || [], rows = shared.sideByRow ? [...shared.sideByRow.values()] : [];
    const add = (candidate) => {
      const base = mentionName(candidate.token || candidate.name), host = mentionName(candidate.machine || "hub");
      let token = base;
      if (used.has(token.toLowerCase())) {
        const withHost = `${base}-${host}`;
        token = withHost;
        for (let n = 2; used.has(token.toLowerCase()); n++) token = `${withHost}-${n}`;
      }
      used.add(token.toLowerCase());
      candidate.token = "@" + token;
      candidate.category = statusCategory(candidate.status, candidate.ended);
      candidate.statusLabel = candidate.category === "ended" ? statusText("ended") : (shared.STATUS_LABEL?.[candidate.status] || statusText(candidate.category));
      out.push(candidate);
    };
    for (const w of workers) {
      const pane = (0, shared.liveWorkerPane)?.(w);
      if (pane?.pane_id) seenPane.add(pane.pane_id);
      if (w.session) seenSession.add(w.session);
      add({ kind: "session", token: w.name, name: w.name, title: (0, shared.workerLabel)?.(w) || w.name,
        machine: w.machine ?? pane?.machine ?? "", status: (0, shared.workerStatus)?.(w) || w.status || "unknown", ended: !!w.ended,
        model: w.run?.[0] || pane?.run?.[0] || "", pane_id: w.pane_id || pane?.pane_id || "", session: w.session || "",
        href: (0, shared.workerHref)?.(w) || "", summary: w.last_report || "", created: w.created_at || "" });
    }
    for (const row of rows) {
      if (row.src === "pane" && shared.state?.agents?.find((a) => a.pane_id === row.id)?.is_router) continue;
      if ((row.id && seenPane.has(row.id)) || (row.session && seenSession.has(row.session))) continue;
      const agent = row.src === "pane" ? shared.state?.agents?.find((a) => a.pane_id === row.id) : null;
      const ext = row.src === "ext" ? shared.ext?.find((e) => e.id === row.id) : null;
      const status = row.src === "hist" ? "ended" : (row.rawStatus || row.status || "unknown");
      add({ kind: "session", name: row.name || agent?.name || row.id, title: row.name || row.id, machine: row.machine || "",
        status, ended: row.src === "hist" || row.live === false, model: agent?.run?.[0] || ext?.model || "",
        pane_id: row.src === "pane" ? row.id : "", session: row.session || "", external: row.src === "ext" ? row.id : "",
        href: row.href || "", summary: row.lifecycle?.last_report || row.lifecycle?.summary || ext?.last_report || "", created: row.startedAt || row.t || 0 });
    }
    const time = (value) => typeof value === "number" ? value : Date.parse(value) || 0;
    return out.sort((a, b) => STATUS_RANK[a.category] - STATUS_RANK[b.category] || time(b.created) - time(a.created) || a.token.localeCompare(b.token));
  }
  function fuzzy(text, query) {
    const value = String(text || "").toLowerCase(), q = String(query || "").trim().toLowerCase();
    if (!q) return { score: 1, ranges: [] };
    const at = value.indexOf(q);
    if (at >= 0) return { score: 500 - at - value.length / 10, ranges: [[at, at + q.length]] };
    let qi = 0, score = 100, last = -2;
    const ranges = [];
    for (let i = 0; i < value.length && qi < q.length; i++) {
      if (value[i] !== q[qi]) continue;
      if (i === last + 1) ranges[ranges.length - 1][1] = i + 1;
      else ranges.push([i, i + 1]);
      score += i === last + 1 ? 14 : 0;
      last = i; qi++;
    }
    return qi === q.length ? { score: score - value.length / 5, ranges } : null;
  }
  function routerScope() {
    const machine = shared.sup?.router?.machine || "";
    const agent = (shared.state?.agents || []).find((a) => a.is_router && (a.machine || "") === machine) || (shared.state?.agents || []).find((a) => a.is_router);
    return { machine, root: agent?.cwd || "", display: agent?.cwd ? (0, shared.tilde)(agent.cwd) : "" };
  }
  async function queryFiles(dir = "", q = "") {
    const scope = routerScope(), cleanDir = String(dir).replace(/^\/+|\/+$/g, ""), key = [scope.machine, cleanDir, q].join("|"), now = Date.now(), old = fileQueries.get(key);
    if (old && now - old.at < FILE_QUERY_TTL) return old.promise;
    const params = new URLSearchParams({ path: cleanDir, q, limit: "30" });
    if (scope.machine) params.set("machine", scope.machine);
    const entry = { at: now, promise: null };
    entry.promise = (async () => {
      try {
        const data = await (0, shared.api)("/api/fs/complete?" + params);
        entry.at = Date.now();
        return { ...data, legacy: false };
      } catch (err) {
        if (err.status !== 404 && err.status !== 405) {
          fileQueries.delete(key);
          throw err;
        }
        try {
          const data = await legacyFiles(cleanDir);
          entry.at = Date.now();
          return data;
        } catch (legacyErr) {
          fileQueries.delete(key);
          throw legacyErr;
        }
      }
    })();
    fileQueries.delete(key);
    fileQueries.set(key, entry);
    if (fileQueries.size > FILE_QUERY_MAX) fileQueries.delete(fileQueries.keys().next().value);
    return entry.promise;
  }
  async function legacyFiles(dir = "") {
    const scope = routerScope(), cleanDir = String(dir).replace(/^\/+|\/+$/g, "");
    if (!scope.root) throw new Error(globalThis.DuomuI18n?.t("mention.oldRoot") ?? "节点版本较旧，且未读到主会话目录");
    const root = scope.root.replace(/\/+$/, ""), target = cleanDir ? root + "/" + cleanDir : root;
    const params = new URLSearchParams({ path: target });
    if (scope.machine) params.set("machine", scope.machine);
    const data = await (0, shared.api)("/api/dirs?" + params);
    return { root, display: data.display || scope.display, mode: "browse", legacy: true,
      items: (data.dirs || []).map((name) => ({ name, path: (cleanDir ? cleanDir + "/" : "") + name + "/", kind: "directory" })) };
  }
  function fileShape(token) {
    const value = String(token || "").slice(1);
    if (!value || value.startsWith("/") || value.startsWith("~/") || value.split("/").includes("..")) return false;
    return value.endsWith("/") || value.includes("/") || /\.[a-z0-9]{1,16}$/i.test(value);
  }
  function findTokens(text, extras = null) {
    const raw = String(text || "");
    if (!raw.includes("@")) return [];
    const sessions = sessionCandidates(), byToken = new Map(sessions.map((s) => [s.token, s])), scope = routerScope();
    const tokens = [];
    for (const tok of scanTokenSpans(raw)) {
      const token = tok.token;
      const ref = extras?.get(token) || fileRefs.get(token) || byToken.get(token) || (fileShape(token) ? { kind: "file", token, path: token.slice(1), machine: scope.machine } : null);
      if (ref) tokens.push({ ...tok, ref: { ...ref, token } });
    }
    return tokens;
  }
  function sigil(ref) {
    const session = ref.kind === "session", icon = session ? "messages-square" : fileIcon(ref.path, ref.path?.endsWith("/"));
    return `<span class="c-sigil"><span class="c-sigil-ch">@</span>${(0, shared.ico)(icon, "c-sigil-ico")}${session ? `<span class="c-sigil-dot"></span>` : ""}</span>`;
  }
  function pill(token, ref) {
    const cls = ref.kind === "session" ? `is-session st-${ref.category || statusCategory(ref.status, ref.ended)}` : "is-file";
    return `<span class="c-pill ${cls}">${sigil(ref)}${(0, shared.esc)(token.slice(1))}</span>`;
  }
  function renderSegments(text, plain, tokens, renderRef) {
    let html = "", last = 0;
    for (const tok of tokens) {
      if (tok.start < last) continue;
      html += plain(text.slice(last, tok.start)) + renderRef(tok.token, tok.ref);
      last = tok.end;
    }
    return html + plain(text.slice(last));
  }
  function preview(text, plain) {
    const tokens = findTokens(text);
    return { html: renderSegments(text, plain, tokens, pill), found: tokens.length > 0 };
  }
  function absolute(ref) {
    if (ref.absolute) return ref.absolute;
    if (!ref.root) return ref.path || "";
    return ref.root.replace(/\/+$/, "") + "/" + String(ref.path || "").replace(/^\/+/, "");
  }
  function sentPill(token, ref) {
    if (ref.kind === "session") {
      const label = ref.name || token.slice(1), host = ref.machineLabel || (0, shared.machineName)(ref.machine || "");
      const body = `${sigil(ref)}<span>${(0, shared.esc)(label)}${host ? ` · ${(0, shared.esc)(host)}` : ""}</span>`;
      const cls = `sent-inline-ref is-session st-${ref.category || statusCategory(ref.status, ref.ended)}`;
      return ref.href ? `<a class="${cls}" href="${(0, shared.esc)(ref.href)}">${body}</a>` : `<span class="${cls}">${body}</span>`;
    }
    const full = absolute(ref), host = ref.machineLabel || (0, shared.machineName)(ref.machine || ""), title = host + ":" + full;
    return `<a class="fpath sent-inline-ref is-file" href="#" data-path="${(0, shared.esc)(full)}" data-file-machine="${(0, shared.esc)(ref.machine || "")}" title="${(0, shared.esc)(title)}">${sigil(ref)}<span>${(0, shared.esc)(token.slice(1))}</span></a>`;
  }
  function renderText(text, plain, extras = null) {
    return renderSegments(text, plain, findTokens(text, extras), sentPill);
  }
  function parseSent(text) {
    const match = /\n{0,2}\[引用上下文\]\n([\s\S]*?)\n\[\/引用上下文\]\s*$/.exec(text);
    if (!match) return { text, refs: new Map() };
    const refs = new Map();
    let candidates;
    for (const line of match[1].split("\n")) {
      const sep = line.indexOf(" = ");
      if (sep < 0) continue;
      const head = line.slice(0, sep), value = line.slice(sep + 3), token = head.split(" ")[1] || "";
      if (head.startsWith("文件 @")) {
        const colon = value.indexOf(":"), label = colon >= 0 ? value.slice(0, colon) : "", full = colon >= 0 ? value.slice(colon + 1) : value, rel = token.slice(1);
        const known = (shared.state?.machines || []).find((m) => m.id === label || m.name === label), machine = label === "hub" ? "" : known?.id || label;
        const root = rel && full.endsWith(rel) ? full.slice(0, -rel.length).replace(/\/+$/, "") : "";
        refs.set(token, { kind: "file", token, path: rel, root, absolute: full, machine, machineLabel: label });
      } else if (head.startsWith("会话 @")) {
        const parts = value.split(" | "), summary = parts.find((p) => p.startsWith("最近汇报："));
        refs.set(token, { kind: "session", token, name: parts[0] || token.slice(1), machineLabel: parts[1] || "", status: parts[2] || "",
          category: ["blocked", "working", "idle", "ended"].includes(parts[2]) ? parts[2] : statusCategory(parts[2]), summary: summary?.slice(5) || "",
          href: (candidates ||= sessionCandidates()).find((s) => s.token === token)?.href || "" });
      }
    }
    return { text: text.slice(0, match.index).trimEnd(), refs };
  }
  async function resolveFile(tok) {
    const rel = tok.token.slice(1), directory = rel.endsWith("/"), lookup = directory ? rel.slice(0, -1) : rel, slash = lookup.lastIndexOf("/"), dir = slash >= 0 ? lookup.slice(0, slash) : "", q = directory ? "" : slash >= 0 ? lookup.slice(slash + 1) : lookup;
    let data;
    try { data = await queryFiles(dir, q); } catch { return null; }
    const hit = (data.items || []).find((item) => item.path === rel);
    if (!hit) return null;
    const ref = { ...tok.ref, ...hit, kind: "file", root: data.root };
    fileRefs.set(tok.token, ref);
    return ref;
  }
  async function prepareRefs(text) {
    const tokens = findTokens(text), chosen = [], seen = new Set();
    for (const tok of tokens) {
      if (seen.has(tok.token) || seen.size >= MAX_REFS) continue;
      seen.add(tok.token);
      chosen.push(tok);
    }
    const refs = await Promise.all(chosen.map(async (tok) => {
      let ref = tok.ref;
      if (ref.kind === "file" && !ref.root) {
        ref = await resolveFile(tok);
        if (!ref) return null; // Plain @path prose and stale drafts still send verbatim.
      }
      const out = { token: tok.token, kind: ref.kind, machine: ref.machine || "" };
      if (ref.kind === "file") Object.assign(out, { root: ref.root, path: ref.path });
      else Object.assign(out, { name: ref.name || tok.token.slice(1), pane_id: ref.pane_id || "", session: ref.session || "", external: ref.external || "", status: ref.status || "", summary: ref.summary || "" });
      return out;
    }));
    return refs.filter(Boolean);
  }
});
