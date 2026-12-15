(() => {
  "use strict";

  const tx = (k, zh, v) => globalThis.DuomuI18n
    ? globalThis.DuomuI18n.t(k, v, zh)
    : v ? String(zh).replace(/\{(\w+)\}/g, (_, m) => v[m] ?? "") : zh;
  const scanLimitSeconds = 120;
  const scanRequestMs = (scanLimitSeconds + 20) * 1000;

  const categoryLabelsZh = {
    personal: "你的文件", code: "代码与依赖", cache: "缓存与构建",
    media: "媒体", documents: "文档", apps: "应用", appdata: "应用数据", other: "系统与其他", free: "可用",
  };
  const categoryLabels = new Proxy(categoryLabelsZh, {
    get(target, prop) {
      if (typeof prop === "string" && Object.prototype.hasOwnProperty.call(target, prop)) {
        return tx("disk.cat." + prop, target[prop]);
      }
      return target[prop];
    },
  });
  const groupIcons = {
    personal: "folder", cache: "package", appdata: "database",
    apps: "monitor", other: "ellipsis", free: "hard-drive",
  };
  const categoryColor = (category) => `var(--disk-${category})`;
  const folderCategories = {
    code: /^(code|dev|repos|src|source|projects|workspaces|node_modules|vendor|\.git|\.venv)$/,
    cache: /^(build|dist|target|out|caches?|\.cache|deriveddata|\.next|\.turbo|__pycache__)$/,
    media: /^(pictures|photos|movies|music|videos|图片|照片|电影|音乐|视频)$/,
    documents: /^(documents|docs|文档)$/,
    apps: /^(applications|system|应用程序)$/,
  };
  const extensionCategories = {
    code: /\.(c|cc|cpp|h|hpp|css|go|html|java|js|jsx|kt|lua|php|py|rb|rs|sh|sql|swift|ts|tsx|vue)$/,
    media: /\.(avif|gif|heic|jpe?g|png|svg|webp|raw|tiff?|aac|flac|m4a|mp3|ogg|wav|avi|mkv|mov|mp4|webm)$/,
    documents: /\.(csv|docx?|epub|md|od[pts]|pdf|pptx?|rtf|txt|xlsx?)$/,
    apps: /\.(appimage|deb|dmg|exe|msi|pkg|rpm)$/,
  };

  function classifyTile(node, parent) {
    if (!node.path) return "other";
    if (parent === "cache" || parent === "apps" || parent === "appdata") return parent;
    const name = node.name.toLowerCase();
    if (node.dir && name.endsWith(".app")) return "apps";
    const rules = node.dir ? folderCategories : extensionCategories;
    return Object.keys(rules).find((key) => rules[key].test(name)) || (parent === "personal" ? "other" : parent);
  }

  const largest = (a, b) => b.bytes - a.bytes;
  const sum = (entries) => entries.reduce((total, entry) => total + entry.bytes, 0);
  const oneYear = 365 * 86400;

  // Pack a row along the shorter side while its worst aspect ratio improves.
  function squarify(entries, x, y, width, height) {
    const items = entries.filter((entry) => entry.bytes > 0)
      .sort((a, b) => Number(a.category === "free") - Number(b.category === "free") || largest(a, b));
    const scale = width * height / sum(items);
    const rects = [];
    for (let i = 0; i < items.length && width > 0 && height > 0;) {
      const vertical = width >= height;
      const side = vertical ? height : width;
      const sideSquared = side ** 2;
      const first = items[i].bytes * scale;
      const worst = (area, min, max) => Math.max(sideSquared * max / area ** 2, area ** 2 / (sideSquared * min));
      let end = i + 1, area = first, min = first, max = first;
      while (end < items.length) {
        const next = items[end].bytes * scale;
        const nextMin = Math.min(min, next), nextMax = Math.max(max, next);
        if (worst(area + next, nextMin, nextMax) > worst(area, min, max)) break;
        min = nextMin;
        max = nextMax;
        area += next;
        end++;
      }
      const thickness = Math.min(area / side, vertical ? width : height);
      let offset = 0;
      while (i < end) {
        const entry = items[i++];
        const length = Math.min(entry.bytes * scale / thickness, side - offset);
        rects.push(vertical
          ? { entry, x, y: y + offset, width: thickness, height: length }
          : { entry, x: x + offset, y, width: length, height: thickness });
        offset += length;
      }
      if (vertical) { x += thickness; width -= thickness; }
      else { y += thickness; height -= thickness; }
    }
    return rects;
  }

  function withCategory(node, category, tileCategory) {
    return {
      ...node, category, tileCategory,
      children: node.children?.map((child) => withCategory(child, category, classifyTile(child, tileCategory))),
    };
  }

  function makeTree(report) {
    const children = (report.groups || []).map((group) => withCategory({
      ...group, name: categoryLabels[group.category],
    }, group.category, group.category));
    const missing = report.used - sum(children);
    if (missing > 0) children.push({ name: categoryLabels.other, bytes: missing, category: "other", tileCategory: "other" });
    return { name: tx("disk.rootName", "这块磁盘"), bytes: sum(children), children };
  }

  function topFolders(root) {
    const rows = [];
    function visit(node, parents) {
      if (node.dir) rows.push({ node, parents });
      for (const child of node.children || []) visit(child, [...parents, node]);
    }
    visit(root, []);
    return rows.sort((a, b) => largest(a.node, b.node) || (a.node.path < b.node.path ? -1 : 1)).slice(0, 8);
  }

  function hasDiskDirectories(report) {
    return report?.groups?.some((group) => group.children?.some((entry) => entry.dir && entry.path));
  }

  function diskView(state) {
    const hasPreview = hasDiskDirectories(state.progress);
    const canSwitch = state.scanning && hasDiskDirectories(state.report) && hasPreview;
    const previous = state.scanning && state.report?.total &&
      (!hasPreview || canSwitch && state.showPrevious);
    return { report: previous ? state.report : state.progress || state.report, canSwitch, previous };
  }

  function restoreDiskTrail(root, oldTrail, selected) {
    if (!root) return { stack: [], selected: null };
    const stack = [root];
    const key = (node) => node.path || node.category;
    for (const old of oldTrail.slice(1)) {
      const match = stack.at(-1).children?.find((node) => key(node) === key(old) && node.children?.length);
      if (!match) break;
      stack.push(match);
    }
    const next = selected && stack.length === oldTrail.length
      ? stack.at(-1).children?.find((node) => key(node) === key(selected))
      : null;
    return { stack, selected: next || null };
  }

  function mount({ api, esc, ico, narrow, size, when, fullTime, copy, toast, install, launch }) {
    const reports = new Map();
    let panel, machine, metrics, state;
    let root, stack, selected, colorBy, nodes, rows, reportOnScreen;
    const observer = new ResizeObserver(() => { if (panel) paintMap(); });
    const endpoint = (id, preview = false, knownAt = "") => {
      const query = new URLSearchParams(id ? { machine: id } : {});
      if (preview) query.set("preview", "1");
      if (knownAt) query.set("known_at", knownAt);
      return "/api/disk-scan?" + query;
    };
    const refresh = (entry) => { if (state === entry && panel?.isConnected) draw(); };

    async function load(entry, id) {
      entry.loading = true;
      entry.error = null;
      refresh(entry);
      const knownAt = entry.report?.at;
      try {
        const report = await api(endpoint(id, false, knownAt), { signal: AbortSignal.timeout(8000) });
        if (!report?.unchanged && entry.report?.at === knownAt && report?.at !== knownAt) entry.report = report;
      } catch (err) { entry.error = err; }
      finally { entry.loading = false; refresh(entry); }
    }

    async function scan() {
      const entry = state, { id, version } = machine;
      entry.scanning = true;
      entry.error = null;
      entry.showPrevious = true;
      refresh(entry);
      try {
        const { report } = await api(endpoint(id, true), {
          method: "POST", signal: AbortSignal.timeout(scanRequestMs),
          incomplete: tx("disk.incomplete", "磁盘扫描没有读完，请重新扫描"),
          progress(sample) { entry.progress = sample; refresh(entry); },
        });
        entry.report = report;
      } catch (err) {
        if (err.code === "old_node") { entry.old = true; entry.oldVersion = version; }
        entry.error = err;
      }
      finally {
        entry.scanning = false;
        entry.progress = null;
        refresh(entry);
      }
    }

    function attach(host, nextMachine, capacity) {
      const changed = panel !== host;
      const opening = !panel || machine?.id !== nextMachine.id;
      const reconnected = nextMachine.online && machine?.online === false;
      machine = nextMachine;
      metrics = capacity;
      if (changed) {
        detach();
        panel = host;
        const entry = reports.get(machine.id) || {};
        reports.set(machine.id, entry);
        if (state !== entry) {
          state = entry;
          reportOnScreen = null;
          root = selected = null;
          stack = [];
          colorBy = "category";
        }
        panel.addEventListener("click", click);
        panel.addEventListener("keydown", keydown);
      }
      if (!state.loading && !state.scanning && (opening || reconnected)) load(state, machine.id);
      draw();
    }

    function detach() {
      if (!panel) return;
      observer.disconnect();
      panel.removeEventListener("click", click);
      panel.removeEventListener("keydown", keydown);
      panel = null;
    }

    const forget = (id) => reports.delete(id);

    const color = (node) => colorBy === "age" && node.modified ? `var(--disk-age-${age(node)})` : categoryColor(node.tileCategory);
    const age = (node) => {
      const days = (Date.now() / 1000 - node.modified) / 86400;
      return days >= 365 ? 4 : days >= 180 ? 3 : days >= 30 ? 2 : 1;
    };
    const shownPath = (path) => {
      const home = reportOnScreen.home;
      return home && (path === home || path.startsWith(home + "/")) ? "~" + path.slice(home.length) : path;
    };
    const modified = (node) => node.modified ? tx("disk.modified", " · {time}修改", { time: when(node.modified * 1000) }) : "";
    const offline = () => !machine.online || state.error?.code === "offline";

    function draw() {
      const { report, canSwitch, previous } = diskView(state);
      const scanProgress = `<progress class="disk-scan-progress" aria-label="${esc(tx("disk.progressAria", "已用扫描时间"))}" max="${scanLimitSeconds}" value="0"></progress>`;
      const updateScanStatus = () => {
        const status = panel.querySelector("[data-disk-scan-status]");
        const bar = panel.querySelector(".disk-scan-progress");
        const elapsed = Math.min(scanLimitSeconds, (state.progress?.elapsed_ms || 0) / 1000);
        const files = state.progress ? tx("disk.filesRead", " · 已读 {n} 个文件", { n: state.progress.files.toLocaleString() }) : "";
        const label = tx("disk.scanningStatus", "正在扫描 · 已用 {elapsed} 秒，最多 {limit} 秒{files}", { elapsed: Math.floor(elapsed), limit: scanLimitSeconds, files });
        if (status && status.textContent !== label) status.textContent = label;
        if (bar) bar.value = elapsed;
      };
      const treeChanged = report !== reportOnScreen || panel._lang !== (globalThis.DuomuI18n?.getLang?.() || "zh");
      panel._lang = globalThis.DuomuI18n?.getLang?.() || "zh";
      if (treeChanged) {
        reportOnScreen = report;
        root = report ? makeTree(report) : null;
        ({ stack, selected } = restoreDiskTrail(root, stack, selected));
        rows = root ? topFolders(root) : [];
      }
      const total = report?.total || metrics?.disk_total;
      const used = report?.total ? report.used : metrics?.disk_used;
      const old = machine.online && (machine.disk_scan === false || state.old && state.oldVersion === machine.version);
      const hasMap = !old && report?.total > 0;
      const elapsedAtDeadline = Math.round(report?.elapsed_ms / 1000) || scanLimitSeconds;
      const actions = hasMap ? `<div class="disk-actions">
        <div class="seg disk-colors" role="group" aria-label="${esc(tx("disk.colorGroup", "着色"))}">${["category", "age"].map((mode) =>
          `<button type="button" class="${colorBy === mode ? "on" : ""}" aria-pressed="${colorBy === mode}" data-disk-color="${mode}">${mode === "age" ? tx("disk.byAge", "按修改时间") : tx("disk.byCategory", "按类别")}</button>`).join("")}</div>
        <button type="button" class="btn small" data-disk-act="scan" ${offline() || state.scanning ? "disabled" : ""}>${state.scanning ? tx("disk.scanning", "扫描中") : ico("refresh-cw") + tx("disk.rescan", "重新扫描")}</button></div>` : "";
      let contents;
      if (hasMap) {
        const free = { name: categoryLabels.free, category: "free", bytes: total - used };
        const entries = [...root.children, free].filter((node) => node.bytes > 0);
        const partial = report.timed_out || report.skipped || report.inode_limit;
        const sep = globalThis.DuomuI18n?.isEn?.() ? ", " : "、";
        const notes = [
          report.timed_out ? tx("disk.timedOutNote", "达到扫描时限（用时 {sec} 秒），大小为已扫描的下限。", { sec: elapsedAtDeadline }) : "",
          report.inode_limit ? tx("disk.inodeLimitNote", "硬链接数量超过统计上限，部分文件的占用未计入。") : "",
          report.skipped ? tx("disk.skippedNote", "有 {n} 项无法读取{paths}。", {
            n: report.skipped,
            paths: report.unreadable?.length ? tx("disk.skippedIncluding", "，包括 {list}", { list: report.unreadable.map((path) => esc(shownPath(path))).join(sep) }) : "",
          }) : "",
        ].filter(Boolean).join(" ");
        contents = `<p class="disk-lead">${tx("disk.lead", "<strong>{used}</strong><span> 已用，共 {total}，还剩 </span><strong>{free}</strong>", { used: size(used), total: size(total), free: size(free.bytes) })}</p>
          <div class="disk-meta" role="status">
          ${offline() ? `<span class="tag">${tx("disk.offlineTag", "电脑离线")}</span><span>${tx("disk.showingLast", "显示上次扫描结果")}</span>` : ""}
          ${state.scanning ? '<span data-disk-scan-status></span>' : `<span title="${esc(fullTime(report.at))}">${tx("disk.scannedAt", "扫描于 {time} · 用时 {sec} 秒", { time: esc(when(report.at)), sec: Math.max(.1, report.elapsed_ms / 1000).toFixed(1) })}</span>`}
          ${state.scanning ? `<span>${previous ? tx("disk.showingPrev", "显示上次结果") : tx("disk.showingLowerBound", "显示已扫描的下限")}</span>` : ""}
          ${canSwitch ? `<button type="button" data-disk-act="preview">${previous ? tx("disk.viewCurrent", "看本次目录") : tx("disk.viewPrev", "看上次结果")}</button>` : ""}
          <span>${tx("disk.writable", "普通用户可写 {size}", { size: size(report.writable) })}</span>${partial ? `<button type="button" data-disk-act="partial">${tx("disk.partial", "部分结果")}</button>` : ""}</div>
          ${state.scanning ? scanProgress : ""}
          <div class="disk-capacity" aria-hidden="true">${entries.map((node) => `<i class="${node.category === "free" ? "disk-free" : ""}" style="flex:${node.bytes};--disk-fill:${categoryColor(node.category)}"></i>`).join("")}</div>
          <div class="disk-legend">${entries.map((node) => `<span><i class="${node.category === "free" ? "disk-free" : ""}" style="--disk-fill:${categoryColor(node.category)}"></i>${categoryLabels[node.category]} <b>${size(node.bytes)}</b></span>`).join("")}</div>
          ${partial ? `<p class="disk-note" tabindex="-1">${ico("info")}<span>${notes}</span></p>` : ""}
          ${state.error && !offline() ? `<p class="disk-note" role="status">${esc(state.error.message)}</p>` : ""}
          <nav class="disk-crumb" aria-label="${esc(tx("disk.crumbAria", "目录层级"))}"></nav>
          <div class="disk-map${state.scanning && !previous ? " scanning" : ""}" role="group" tabindex="-1"></div>
          <div class="disk-legend disk-map-legend" role="group" aria-label="${esc(tx("disk.mapLegendAria", "方块图颜色"))}" hidden></div>
          <div class="disk-selection" aria-live="polite"></div>`;
      } else {
        let title = total ? tx("disk.emptyTitleUsed", "看看 {used} 都用在哪了", { used: size(used) }) : tx("disk.emptyTitle", "看看磁盘都用在哪了");
        let description = tx("disk.emptyDesc", "扫描你的用户目录和常见开发缓存，按大小列出来。只读，最多 {limit} 秒，扫到上限会标明「部分结果」。", { limit: scanLimitSeconds });
        let button = `<button class="btn primary" type="button" data-disk-act="scan">${ico("search")}${tx("disk.scanBtn", "扫描这台电脑")}</button>`;
        if (state.loading || state.scanning) {
          title = state.scanning ? '<span data-disk-scan-status></span>' : tx("disk.loadingLast", "正在读取上次扫描…");
          description = ""; button = "";
        } else if (offline()) {
          title = tx("disk.offlineTag", "电脑离线");
          description = tx("disk.offlineDesc", "电脑连接后可以扫描。"); button = "";
        } else if (old) {
          title = tx("disk.oldTitle", "这台电脑的 Duomu 还不会扫描目录");
          const verPart = machine.version ? tx("disk.oldVer", " 上是 {ver}，", { ver: esc(machine.version) }) : (globalThis.DuomuI18n?.isEn?.() ? ". " : "，");
          description = tx("disk.oldDesc", "{name}{ver}更新后回到这里就能看。", { name: esc(machine.name), ver: verPart });
          button = `<button class="btn" type="button" data-disk-act="update">${ico("copy")}${tx("disk.copyUpdateCmd", "复制更新命令")}</button>`;
        } else if (report?.timed_out) {
          title = tx("disk.partial", "部分结果");
          description = tx("disk.timedOutEmpty", "扫描于 {time}，等待 {sec} 秒后仍未读到磁盘容量。", { time: esc(when(report.at)), sec: elapsedAtDeadline });
        } else if (state.error) {
          title = esc(state.error.message);
        }
        contents = `<div class="disk-empty" role="status"><span>${ico(old ? "refresh-cw" : "hard-drive")}</span><h4>${title}</h4>${state.scanning ? scanProgress : ""}${description ? `<p>${description}</p>` : ""}${button}</div>`;
      }

      const html = `<section class="disk-card${offline() ? " stale" : ""}">
        <header class="disk-heading"><h3>${ico("hard-drive")}${tx("mc.diskUsageFull", "磁盘去向")}${total && used / total > .8 ? `<span class="pill attn">${tx("disk.almostFull", "快满了")}</span>` : ""}</h3>${actions}</header>
        ${contents}</section>${hasMap && rows.length ? folderList() : ""}`;
      if (html === panel._html) {
        if (state.scanning) updateScanStatus();
        if (treeChanged && hasMap) drawLevel();
        return;
      }
      const focused = document.activeElement;
      const refocusMap = focused?.closest(".disk-map, .disk-crumb, .disk-selection") && panel.contains(focused);
      const refocusPreview = focused?.dataset?.diskAct === "preview" && panel.contains(focused);
      panel.innerHTML = panel._html = html;
      if (state.scanning) updateScanStatus();
      observer.disconnect();
      const map = panel.querySelector(".disk-map");
      if (map) {
        observer.observe(map);
        drawLevel();
        if (refocusMap) map.focus({ preventScroll: true });
        if (refocusPreview) (panel.querySelector('[data-disk-act="preview"]') || map).focus({ preventScroll: true });
      }
    }

    function folderList() {
      return `<section class="card disk-top"><header class="card-h"><span>${tx("disk.topTitle", "占用最多的目录")}</span><small>${tx("disk.topHint", "点一行在上图定位")}</small></header>
        ${rows.map(({ node }, i) => `<button type="button" class="disk-folder-row" data-disk-row="${i}" style="--disk-fill:${color(node)}">
          <span class="disk-folder-icon">${ico(groupIcons[node.category])}</span>
          <span class="disk-folder-label"><span class="disk-folder-name">${esc(node.name)}</span><small>${categoryLabels[node.tileCategory]}${esc(modified(node))}</small>
          <span class="mono disk-path" title="${esc(node.path)}" dir="ltr">${esc(shownPath(node.path))}</span></span>
          <span class="disk-folder-bar"><i style="width:${node.bytes / rows[0].node.bytes * 100}%"></i></span><span>${size(node.bytes)}</span></button>`).join("")}</section>`;
    }

    function drawLevel(animate = false) {
      const nav = panel.querySelector(".disk-crumb"), map = panel.querySelector(".disk-map");
      nav.innerHTML = stack.map((entry, i) => i === stack.length - 1
        ? `<span aria-current="location">${esc(entry.name)}</span>`
        : `<button type="button" data-disk-up="${i}">${esc(entry.name)}</button>${ico("chevron-right")}`).join("");
      nav.scrollLeft = nav.scrollWidth;
      map.setAttribute("aria-label", tx("disk.mapAria", "{name} 的占用图", { name: stack.at(-1).name }));
      paintMap();
      if (animate && !matchMedia("(prefers-reduced-motion: reduce)").matches) {
        map.animate([{ opacity: .55, transform: "scale(.99)" }, { opacity: 1, transform: "none" }], { duration: 160 });
      }
      drawSelection();
    }

    function childrenOf(entry) {
      const children = entry.children || [];
      const rest = entry.bytes - sum(children);
      return children.length && rest > 0
        ? [...children, { name: tx("disk.other", "其他"), category: entry.category, tileCategory: "other", bytes: rest }]
        : children;
    }

    function paintMap() {
      const map = panel.querySelector(".disk-map");
      if (!map || !map.clientWidth) return;
      const width = map.clientWidth, height = map.clientHeight;
      const curr = stack.at(-1), phone = narrow();
      const free = reportOnScreen.total - reportOnScreen.used;
      const tiles = childrenOf(curr);
      const entries = stack.length === 1 ? [...tiles, { name: categoryLabels.free, bytes: free, category: "free", tileCategory: "free" }] : tiles;
      const rects = squarify(entries, 0, 0, width, height);

      nodes = [];
      const visibleCategories = new Set();
      function tile({ entry, x, y, width: w, height: h }, parents, nested = false) {
        visibleCategories.add(entry.tileCategory);
        const style = `--disk-fill:${color(entry)};left:${x}px;top:${y}px;width:${w}px;height:${h}px`;
        const label = w >= 44 && h >= 22 ? `<span>${esc(entry.name)}</span>${nested || h >= 40 ? `<small>${size(entry.bytes)}</small>` : ""}` : "";
        const labelText = `${entry.name} ${size(entry.bytes)}` +
          (colorBy === "category" && entry.path ? ` · ${categoryLabels[entry.tileCategory]}` : "");
        const pathTitle = esc(labelText + (entry.path ? " · " + shownPath(entry.path) : ""));
        const classes = `disk-tile${nested ? " disk-tile-group" : ""}${w >= 150 && h >= 70 ? " big" : ""}${entry === selected ? " selected" : ""}${entry.category === "free" ? " disk-free" : ""}`;
        const cold = entry.modified && Date.now() / 1000 - entry.modified >= oneYear && w >= 44 && h >= 44 ? ico("snowflake", "disk-cold") : "";
        if (!entry.path && !entry.children?.length) return `<div class="${classes}" style="${style}" title="${pathTitle}">${label}</div>`;
        // Small map cells stay visible. The enclosing directory and ranked list provide larger targets.
        if (phone && (w < 44 || h < 44)) return `<div class="${classes}" style="${style}" title="${pathTitle}">${label}</div>`;
        const i = nodes.push({ entry, parents }) - 1;
        const content = nested ? `<span class="disk-tile-heading">${label}</span>` : label;
        return `<button type="button" class="${classes}" style="${style}" data-disk-node="${i}" aria-label="${esc(labelText)}" title="${pathTitle}">${content}${cold}</button>`;
      }

      const html = rects.map((rect) => {
        const header = 22, children = childrenOf(rect.entry);
        if (phone || !children.length || rect.width < 96 || rect.height < header + 44) return tile(rect, stack);
        return tile(rect, stack, true) + squarify(children, rect.x + 2, rect.y + header, rect.width - 4, rect.height - header - 2)
          .map((child) => tile(child, [...stack, rect.entry])).join("");
      }).join("");
      if (map._html !== html) map.innerHTML = map._html = html;
      const legend = panel.querySelector(".disk-map-legend");
      const keys = colorBy === "category" ? Object.keys(categoryLabels).filter((key) => visibleCategories.has(key)) : [];
      const legendHTML = keys.map((key) => `<span><i aria-hidden="true" class="${key === "free" ? "disk-free" : ""}" style="--disk-fill:${categoryColor(key)}"></i>${categoryLabels[key]}</span>`).join("");
      if (legend.innerHTML !== legendHTML) legend.innerHTML = legendHTML;
      legend.hidden = !keys.length;
    }

    function drawSelection() {
      const detail = panel.querySelector(".disk-selection");
      const entry = selected;
      const pct = entry ? Math.round(entry.bytes / stack.at(-1).bytes * 100) : 0;
      detail.innerHTML = entry ? `<span class="disk-selected"><b>${esc(entry.name)}</b><span>${tx("disk.selMeta", "{cat} · {size} · 占这一层 {pct}%{mod}", { cat: categoryLabels[entry.tileCategory], size: size(entry.bytes), pct, mod: esc(modified(entry)) })}</span>
        <span class="mono disk-path" dir="ltr" title="${esc(entry.path)}">${esc(shownPath(entry.path))}</span></span>
        <button type="button" class="btn small ghost" data-disk-act="copy">${ico("copy")}${tx("disk.copyPath", "复制路径")}</button><button type="button" class="btn small" data-disk-act="launch" ${offline() || machine.agents?.length === 0 ? "disabled" : ""}>${ico("bot")}${tx("disk.launchClean", "派活清理…")}</button>`
        : `<span>${narrow() ? tx("disk.tipMobile", "点区块进入目录，点最底层的项目看详情。") : tx("disk.tipDesktop", "点区块进入目录，点最底层的项目看详情。Esc 返回上一级。")}</span>`;
    }

    function goUp(level) {
      stack = stack.slice(0, level + 1);
      selected = null;
      drawLevel(true);
      panel.querySelector(".disk-map").focus({ preventScroll: true });
    }

    function keydown(e) {
      if (e.key !== "Escape" || stack.length < 2) return;
      e.preventDefault();
      e.stopPropagation();
      goUp(stack.length - 2);
    }

    async function click(e) {
      const button = e.target.closest("button");
      if (!button) return;
      const { diskAct, diskRow, diskNode, diskUp, diskColor } = button.dataset;
      if (diskUp !== undefined) goUp(+diskUp);
      else if (diskColor) {
        colorBy = diskColor;
        draw();
        panel.querySelector(`[data-disk-color="${diskColor}"]`)?.focus({ preventScroll: true });
      } else if (diskRow !== undefined) {
        const { node, parents } = rows[diskRow];
        stack = parents;
        selected = node;
        drawLevel(true);
        const map = panel.querySelector(".disk-map");
        map.focus({ preventScroll: true });
        map.scrollIntoView({ block: "center", behavior: matchMedia("(prefers-reduced-motion: reduce)").matches ? "instant" : "smooth" });
      } else if (diskNode !== undefined) {
        const { entry, parents } = nodes[diskNode];
        if (entry.children?.length) {
          stack = [...parents, entry];
          selected = null;
          drawLevel(true);
          panel.querySelector(".disk-map").focus({ preventScroll: true });
        } else {
          stack = parents;
          selected = entry === selected ? null : entry;
          drawLevel();
          (panel.querySelector("button.disk-tile.selected") || panel.querySelector(".disk-map")).focus({ preventScroll: true });
        }
      } else if (diskAct === "scan") {
        await scan();
      } else if (diskAct === "preview") {
        state.showPrevious = !state.showPrevious;
        draw();
      } else if (diskAct === "partial") {
        panel.querySelector(".disk-note").focus();
      } else if (diskAct === "launch") {
        launch(machine, selected, size(selected.bytes));
      } else if (diskAct === "copy" || diskAct === "update") {
        try {
          await copy(diskAct === "copy" ? selected.path : install + (machine.hub ? " hub" : " node"));
          toast(tx("common.copied", "已复制"));
        } catch (err) { toast(err.message, "attn"); }
      }
    }

    return { attach, detach, forget };
  }

  window.duomuMachineDisk = { mount, squarify, makeTree, topFolders, diskView, restoreDiskTrail };
})();
