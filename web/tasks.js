// Reading Duomu's task files (memory/tasks/<slug>.md) for the task panel.
// Duomu writes them loosely: "# slug" or "# slug · title (t123)", a 目标
// line, a 下一步 line and timestamped "- HH:MM …" entries, newest last.
// Only what a file says plainly is read out of it; the rest stays unsaid.
(() => {
  const tx = (k, zh, v) => globalThis.DuomuI18n ? globalThis.DuomuI18n.t(k, v, zh)
    : v ? zh.replace(/\{(\w+)\}/g, (_, m) => v[m] ?? "") : zh;
  // A trigger or event id in brackets, or bare: (t2609), （#t4109 实际已送达）.
  const REF_RE = /[（(][^（）()]*#?\bt\d+\b[^（）()]*[）)]|#t\d+\b/g;
  const field = (lines, key) => {
    const re = new RegExp(`^[-*>\\s]*(?:\\*\\*)?${key}(?:\\*\\*)?\\s*[:：]\\s*(.+)$`);
    for (const l of lines) { const m = l.match(re); if (m) return m[1].trim(); }
    return "";
  };
  const tidy = (s) => s.replace(REF_RE, "").replace(/`|\*\*/g, "").replace(/\s{2,}/g, " ").trim();
  // The latest timestamped entry: what happened, not what is planned.
  const latest = (lines) => {
    const stamped = lines.filter((l) => /^[-*]\s*\d{1,2}:\d{2}\s/.test(l));
    return stamped.length ? stamped[stamped.length - 1] : "";
  };
  // What the newest entry says it waits on: someone has been asked
  // (问人, 待人看图), or it is merged and goes out with a coming release.
  const ASK_RE = /问人|等人|待人|人在场|给人选|待你|问你/;
  const SHIP_RE = /合\s*main|排队发版|待发版|随\s*\.\d+|随\s*v[\d.]+\s*上线/;

  function parse(name, text) {
    const slug = name.replace(/^tasks\//, "").replace(/\.md$/, "");
    const lines = String(text || "").split("\n").map((l) => l.trim());
    const h1 = (lines.find((l) => /^#\s/.test(l)) || "").replace(/^#+\s*/, "");
    const goal = tidy(field(lines, "目标"));
    const next = tidy(field(lines, "下一步"));
    // The heading less the slug it repeats; a bare slug says nothing more,
    // so the goal's first sentence names the task instead (and the goal is
    // not repeated under it).
    let title = tidy(h1.startsWith(slug) ? h1.slice(slug.length).replace(/^\s*[·:：\-—|]\s*/, "") : h1);
    if (!title && goal) title = goal.split(/[。；;]|→/)[0].trim();
    const last = latest(lines);
    const phase = ASK_RE.test(last) ? "ask" : SHIP_RE.test(last) ? "ship" : "";
    return { slug, title: title || slug, next, goal: goal.startsWith(title) ? "" : goal, phase };
  }

  function parseCache() {
    const entries = new Map();
    return {
      get(name, text) {
        const cached = entries.get(name);
        if (cached && cached.text === text) return cached.parsed;
        const parsed = parse(name, text);
        entries.set(name, { text, parsed });
        return parsed;
      },
      retain(files) {
        const texts = new Map(files.map(({ name, text }) => [name, text]));
        for (const [name, cached] of entries) {
          if (!texts.has(name) || texts.get(name) !== cached.text) entries.delete(name);
        }
      },
      clear() { entries.clear(); },
    };
  }

  const donePath = (name) => /^tasks\/done\/[^/]+\.md$/.test(name);
  const timeFormat = new Intl.DateTimeFormat("zh-CN", { hour: "2-digit", minute: "2-digit", hourCycle: "h23" });
  const compareLex = (a, b) => (a < b ? -1 : a > b ? 1 : 0);
  const fallbackMs = (value) => { const ms = Date.parse(value || ""); return Number.isFinite(ms) && ms > 0 ? ms : 0; };
  const parseExactTime = (value) => window.duomuTime ? window.duomuTime.parseExact(value) : (fallbackMs(value) || null);
  const compareExactTime = (a, b) => window.duomuTime ? window.duomuTime.compareExact(a, b) : (fallbackMs(a) - fallbackMs(b));
  function activeTaskDecision(followup, pendingIds, pendingAuthoritative) {
    const raw = followup?.decision || "";
    if (!raw) return "";
    if (!pendingAuthoritative) return raw;
    return pendingIds?.has(raw) ? raw : "";
  }
  function indexWorkers(allWorkers) {
    const byName = new Map();
    const latestByName = new Map();
    for (const w of allWorkers || []) {
      if (!w) continue;
      const name = w.name;
      if (!name) continue;
      let list = byName.get(name);
      if (!list) { list = []; byName.set(name, list); }
      list.push(w);
      const cur = latestByName.get(name);
      if (!cur || compareExactTime(w.created_at, cur.created_at) > 0) latestByName.set(name, w);
    }
    return { byName, latestByName };
  }
  function boundTaskWorkers(followup, allWorkers, textWorkers, workerIndex) {
    const name = followup?.worker;
    if (!name) return textWorkers || [];
    const created = followup.worker_created;
    const hasCreated = !!parseExactTime(created);
    if (workerIndex?.byName) {
      if (hasCreated) {
        const list = workerIndex.byName.get(name);
        if (list) {
          const bound = list.filter((w) => compareExactTime(w.created_at, created) === 0);
          if (bound.length) return bound;
        }
        return [{ name, created_at: created, ended: true, status: "done" }];
      }
      const newest = workerIndex.latestByName?.get(name);
      return newest ? [newest] : [];
    }
    const pool = allWorkers || [];
    if (hasCreated) {
      const bound = pool.filter((w) => w.name === name && compareExactTime(w.created_at, created) === 0);
      // Stopped and trimmed workers stay as a link back to their session.
      return bound.length ? bound : [{ name, created_at: created, ended: true, status: "done" }];
    }
    let newest = null;
    for (const w of pool) {
      if (w.name !== name) continue;
      if (!newest || compareExactTime(w.created_at, newest.created_at) > 0) newest = w;
    }
    return newest ? [newest] : [];
  }
  function compareActiveTasks(a, b) {
    const tier = (a.needsHuman ? 0 : 1) - (b.needsHuman ? 0 : 1);
    if (tier !== 0) return tier;
    const created = compareExactTime(b.followup?.created_at ?? b.created_at, a.followup?.created_at ?? a.created_at);
    if (created !== 0) return created;
    return compareLex(String(a.f?.name ?? a.path ?? ""), String(b.f?.name ?? b.path ?? ""));
  }
  function compareCompletedTasks(a, b) {
    const closed = compareExactTime(b.at, a.at);
    if (closed !== 0) return closed;
    return compareLex(String(a.path || ""), String(b.path || ""));
  }

  // A project ID, never the visible name, determines group membership.
  function projectLabels(tasks) {
    const names = new Map();
    for (const { projects } of tasks) {
      for (const { id, name } of projects || []) {
        if (!names.has(name)) names.set(name, new Set());
        names.get(name).add(id);
      }
    }
    return ({ name, context }) => names.get(name)?.size > 1 && context ? name + " · " + context : name;
  }

  // One entry per project group: its heading and its rows as separate strings,
  // so a redraw can replace only what changed.
  function groupParts(tasks, tab, folded, row, esc, opts) {
    const lazyFold = !!opts?.lazyFold;
    const projectLabel = projectLabels(tasks);
    const groups = new Map();
    for (const task of tasks) {
      const projects = task.projects || [];
      const first = projects[0];
      const key = projects.length > 1 ? "multi" : first ? "project:" + first.id : "unknown";
      if (!groups.has(key)) groups.set(key, { name: key === "multi" ? tx("task.groupMulti", "跨项目") : first ? projectLabel(first) : tx("task.groupUnknown", "未识别项目"), tasks: [] });
      groups.get(key).tasks.push(task);
    }
    const order = (key) => key === "unknown" ? 2 : key === "multi" ? 1 : 0;
    return [...groups].sort(([a, x], [b, y]) => order(a) - order(b) || x.name.localeCompare(y.name) || a.localeCompare(b))
      .map(([key, group], index) => {
        const fold = tab + ":" + key, open = !folded.has(fold), id = "tp-group-" + tab + "-" + index;
        const head = `<div class="tp-group-head"><button type="button" data-task-group="${esc(fold)}" aria-expanded="${open}" aria-controls="${id}"><span aria-hidden="true">${open ? "▾" : "▸"}</span> ${esc(group.name)} <small>${group.tasks.length}</small></button></div>`;
        const rows = lazyFold && !open ? [] : group.tasks.map((task) => ({
          key: String(task.f?.name ?? task.path ?? ""),
          html: row(task, key === "multi" ? task.projects.map(projectLabel).sort((a, b) => a.localeCompare(b)) : []),
        }));
        return { key: fold, id, open, head, rows };
      });
  }
  const groupHTML = ({ id, open, head, rows }) => `<section class="tp-group">
          ${head}
          <div id="${id}"${open ? "" : " hidden"}>${rows.map((row) => row.html).join("")}</div>
        </section>`;
  function groupsHTML(tasks, tab, folded, row, esc, opts) {
    return groupParts(tasks, tab, folded, row, esc, opts).map(groupHTML).join("");
  }

  // A task list is { tab, before, groups, after }: grouped rows between two
  // plain pieces of markup. limit caps the rows drawn, from the top.
  const listRows = (list) => list.groups.reduce((n, group) => n + group.rows.length, 0);
  function limitGroups(groups, limit) {
    const out = [];
    let left = limit;
    for (const group of groups) {
      if (left <= 0) break;
      out.push(group.rows.length > left ? { ...group, rows: group.rows.slice(0, left) } : group);
      left -= group.rows.length || 1;
    }
    return out;
  }
  function listHTML({ before, groups, after }, limit = Infinity) {
    return before + limitGroups(groups, limit).map(groupHTML).join("") + after;
  }
  const fragment = (html) => {
    const t = document.createElement("template");
    t.innerHTML = html;
    return t.content;
  };
  const drawnGroup = (group, el) => {
    const rows = el.lastElementChild.children;
    return { ...group, el, rows: group.rows.map((row, i) => ({ ...row, el: rows[i] })) };
  };
  // Remember which element shows which row after box was filled from listHTML.
  function bindList(box, list, limit = Infinity) {
    const groups = limitGroups(list.groups, limit);
    const els = [...(box?.children || [])].filter((el) => el.matches?.(".tp-group:not(.leader-task-list)"));
    const whole = groups.length > 0 && els.length === groups.length &&
      groups.every((group, i) => els[i].lastElementChild.children.length === group.rows.length);
    if (box) box._list = whole ? { ...list, groups: groups.map((group, i) => drawnGroup(group, els[i])) } : null;
  }
  // Keyed reconciliation of consecutive siblings, from the last to the first,
  // so rows added or removed above leave the others in place.
  function syncNodes(parent, end, old, next, update) {
    const have = new Map(old.map((item) => [item.key, item]));
    const wanted = new Set(next.map((item) => item.key));
    for (const item of old) if (!wanted.has(item.key)) item.el.remove();
    let ref = end;
    const out = new Array(next.length);
    for (let i = next.length - 1; i >= 0; i--) {
      const drawn = out[i] = update(have.get(next[i].key), next[i]);
      if (drawn.el.parentNode !== parent || drawn.el.nextSibling !== ref) parent.insertBefore(drawn.el, ref);
      ref = drawn.el;
    }
    return out;
  }
  const uniqueKeys = (items) => new Set(items.map((item) => item.key)).size === items.length;
  // Bring a bound box up to date by touching only what differs. Returns null
  // when the box shows something else and has to be drawn whole, otherwise
  // whether anything changed.
  function patchList(box, list, limit = Infinity) {
    const drawn = box?._list, groups = limitGroups(list.groups, limit);
    if (!drawn || drawn.tab !== list.tab || !groups.length || drawn.groups[0].el.parentNode !== box) return null;
    if (!uniqueKeys(groups) || !groups.every((group) => uniqueKeys(group.rows))) return null;
    let changed = false;
    if (drawn.before !== list.before) {
      changed = true;
      while (box.firstChild !== drawn.groups[0].el) box.firstChild.remove();
      box.prepend(fragment(list.before));
    }
    const last = drawn.groups.at(-1).el;
    if (drawn.after !== list.after) {
      changed = true;
      while (last.nextSibling) last.nextSibling.remove();
      box.append(fragment(list.after));
    }
    const updateRow = (old, row) => {
      if (old?.html === row.html) return old;
      changed = true;
      const el = fragment(row.html).firstElementChild;
      old?.el.replaceWith(el);
      return { ...row, el };
    };
    const updateGroup = (old, group) => {
      if (!old) {
        changed = true;
        return drawnGroup(group, fragment(groupHTML(group)).firstElementChild);
      }
      const body = old.el.lastElementChild;
      if (old.head !== group.head) {
        changed = true;
        old.el.firstElementChild.replaceWith(fragment(group.head));
        body.id = group.id;
        body.hidden = !group.open;
      }
      if (old.rows.length !== group.rows.length) changed = true;
      return { ...group, el: old.el, rows: syncNodes(body, null, old.rows, group.rows, updateRow) };
    };
    if (drawn.groups.length !== groups.length) changed = true;
    box._list = { ...list, groups: syncNodes(box, last.nextSibling, drawn.groups, groups, updateGroup) };
    return changed;
  }

  // goals: the 目标 tab's count, always shown first.
  // topics: the 话题 tab's count between 目标 and 进行中; pass null/false to omit when disabled.
  // bookmarks: optional 5th tab (书签) after 今日完成; wraps the tab row in .inbox-filter-rail for overflow arrows & edge fade.
  function tabsHTML(tab, activeCount, doneCount, goals, topics, bookmarks) {
    const showTopics = topics !== false && topics !== null;
    const showBookmarks = bookmarks !== undefined && bookmarks !== false && bookmarks !== null;
    const selectedTab = (tab === "topics" && !showTopics) || (tab === "bookmarks" && !showBookmarks) ? "active" : tab;
    const tabs = [
      ["goals", tx("task.tabGoals", "目标"), goals?.count ?? null],
      ...(showTopics ? [["topics", tx("task.tabTopics", "话题"), topics?.count ?? null]] : []),
      ["active", tx("task.tabActive", "进行中"), activeCount],
      ["done", tx("task.tabDone", "今日完成"), doneCount],
      ...(showBookmarks ? [["bookmarks", tx("bm.tab", "书签"), bookmarks?.count ?? null]] : []),
    ];
    const seg = `<div class="seg" role="tablist" aria-label="${tx("task.tabsAria", "任务视图")}">
      ${tabs.map(([key, label, count]) => {
        const selected = selectedTab === key;
        return `<button type="button" id="tp-tab-${key}" data-task-tab="${key}" role="tab" aria-controls="tp-content" aria-selected="${selected}" tabindex="${selected ? 0 : -1}"${selected ? ' class="on"' : ""}>${label}${count == null ? "" : " " + count}</button>`;
      }).join("")}
    </div>`;
    if (!showBookmarks) return `<div class="tp-tabs">${seg}</div>`;
    const ico = (name) => window.duomuIcons?.svg(name) || "";
    const arrow = (dir, key, fallback, iconName) => {
      const lbl = tx(key, fallback);
      return `<button type="button" class="inbox-filter-arrow" data-bm-tabs-arrow="${dir}" aria-label="${lbl}" data-tip="${lbl}" aria-disabled="true">${ico(iconName)}</button>`;
    };
    return `<div class="tp-tabs"><div class="inbox-filter-rail bm-tab-rail">${arrow(-1, "bm.tabsBack", "向左滚动页签", "chevron-left")}${seg}${arrow(1, "bm.tabsForward", "向右滚动页签", "chevron-right")}</div></div>`;
  }

  function memoryAction(path, esc, title) {
    const icon = window.duomuIcons?.svg("file-text") || "";
    const label = esc(tx("task.viewMemory", "查看记忆"));
    const tip = title ? ` title="${esc(title)}"` : "";
    return `<button type="button" class="tp-mem" data-task-memory="${esc(path)}"${tip}>${icon}<span>${label}</span></button>`;
  }

  function doneRow({ path, title, at }, projectNames, esc, delivery) {
    const memory = memoryAction(path, esc, tx("task.openArchive", "打开归档"));
    return `<div class="tp-item tp-result" data-task="${esc(path)}">
      <div class="tp-top"><div class="tp-name">${esc(title)}</div><time class="tp-time" datetime="${esc(at)}">${timeFormat.format(new Date(at))}</time></div>
      ${projectNames.length ? `<div class="tp-project-name">${projectNames.map(esc).join(" / ")}</div>` : ""}
      <div class="tp-actions">${delivery}${memory}</div>
    </div>`;
  }

  // Start/end use the same browser-local calendar as the Workbench agenda.
  // In particular the next midnight is computed on the calendar, so DST days
  // may be shorter or longer than 24 hours.
  function localDayBounds(now = new Date()) {
    return {
      start: new Date(now.getFullYear(), now.getMonth(), now.getDate()),
      end: new Date(now.getFullYear(), now.getMonth(), now.getDate() + 1),
    };
  }
  function inLocalDay(at, now = new Date()) {
    if (!parseExactTime(at)) return false;
    const { start, end } = localDayBounds(now);
    return compareExactTime(at, start.toISOString()) >= 0 && compareExactTime(at, end.toISOString()) < 0;
  }

  function completionSource(api, maxAge, onChange, canFollowUp) {
    let day = "", snapshot = null, at = -Infinity, request = null, pending = false, generation = 0, requestGen = 0;
    function clear() {
      generation++;
      pending = false;
      request?.abort();
      request = snapshot = null;
      at = -Infinity;
      day = "";
    }
    function invalidate() {
      generation++;
      pending = false;
      at = -Infinity;
    }
    async function refresh(force = false, opts = null) {
      const now = new Date(), { start, end } = localDayBounds(now), dayKey = start.toISOString();
      if (day !== dayKey) { clear(); day = dayKey; }
      if (request) {
        if (!force) {
          if (generation !== requestGen) pending = true;
          return;
        }
        if (opts?.coalesce) { pending = true; return; }
        pending = false;
        request.abort();
      } else if (!force && now.getTime() - at < maxAge) {
        return;
      }
      const reqGen = requestGen = generation;
      const controller = request = new AbortController();
      const signal = AbortSignal.any([controller.signal, AbortSignal.timeout(maxAge)]);
      const params = new URLSearchParams({ from: dayKey, to: end.toISOString() });
      try {
        const r = await api("/api/super/tasks/completed?" + params, { signal, hub: false });
        if (request !== controller) return;
        signal.throwIfAborted();
        snapshot = { tasks: r.tasks || [] };
      } catch (err) {
        if (request !== controller) return;
        snapshot = { tasks: snapshot?.tasks, error: err.message };
      }
      request = null;
      const stale = generation !== reqGen;
      const wantTrailing = pending;
      pending = false;
      at = (stale || wantTrailing) ? -Infinity : Date.now();
      let followUp = null;
      if (wantTrailing) {
        if (!canFollowUp || canFollowUp()) {
          followUp = refresh(true);
        } else {
          at = -Infinity;
        }
      }
      onChange();
      return followUp;
    }
    const current = () => localDayBounds(new Date()).start.toISOString() === day ? snapshot : null;
    return { clear, invalidate, refresh, snapshot: current, due: () => at === -Infinity || !current() }; // due: never read, or changed since
  }

  window.duomuTasks = { parse, parseCache, donePath, activeTaskDecision, indexWorkers, boundTaskWorkers, compareActiveTasks, compareCompletedTasks, projectLabels, groupParts, groupsHTML, listRows, listHTML, bindList, patchList, tabsHTML, memoryAction, doneRow, localDayBounds, inLocalDay, completionSource };
})();
