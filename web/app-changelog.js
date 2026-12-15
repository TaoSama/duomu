duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get renderChangelog() { return renderChangelog; },
    get closeChangelog() { return closeChangelog; },
  };

  const body = (0, shared.$)("#changelog-body");
  const versionLabel = (0, shared.$)("#changelog-version");
  const markdown = (0, shared.createRenderer)({ externalContent: true, hideComments: true, detectCodeLang: () => null });
  const RELEASE_SECTION_RE = {
    zh: /<!--\s*duomu-release:zh\s*-->([\s\S]*?)<!--\s*duomu-release:(?:en|end)\s*-->/,
    en: /<!--\s*duomu-release:en\s*-->([\s\S]*?)<!--\s*duomu-release:end\s*-->/,
  };
  const DATE_FORMATTERS = new Map();
  const PREVIEW_TOPIC_LIMIT = 3;
  let items = [], page = 0, currentVersion = "";
  let loaded = false, hasMore = false, loading = false, failed = false;
  let requestSeq = 0, controller = null, versionController = null, pendingRestore = null;
  const openDays = new Map();

  function releaseURL(raw) {
    try {
      const url = new URL(String(raw || ""));
      return url.protocol === "https:" && url.hostname === "github.com" ? url.href : "";
    } catch {
      return "";
    }
  }

  function currentLang() {
    return globalThis.DuomuI18n?.getLang?.() === "en" ? "en" : "zh";
  }

  function markedSection(source, lang) {
    const match = RELEASE_SECTION_RE[lang].exec(source);
    return match ? match[1].trim() : "";
  }

  function localizedBody(raw) {
    const source = String(raw || "");
    const zh = markedSection(source, "zh"), en = markedSection(source, "en");
    if (!zh && !en) return source;
    return (currentLang() === "en" ? en || zh : zh || en).trim();
  }

  function localDateKey(value) {
    const date = new Date(value);
    if (Number.isNaN(date.getTime())) return "unknown";
    return `${date.getFullYear()}-${String(date.getMonth() + 1).padStart(2, "0")}-${String(date.getDate()).padStart(2, "0")}`;
  }

  function todayKey() {
    return localDateKey(Date.now());
  }

  function dayOffset(dateKey) {
    if (dateKey === "unknown") return -1;
    const [year, month, day] = dateKey.split("-").map(Number);
    const today = new Date();
    return Math.round((new Date(today.getFullYear(), today.getMonth(), today.getDate()) - new Date(year, month - 1, day)) / 86400000);
  }

  function dateLabel(dateKey, latestDate) {
    if (dateKey === "unknown") return (0, shared.tx)("changelog.unknownDate", "日期未知");
    const [year, month, day] = dateKey.split("-").map(Number);
    const now = new Date();
    const locale = globalThis.DuomuI18n?.locale?.() || "zh-CN";
    const includeYear = year !== now.getFullYear();
    const key = `${locale}:${includeYear}`;
    let formatter = DATE_FORMATTERS.get(key);
    if (!formatter) {
      formatter = new Intl.DateTimeFormat(locale, {
        month: "long", day: "numeric", ...(includeYear ? { year: "numeric" } : {}),
      });
      DATE_FORMATTERS.set(key, formatter);
    }
    const formatted = formatter.format(new Date(year, month - 1, day));
    const offset = dayOffset(dateKey);
    const relative = offset === 0 ? (0, shared.tx)("common.today", "今天")
      : dateKey === latestDate ? (0, shared.tx)("changelog.recent", "最近发布")
        : offset === 1 ? (0, shared.tx)("common.yesterday", "昨天") : "";
    return relative ? `${relative} · ${formatted}` : formatted;
  }

  function previewParts(releases) {
    const topics = [];
    for (const release of releases) {
      const source = localizedBody(release.body);
      for (const match of source.matchAll(/^- (?:\*\*([^*\n]+)\*\*[：:]\s*)?(.+)$/gm)) {
        const topic = (match[1] || match[2]).trim();
        if (topic && !topics.includes(topic)) topics.push(topic);
      }
    }
    if (!topics.length) {
      return { topics: (0, shared.tx)("changelog.expandDay", "展开查看这一天的发布记录"), more: "" };
    }
    const english = currentLang() === "en";
    const shown = topics.slice(0, PREVIEW_TOPIC_LIMIT).join(english ? "; " : "；");
    const more = topics.length > PREVIEW_TOPIC_LIMIT
      ? (0, shared.tx)("changelog.moreTopics", "等 {count} 项", { count: topics.length }) : "";
    return { topics: shown, more };
  }

  function releaseHTML(release) {
    const tag = String(release.tag || "");
    const url = releaseURL(release.url);
    const title = (0, shared.esc)(tag);
    const external = (0, shared.ico)("external-link");
    const link = url
      ? `<a class="release-link" href="${(0, shared.esc)(url)}" target="_blank" rel="noopener noreferrer" title="${(0, shared.esc)((0, shared.tx)("changelog.open", "在 GitHub 查看 {version}", { version: tag }))}">${title}${external}</a>`
      : title;
    const time = (0, shared.hhmm)(release.published_at);
    const timeHTML = time ? `<time class="release-time" datetime="${(0, shared.esc)(release.published_at)}">${(0, shared.esc)(time)}</time>` : "";
    const localized = localizedBody(release.body).trim();
    const source = localized || (0, shared.tx)("changelog.noNotes", "这个版本没有补充说明。");
    return `<article class="changelog-release" id="version-${title}" data-version="${title}" tabindex="-1"><header class="release-header"><h3>${link}</h3>${timeHTML}</header><div class="changelog-notes rich">${markdown(source, { copyCode: false })}</div></article>`;
  }

  function groupHTML(date, releases, latestDate, oldestDate) {
    const title = (0, shared.esc)(dateLabel(date, latestDate));
    const isOldest = date === oldestDate && hasMore;
    const count = (0, shared.tx)(isOldest ? "changelog.loadedCount" : "changelog.versionCount", "{count} 个版本", { count: releases.length });
    const articles = `<div class="day-releases">${releases.map(releaseHTML).join("")}</div>`;
    if (date === todayKey()) {
      return `<section class="changelog-day" data-date="${date}"><div class="day-heading"><h2>${title}</h2><span class="day-count">${(0, shared.esc)(count)}</span></div>${articles}</section>`;
    }
    const open = openDays.has(date) ? openDays.get(date) : date === latestDate;
    const preview = previewParts(releases);
    const previewTitle = (0, shared.esc)([preview.topics, preview.more].filter(Boolean).join(" "));
    const previewHTML = `<span class="day-preview" title="${previewTitle}"><span class="day-preview-topics">${(0, shared.esc)(preview.topics)}</span>${preview.more ? ` <span class="day-preview-more">${(0, shared.esc)(preview.more)}</span>` : ""}</span>`;
    return `<details class="changelog-day" data-date="${date}"${open ? " open" : ""}><summary class="day-summary"><span class="day-chevron">${(0, shared.ico)("chevron-right")}</span><span class="day-title">${title}</span><span class="day-count">${(0, shared.esc)(count)}</span>${previewHTML}</summary>${articles}</details>`;
  }

  function stateHTML(title, text, retry = false) {
    const safeTitle = (0, shared.esc)(title), safeText = (0, shared.esc)(text);
    return `<div class="changelog-state" role="${retry ? "alert" : "status"}" tabindex="-1"><h2>${safeTitle}</h2><p>${safeText}</p>${retry ? `<button type="button" class="btn small" data-changelog-act="retry">${(0, shared.tx)("common.retry", "重试")}</button>` : ""}</div>`;
  }

  function syncVersionLabel() {
    versionLabel.textContent = currentVersion ? (0, shared.tx)("changelog.current", "当前版本 {version}", { version: currentVersion }) : "";
    versionLabel.hidden = !currentVersion;
  }

  function drawChangelog() {
    body.querySelectorAll("details.changelog-day").forEach((group) => openDays.set(group.dataset.date, group.open));
    const oldTop = body.scrollTop;
    syncVersionLabel();
    let html = "";
    if (loading && !items.length) {
      html = stateHTML((0, shared.tx)("changelog.loading", "正在读取发布记录…"), "");
    } else if (failed && !items.length) {
      html = stateHTML((0, shared.tx)("changelog.errorTitle", "暂时无法读取发布记录"), (0, shared.tx)("changelog.errorBody", "请检查网络后重试。"), true);
    } else if (loaded && !items.length) {
      html = stateHTML((0, shared.tx)("changelog.emptyTitle", "还没有发布记录"), (0, shared.tx)("changelog.emptyBody", "发布第一个版本后，这里会显示更新说明。"));
    } else if (items.length) {
      const groups = new Map();
      for (const release of items) {
        const date = localDateKey(release.published_at);
        if (!groups.has(date)) groups.set(date, []);
        groups.get(date).push(release);
      }
      const dates = [...groups.keys()], latestDate = dates[0], oldestDate = dates.at(-1);
      html = `<section class="changelog-list" aria-label="${(0, shared.tx)("changelog.listLabel", "发布记录")}">${dates.map((date) => groupHTML(date, groups.get(date), latestDate, oldestDate)).join("")}`;
      if (failed) {
        html += `<div class="changelog-inline-error" role="alert"><span>${(0, shared.tx)("changelog.errorBody", "请检查网络后重试。")}</span><button type="button" class="btn small" data-changelog-act="retry">${(0, shared.tx)("common.retry", "重试")}</button></div>`;
      } else if (hasMore) {
        html += `<button type="button" class="btn small changelog-more" data-changelog-act="more">${(0, shared.tx)("changelog.loadMore", "加载更早版本")}</button>`;
      } else {
        html += `<p class="changelog-end" tabindex="-1">${(0, shared.tx)("changelog.end", "已加载全部发布记录")}</p>`;
      }
      html += "</section>";
    }
    body.innerHTML = `${html}<div id="changelog-live" class="visually-hidden" aria-live="polite"></div>`;
    if (pendingRestore && items.length) {
      (0, shared.restoreSimpleScroll)(body, pendingRestore);
      pendingRestore = null;
    } else {
      body.scrollTop = oldTop;
    }
  }

  function announceAdded(previous) {
    const before = new Set(previous.map((release) => localDateKey(release.published_at)));
    const counts = new Map();
    for (const release of items.slice(previous.length)) {
      const date = localDateKey(release.published_at);
      counts.set(date, (counts.get(date) || 0) + 1);
    }
    const messages = [];
    for (const [date, count] of counts) {
      messages.push(before.has(date)
        ? (0, shared.tx)("changelog.dateAdded", "{date} 新增 {count} 个", { date: dateLabel(date, ""), count })
        : (0, shared.tx)("changelog.dateGroup", "新增 {date} 分组", { date: dateLabel(date, "") }));
    }
    body.querySelector("#changelog-live").textContent = messages.join(currentLang() === "en" ? "; " : "；");
  }

  async function loadChangelog(append, button, completeLatest = false) {
    if (loading || (append && !hasMore)) return;
    const nextPage = append ? page + 1 : 1;
    const previousItems = items;
    const request = ++requestSeq;
    let continueLatest = false;
    controller = new AbortController();
    loading = true;
    failed = false;
    if (button) {
      (0, shared.busy)(button, true);
      button.disabled = true;
    }
    if (!append) drawChangelog();
    try {
      const signal = controller.signal;
      if (!append && !currentVersion) {
        versionController?.abort();
        const ownVersionController = new AbortController();
        versionController = ownVersionController;
        void (0, shared.api)("/api/version", { signal: ownVersionController.signal }).then((data) => {
          if (versionController !== ownVersionController) return;
          currentVersion = String(data?.version || "");
          syncVersionLabel();
        }).catch((error) => {
          if (versionController !== ownVersionController) return;
          console.warn("loading current version:", error);
        }).finally(() => {
          if (versionController === ownVersionController) versionController = null;
        });
      }
      const data = await (0, shared.api)(`/api/releases?page=${nextPage}`, { signal });
      if (request !== requestSeq) return;
      if (!data || !Array.isArray(data.items)) throw new Error("invalid release response");
      items = append ? items.concat(data.items) : data.items;
      page = nextPage;
      hasMore = !!data.has_more;
      loaded = true;
      continueLatest = completeLatest && hasMore && (items.length === 0 || localDateKey(items[0].published_at) === localDateKey(items.at(-1).published_at));
    } catch (error) {
      if (request !== requestSeq) return;
      failed = true;
      console.error("loading release notes:", error);
    } finally {
      if (request !== requestSeq) return;
      controller = null;
      loading = false;
      drawChangelog();
      if (continueLatest) {
        void loadChangelog(true, null, true);
        return;
      }
      if (!failed && append && button) announceAdded(previousItems);
      if (button) {
        const action = failed ? "retry" : "more";
        let target = body.querySelector(`[data-changelog-act="${action}"]`);
        // Completion always lands on the end marker, never inside a day group.
        if (!failed && !hasMore) target = body.querySelector(".changelog-end");
        target ||= body.querySelector(".changelog-state");
        target?.focus({ preventScroll: true });
      }
    }
  }

  function renderChangelog(restore = null) {
    if (restore) pendingRestore = restore;
    drawChangelog();
    if (!loaded && !loading && !failed) void loadChangelog(false, null, true);
  }

  function closeChangelog() {
    requestSeq++;
    controller?.abort();
    controller = null;
    versionController?.abort();
    versionController = null;
    loading = false;
    failed = false;
    pendingRestore = null;
  }

  body.addEventListener("click", async (event) => {
    const button = event.target.closest("button[data-changelog-act]");
    if (!button || !body.contains(button)) return;
    const action = button.dataset.changelogAct;
    if (action === "more") await loadChangelog(true, button);
    else if (action === "retry") await loadChangelog(items.length > 0, button, true);
  });
});
