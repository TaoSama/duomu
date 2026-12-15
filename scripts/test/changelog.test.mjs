import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const source = readFileSync(new URL("../../web/app-changelog.js", import.meta.url), "utf8");
const flush = async () => {
  await new Promise((resolve) => setImmediate(resolve));
  await new Promise((resolve) => setImmediate(resolve));
};
const deferred = () => {
  let resolve, reject;
  const promise = new Promise((res, rej) => { resolve = res; reject = rej; });
  return { promise, resolve, reject };
};
const escapeHTML = (value) => String(value).replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;");
const dayAgo = (days) => {
  const date = new Date();
  date.setDate(date.getDate() - days);
  date.setHours(12, 0, 0, 0);
  return date.toISOString();
};
const bilingual = (zh, en) => `<!-- duomu-release:zh -->\n${zh}\n<!-- duomu-release:en -->\n${en}\n<!-- duomu-release:end -->`;
const release = (tag, overrides = {}) => ({
  tag,
  body: bilingual(`## 新功能\n\n- **中文 ${tag}**：中文说明。`, `## New features\n\n- **English ${tag}**: English description.`),
  published_at: dayAgo(0),
  url: `https://github.com/TaoSama/duomu/releases/tag/${tag}`,
  ...overrides,
});

const previewTitle = (html) => html.match(/class="day-preview" title="([^"]*)"/)?.[1] || "";

const enMessages = {
  "changelog.current": "Current version {version}",
  "changelog.recent": "Latest release day",
  "changelog.versionCount": "{count} releases",
  "changelog.loadedCount": "{count} loaded",
  "changelog.loadMore": "Load older releases",
  "changelog.moreTopics": "and more ({count} total)",
  "changelog.end": "All releases loaded",
  "changelog.dateAdded": "{count} added to {date}",
  "changelog.dateGroup": "Added the {date} group",
  "common.today": "Today",
  "common.yesterday": "Yesterday",
  "common.retry": "Retry",
};

function fixture(handler) {
  const live = { textContent: "" };
  const body = {
    innerHTML: "", scrollTop: 0, listeners: {},
    addEventListener(type, fn) { this.listeners[type] = fn; },
    contains: () => true,
  };
  const version = { textContent: "", hidden: true };
  const calls = [], logs = [], focused = [];
  let lang = "zh";
  const focusTarget = (selector) => ({ focus: (options) => focused.push({ selector, options }), closest: () => null });
  body.querySelector = (selector) => {
    if (selector === "#changelog-live") return live;
    const action = selector.match(/data-changelog-act="(\w+)"/)?.[1];
    if (action && !body.innerHTML.includes(`data-changelog-act="${action}"`)) return null;
    if ([".changelog-state", ".changelog-end"].includes(selector) && !body.innerHTML.includes(selector.slice(1))) return null;
    return focusTarget(selector);
  };
  body.querySelectorAll = (selector) => {
    if (selector === "details.changelog-day") {
      return [...body.innerHTML.matchAll(/<details class="changelog-day" data-date="([^"]+)"( open)?>/g)].map((match) => ({ dataset: { date: match[1] }, open: !!match[2] }));
    }
    const count = body.innerHTML.split('class="changelog-release"').length - 1;
    return Array.from({ length: count }, (_, index) => focusTarget(`${selector}:${index}`));
  };
  const shared = {
    $: (selector) => selector === "#changelog-body" ? body : version,
    esc: escapeHTML,
    tx: (key, zh, vars) => (lang === "en" ? enMessages[key] || zh : zh).replace(/\{(\w+)\}/g, (_, key) => vars?.[key] ?? ""),
    hhmm: (value) => {
      const date = new Date(value);
      return Number.isNaN(date.getTime()) ? "" : new Intl.DateTimeFormat("zh-CN", { hour: "2-digit", minute: "2-digit", hourCycle: "h23" }).format(date);
    },
    ico: (name) => `<svg data-icon="${name}"></svg>`,
    createRenderer: (options) => {
      assert.equal(options.externalContent, true);
      return (text) => `<p>${escapeHTML(text)}</p>`;
    },
    restoreSimpleScroll: (el, snap) => { el.scrollTop = snap.atBottom ? 9999 : snap.scrollTop; },
    busy: (button, on) => { button.busy = on; },
    api: async (path, options) => {
      calls.push({ path, options });
      return handler(path, options);
    },
  };
  let bindings;
  const context = {
    duomuApp: {
      register(init) {
        const iterator = init(shared);
        bindings = iterator.next().value;
        iterator.next();
      },
    },
    DuomuI18n: { getLang: () => lang, locale: () => lang === "en" ? "en-US" : "zh-CN" },
    URL,
    AbortController,
    console: { warn: (...args) => logs.push(args), error: (...args) => logs.push(args) },
  };
  vm.runInNewContext(source, context);
  return {
    body, version, calls, logs, focused, live, ...bindings,
    setLang(value) { lang = value; },
    click(action) {
      const button = { dataset: { changelogAct: action }, disabled: false, busy: false };
      return body.listeners.click({ target: { closest: () => button } });
    },
  };
}

test("renders localized releases, safe links and preserves expanded days on language redraw", async () => {
  const old = dayAgo(1);
  const app = fixture(async (path) => path === "/api/version"
    ? { version: "v2" }
    : { items: [release("v2"), release("v1", { published_at: old, body: "<img src=x onerror=alert(1)>" })], has_more: false });
  app.renderChangelog({ scrollTop: 42, atBottom: false });
  await flush();
  assert.match(app.body.innerHTML, /中文 v2/);
  assert.doesNotMatch(app.body.innerHTML, /English v2/);
  assert.match(app.body.innerHTML, /<section class="changelog-list"/);
  assert.doesNotMatch(app.body.innerHTML, /<main\b/);
  assert.match(app.body.innerHTML, /target="_blank" rel="noopener noreferrer"/);
  assert.doesNotMatch(app.body.innerHTML, /<img src=x/);
  assert.match(app.body.innerHTML, /&lt;img src=x/);
  assert.match(app.body.innerHTML, /data-icon="external-link"/);
  assert.equal(app.body.scrollTop, 42);
  assert.equal(app.version.textContent, "当前版本 v2");
  assert.equal(app.calls.length, 2);
  const day = [...app.body.innerHTML.matchAll(/data-date="([^"]+)"/g)].at(-1)[1];
  app.body.innerHTML = app.body.innerHTML.replace(`data-date="${day}"`, `data-date="${day}" open`);
  app.setLang("en");
  app.renderChangelog();
  assert.match(app.body.innerHTML, /English v2/);
  assert.doesNotMatch(app.body.innerHTML, /中文 v2/);
  assert.match(app.body.innerHTML, new RegExp(`data-date="${day}" open`));
  assert.match(app.body.innerHTML, /Today/);
  assert.equal(app.calls.length, 2);
});

test("missing selected language falls back to the other marked language", async () => {
  const app = fixture(async (path) => path === "/api/version" ? { version: "v2" } : {
    items: [release("v2", { body: "<!-- duomu-release:en -->\n## Fixes\n\n- **English only**: Fallback copy.\n<!-- duomu-release:end -->" })], has_more: false,
  });
  app.renderChangelog();
  await flush();
  assert.match(app.body.innerHTML, /English only/);
  app.setLang("en");
  app.renderChangelog();
  assert.match(app.body.innerHTML, /English only/);
});

test("day preview lists three deduplicated titles and the total count in both languages", async () => {
  const old = dayAgo(1);
  const app = fixture(async (path) => path === "/api/version" ? { version: "v4" } : {
    items: [
      release("v4", { published_at: old }),
      release("v3", { published_at: old }),
      release("v2", { published_at: old }),
      release("v1", { published_at: old }),
      release("v4-duplicate", { published_at: old, body: release("v4").body }),
    ],
    has_more: false,
  });
  app.renderChangelog();
  await flush();
  assert.equal(previewTitle(app.body.innerHTML), "中文 v4；中文 v3；中文 v2 等 4 项");
  assert.match(app.body.innerHTML, /<span class="day-preview-more">等 4 项<\/span>/);
  app.setLang("en");
  app.renderChangelog();
  assert.equal(previewTitle(app.body.innerHTML), "English v4; English v3; English v2 and more (4 total)");
  assert.match(app.body.innerHTML, /English v2<\/span> <span class="day-preview-more">and more \(4 total\)<\/span>/);
});

test("day preview omits the suffix when exactly three topics remain", async () => {
  const old = dayAgo(1);
  const app = fixture(async (path) => path === "/api/version" ? { version: "v3" } : {
    items: [release("v3", { published_at: old }), release("v2", { published_at: old }), release("v1", { published_at: old })],
    has_more: false,
  });
  app.renderChangelog();
  await flush();
  assert.equal(previewTitle(app.body.innerHTML), "中文 v3；中文 v2；中文 v1");
  assert.doesNotMatch(app.body.innerHTML, /day-preview-more/);
});

test("day preview keeps its expansion hint when no topic titles are available", async () => {
  const app = fixture(async (path) => path === "/api/version" ? { version: "v1" } : {
    items: [release("v1", { published_at: dayAgo(1), body: "本次仅重新打包。" })],
    has_more: false,
  });
  app.renderChangelog();
  await flush();
  assert.equal(previewTitle(app.body.innerHTML), "展开查看这一天的发布记录");
});

test("version failure does not block or hide readable releases", async () => {
  const version = deferred();
  const app = fixture(async (path) => {
    if (path === "/api/version") return version.promise;
    return { items: [release("v2")], has_more: false };
  });
  app.renderChangelog();
  await flush();
  assert.match(app.body.innerHTML, /v2/);
  assert.doesNotMatch(app.body.innerHTML, /暂时无法读取发布记录/);
  assert.equal(app.version.hidden, true);
  version.reject(new Error("version unavailable"));
  await flush();
  assert.equal(app.logs.length, 1);
});

test("leaving aborts a version request that outlives the releases response", async () => {
  const version = deferred();
  const app = fixture(async (path) => {
    if (path === "/api/version") return version.promise;
    return { items: [release("v2")], has_more: false };
  });
  app.renderChangelog();
  await flush();
  const versionSignal = app.calls.find((call) => call.path === "/api/version")?.options.signal;
  assert.equal(versionSignal.aborted, false);
  app.closeChangelog();
  assert.equal(versionSignal.aborted, true);
  version.resolve({ version: "late-version" });
  await flush();
  assert.equal(app.version.hidden, true);
});

test("initial load completes every release from the newest local day", async () => {
  const app = fixture(async (path) => {
    if (path === "/api/version") return { version: "v3" };
    return path.endsWith("page=2")
      ? { items: [release("v1", { published_at: dayAgo(1) })], has_more: false }
      : { items: [release("v3"), release("v2")], has_more: true };
  });
  app.renderChangelog();
  await flush();
  assert.equal(app.calls.filter((call) => call.path.endsWith("page=2")).length, 1);
  assert.equal(app.body.innerHTML.split('class="changelog-release"').length - 1, 3);
  assert.match(app.body.innerHTML, /2 个版本/);
  assert.match(app.body.innerHTML, / Yesterday|昨天 · /);
  assert.doesNotMatch(app.body.innerHTML, /data-changelog-act="more"/);
});

test("version response survives automatic latest-day pagination", async () => {
  const version = deferred();
  const app = fixture(async (path) => {
    if (path === "/api/version") return version.promise;
    return path.endsWith("page=2")
      ? { items: [release("v1", { published_at: dayAgo(1) })], has_more: false }
      : { items: [release("v3"), release("v2")], has_more: true };
  });
  app.renderChangelog();
  await flush();
  assert.equal(app.calls.filter((call) => call.path.endsWith("page=2")).length, 1);
  version.resolve({ version: "v3" });
  await flush();
  assert.equal(app.version.textContent, "当前版本 v3");
  assert.equal(app.version.hidden, false);
});

test("empty filtered pages continue until a visible release is found", async () => {
  const app = fixture(async (path) => {
    if (path === "/api/version") return { version: "v1" };
    return path.endsWith("page=2")
      ? { items: [release("v1")], has_more: false }
      : { items: [], has_more: true };
  });
  app.renderChangelog();
  await flush();
  assert.equal(app.calls.filter((call) => call.path.endsWith("page=2")).length, 1);
  assert.match(app.body.innerHTML, /class="changelog-release"/);
  assert.doesNotMatch(app.body.innerHTML, /还没有发布记录/);
});

test("pagination merges date groups and announces added releases", async () => {
  const app = fixture(async (path) => {
    if (path === "/api/version") return { version: "v4" };
    if (path.endsWith("page=3")) return { items: [release("v1", { published_at: dayAgo(2) })], has_more: false };
    if (path.endsWith("page=2")) return { items: [release("v2", { published_at: dayAgo(2) })], has_more: true };
    return { items: [release("v4"), release("v3", { published_at: dayAgo(1) })], has_more: true };
  });
  app.renderChangelog();
  await flush();
  await app.click("more");
  assert.match(app.live.textContent, /新增 .* 分组/);
  assert.match(app.body.innerHTML, /id="changelog-live" class="visually-hidden" aria-live="polite"/);
  assert.equal(app.focused.at(-1).selector, '[data-changelog-act="more"]');
  await app.click("more");
  assert.doesNotMatch(app.body.innerHTML, /data-changelog-act="more"/);
  assert.match(app.body.innerHTML, /已加载全部发布记录/);
  assert.equal(app.body.innerHTML.split('class="changelog-release"').length - 1, 4);
  assert.equal(app.focused.at(-1).selector, ".changelog-end");
});

test("last page focuses the end marker when merging into an expanded day", async () => {
  const app = fixture(async (path) => {
    if (path === "/api/version") return { version: "v3" };
    if (path.endsWith("page=2")) return { items: [release("v1", { published_at: dayAgo(1) })], has_more: false };
    return {
      items: [release("v3", { published_at: dayAgo(1) }), release("v2", { published_at: dayAgo(2) })],
      has_more: true,
    };
  });
  app.renderChangelog();
  await flush();
  await app.click("more");
  assert.equal(app.focused.at(-1).selector, ".changelog-end");
});

test("initial failure offers retry and an empty response has an empty state", async () => {
  let fail = true;
  const app = fixture(async (path) => {
    if (path === "/api/version") return { version: "v2" };
    if (fail) throw new Error("upstream unavailable");
    return { items: [], has_more: false };
  });
  app.renderChangelog();
  await flush();
  assert.match(app.body.innerHTML, /暂时无法读取发布记录/);
  assert.match(app.body.innerHTML, /data-changelog-act="retry"/);
  fail = false;
  await app.click("retry");
  assert.match(app.body.innerHTML, /还没有发布记录/);
  assert.equal(app.focused.at(-1).selector, ".changelog-state");
});

test("failed pagination preserves read items and retries the same next page", async () => {
  let fail = true;
  const app = fixture(async (path) => {
    if (path === "/api/version") return { version: "v3" };
    if (path.endsWith("page=2")) {
      if (fail) throw new Error("page two unavailable");
      return { items: [release("v1", { published_at: dayAgo(2) })], has_more: false };
    }
    return { items: [release("v3"), release("v2", { published_at: dayAgo(1) })], has_more: true };
  });
  app.renderChangelog();
  await flush();
  await app.click("more");
  assert.match(app.body.innerHTML, /v2/);
  assert.match(app.body.innerHTML, /changelog-inline-error/);
  assert.equal(app.focused.at(-1).selector, '[data-changelog-act="retry"]');
  fail = false;
  await app.click("retry");
  assert.match(app.body.innerHTML, /v1/);
  assert.doesNotMatch(app.body.innerHTML, /changelog-inline-error/);
  assert.equal(app.calls.filter((call) => call.path.endsWith("page=2")).length, 2);
});

test("leaving aborts the request and a stale response cannot replace a newer visit", async () => {
  const first = deferred(), second = deferred();
  let releaseCall = 0;
  const app = fixture((path) => {
    if (path === "/api/version") return Promise.resolve({ version: "v2" });
    return (++releaseCall === 1 ? first : second).promise;
  });
  app.renderChangelog();
  const firstSignal = app.calls.find((call) => call.path.endsWith("page=1"))?.options.signal;
  app.closeChangelog();
  assert.equal(firstSignal.aborted, true);
  app.renderChangelog();
  first.resolve({ items: [release("old")], has_more: false });
  await flush();
  assert.doesNotMatch(app.body.innerHTML, /old/);
  second.resolve({ items: [release("new")], has_more: false });
  await flush();
  assert.match(app.body.innerHTML, /new/);
  assert.doesNotMatch(app.body.innerHTML, /old/);
});
