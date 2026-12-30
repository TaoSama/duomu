import { readAppSource } from "./app-source.cjs";
// web/header_status.js: generic header status slot rendering & safety.
// node --test scripts/test/*.test.mjs
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const ctx = { window: {} };
vm.runInNewContext(readFileSync(new URL("../../web/header_status.js", import.meta.url), "utf8"), ctx);
const hs = ctx.window.duomuHeaderStatus;

test("empty slots render nothing", () => {
  assert.equal(hs.render([]), "");
  assert.equal(hs.render(null), "");
});

test("renders desktop items, mini bars, subline, and popover sections safely", () => {
  const html = hs.render([{
    id: "meter",
    name: "Meter",
    label: "Meter",
    state: "ok",
    status: {
      title: "Meter <script>",
      compact: "5H 62% · 7D 30%",
      subline: "Reset 23:40",
      updated_at: "2026-11-26T14:00:00Z",
      items: [
        { label: "5H", value: "62%", percent: 62, tone: "ok" },
        { label: "7D", value: "30%", percent: 30, tone: "warn" },
      ],
      sections: [{
        title: "Pool",
        meta: "2/2",
        rows: [{
          label: "Primary",
          badge: "Pro",
          value: "62%",
          current: true,
          meters: [{ label: "5H", value: "62%", percent: 140, tone: "bad-tone" }],
        }],
      }],
    },
  }], { openId: "meter", when: () => "刚刚" });

  assert.match(html, /Meter &lt;script&gt;/);
  assert.doesNotMatch(html, /<script>/);
  assert.match(html, /width:62%/);
  assert.match(html, /width:100%/); // clamped from 140
  assert.doesNotMatch(html, /hs-bad-tone/); // unknown tones ignored
  assert.match(html, /hs-ok/);
  assert.match(html, /hs-warn/);
  assert.match(html, /Reset 23:40/);
  assert.match(html, /aria-expanded="true"/);
  assert.doesNotMatch(html, /data-hs-fold=/);
  assert.match(html, /刚刚/);
});

test("mobile summary always stays expanded without a collapse toggle", () => {
  const html = hs.render([{
    id: "m",
    name: "M",
    state: "ok",
    status: {
      compact: "Pool 2/2 · 5H 62% · 7D 30%",
      items: [{ label: "5H", value: "62%", percent: 62 }],
    },
  }]);
  assert.doesNotMatch(html, /is-folded/);
  assert.doesNotMatch(html, /hs-fold-btn/);
  assert.match(html, /hs-mobile-t">Pool 2\/2 · 5H 62% · 7D 30%</);
});

test("starting and error states render clear fallbacks", () => {
  const starting = hs.render([{ id: "s", name: "S", state: "starting" }]);
  assert.match(starting, /启动中/);
  const failed = hs.render([{ id: "e", name: "E", state: "error", error: "timeout" }]);
  assert.match(failed, /timeout/);
  assert.match(failed, /class="hs-err" data-hs-key="error"/);
});

test("pinned state renders pin badge, scrim, and close button", () => {
  const html = hs.render([{ id: "p", name: "P", state: "ok", status: { items: [{ label: "A", value: "1" }] } }], { openId: "p", pinnedId: "p" });
  assert.match(html, /is-pinned/);
  assert.match(html, /已固定/);
  assert.match(html, /data-hs-close/);
  assert.match(html, /hs-scrim/);
});

test("renders collapsible sections with icons, sublabels, multi-badges, metrics, and folded rows", () => {
  const slot = {
    id: "pool",
    name: "Pool",
    state: "ok",
    status: {
      items: [{ label: "5H", value: "80%", percent: 80 }],
      sections: [{
        title: "Claude",
        meta: "3 个账号",
        icon: "claude",
        collapsible: true,
        rows: [
          {
            label: "Primary OAuth",
            sublabel: "user@example.com",
            badges: [
              { text: "Max 5x ($100)" },
              { text: "额度保护", tone: "warn" },
            ],
            metric: { label: "并发", value: "2/100", percent: 2 },
            meters: [{ label: "5H", value: "剩 80%", sub: "用 20% · 2h 后 (03:00)", percent: 80 }],
          },
          {
            label: "其余 2 个账号额度充足",
            detail: "所有窗口 ≥90%，状态正常",
            folded_rows: [
              { label: "healthy1@example.com", badges: [{ text: "Pro" }] },
              { label: "healthy2@example.com", badges: [{ text: "Free", tone: "muted" }] },
            ],
          },
        ],
      }],
    },
  };

  const expanded = hs.render([slot], {
    openId: "pool",
    icons: { claude: '<svg data-ico="claude"></svg>' },
  });
  assert.match(expanded, /data-hs-sec="pool:Claude"/);
  assert.match(expanded, /data-ico="claude"/);
  assert.match(expanded, /Primary OAuth/);
  assert.match(expanded, /hs-row-sub"[^>]*>user@example\.com</);
  assert.match(expanded, /Max 5x \(\$100\)/);
  assert.match(expanded, /hs-badge hs-warn">额度保护</);
  assert.match(expanded, /hs-row-metric/);
  assert.match(expanded, /2\/100/);
  assert.match(expanded, /data-hs-fold-row="pool:Claude:1"/);
  assert.doesNotMatch(expanded, /healthy1@example\.com/);

  // Expanding the folded row reveals its children.
  const withFoldOpen = hs.render([slot], {
    openId: "pool",
    expandedFolds: { "pool:Claude:1": true },
  });
  assert.match(withFoldOpen, /healthy1@example\.com/);
  assert.match(withFoldOpen, /healthy2@example\.com/);
  assert.match(withFoldOpen, />收起</);

  // Collapsing the section hides its rows.
  const collapsed = hs.render([slot], {
    openId: "pool",
    secState: { "pool:Claude": true },
  });
  assert.match(collapsed, /is-collapsed/);
  assert.doesNotMatch(collapsed, /Primary OAuth/);
});

test("renders interactive selectable rows, section chips, and brand accents", () => {
  const html = hs.render([{
    id: "meter",
    name: "Meter",
    state: "ok",
    status: {
      items: [{ label: "Codex", value: "2/2", icon: "codex", accent: "codex" }],
      sections: [{
        title: "Pools",
        chips: [
          { label: "跟随模型", selected: false, action: { name: "set_focus", args: { focus: "auto" } } },
          { label: "全部", selected: false, action: { name: "set_focus", args: { focus: "all" } } },
        ],
        rows: [{
          label: "Codex",
          icon: "codex",
          accent: "codex",
          selected: true,
          action: { name: "set_focus", args: { focus: "codex" }, label: "切换顶栏显示" },
          meters: [{ label: "7D", value: "剩 26%", percent: 26, tone: "hot" }],
        }],
      }],
    },
  }], { openId: "meter", icons: { codex: '<svg data-ico="codex"></svg>' } });

  assert.match(html, /hs-brand-codex/);
  assert.match(html, /is-selected/);
  assert.match(html, /is-action/);
  assert.match(html, /data-hs-action="set_focus"/);
  assert.match(html, /aria-pressed="true"/);
  assert.match(html, /hs-hot/);
  assert.match(html, /hs-chips seg/);
  assert.match(html, /hs-chip/);
  assert.match(html, /跟随模型/);
  assert.match(html, /data-hs-sec-box="meter:Pools"/);
  assert.match(html, /data-hs-key="meter:Pools:0"/);
  assert.equal(typeof hs.patch, "function");
});

test("keeps section meta hint visible alongside mode chips, omits pin hint on clickable rows while preserving selected tag, and keeps extension logo on mobile", () => {
  const html = hs.render([{
    id: "meter",
    name: "Meter",
    icon_url: "/api/ext/meter/icon",
    state: "ok",
    status: {
      compact: "Claude 82% · Codex 53%",
      items: [{ label: "Claude", value: "82%", icon: "claude", accent: "claude" }],
      sections: [{
        title: "模型池额度",
        meta: "点击卡片切换顶栏显示",
        chips: [
          { label: "跟随模型", selected: true, action: { name: "set_focus", args: { focus: "auto" } } },
          { label: "全部", selected: false, action: { name: "set_focus", args: { focus: "all" } } },
        ],
        rows: [
          {
            label: "Claude",
            selected: false,
            action: { name: "set_focus", args: { focus: "claude" }, label: "固定 Claude" },
          },
          {
            label: "Codex",
            selected: true,
            action: { name: "set_focus", args: { focus: "codex" }, label: "取消固定" },
          },
        ],
      }],
    },
  }], { openId: "meter", icons: { claude: '<svg data-ico="claude"></svg>' } });

  assert.match(html, /hs-sec-sub">点击卡片切换顶栏显示</);
  assert.match(html, /hs-chips seg/);
  assert.doesNotMatch(html, /hs-act-hint|固定顶栏/);
  assert.match(html, /data-hs-action="set_focus"/);
  assert.match(html, /hs-sel-tag/);
  assert.match(html, /hs-mobile-ico"><img class="src-logo" src="\/api\/ext\/meter\/icon"/);
});

test("desktop falls back to compact text when items are absent", () => {
  const html = hs.render([{
    id: "compact-only",
    name: "Meter",
    state: "ok",
    status: { compact: "Quota 88%", subline: "Reset 12:00" },
  }]);
  assert.match(html, /hs-desktop">.*Quota 88%/);
  assert.match(html, /Reset 12:00/);
});

test("renders section link button with data-hs-href alongside section sub-meta", () => {
  const html = hs.render([{
    id: "usage",
    name: "订阅用量",
    state: "ok",
    status: {
      items: [{ label: "今日", value: "240M" }],
      sections: [{
        title: "今日用量",
        meta: "预计全天 ≈ 384M · 平时全天 360M",
        link: { label: "查看明细", href: "#/devices/stats" },
        rows: [{ label: "合计", value: "240M" }],
      }],
    },
  }], { openId: "usage" });
  assert.match(html, /class="hs-sec-link" data-hs-href="#\/devices\/stats"/);
  assert.match(html, /查看明细/);
  assert.match(html, /class="hs-sec-sub">预计全天 ≈ 384M · 平时全天 360M</);
});

test("Router header prioritizes paused delivery, its queue, and active workers", () => {
  const app = readAppSource();
  const summary = vm.runInNewContext(`
    let sup;
    const workerBusy = (w) => w.status === "working";
    ${app.slice(app.indexOf("  function activeWorkerSummary("), app.indexOf("  const find = (id)"))}
    ${app.slice(app.indexOf("  const routerQueued ="), app.indexOf("  let freshnessSeq ="))}
    ${app.slice(app.indexOf("  function routerQueueSummary("), app.indexOf("  const pendingSays ="))}
    (state) => { sup = state; return routerQueueSummary(sup.workers.filter((w) => !w.ended)); };
  `);
  const working = { status: "working" }, idle = { status: "idle" }, ended = { ...working, ended: true };
  assert.equal(summary({ paused: true, queued_router: 2, workers: [working, idle] }), "已暂停投递");
  assert.equal(summary({ queued_router: 2, workers: [working, idle] }), "2 条事件排队中");
  assert.equal(summary({ queued: 3, workers: [working] }), "3 条事件排队中");
  assert.equal(summary({ queued_router: 0, queued: 3, workers: [working, idle, ended] }), "1 个 Agent 在跑");
  assert.equal(summary({ queued_router: 0, workers: [idle, idle, ended] }), "派出 2 个 Agent");
  assert.equal(summary({ queued_router: 0, workers: [ended] }), "");
});

test("provider load folds use their stable key and keep an explicit collapsed choice", () => {
  const key = "usage:订阅额度:ext:sample:models";
  const slots = [{ id: "usage", state: "ok", status: { sections: [{
    title: "订阅额度",
    rows: [{ label: "模型负载", key: "ext:sample:models", expanded: true, folded_rows: [{
      label: "<Example>", value: "1.7x", badges: [{ text: "中负载", tone: "warn" }],
    }] }],
  }] } }];
  const open = hs.render(slots, { openId: "usage" });
  assert.match(open, /data-hs-fold-row="usage:订阅额度:ext:sample:models" aria-expanded="true"/);
  assert.match(open, /&lt;Example&gt;/);
  assert.match(open, /hs-badge hs-warn/);
  assert.match(open, /1\.7x/);
  slots[0].status.sections[0].rows.unshift({ label: "Claude" });
  const closed = hs.render(slots, { openId: "usage", expandedFolds: { [key]: false } });
  assert.match(closed, /data-hs-fold-row="usage:订阅额度:ext:sample:models" aria-expanded="false"/);
  assert.doesNotMatch(closed, /1\.7x/);
});

test("in-card fold renders inside the provider card without nesting buttons inside role=button", () => {
  const key = "usage:订阅额度:ext:sample:models";
  const slots = [{ id: "usage", state: "ok", status: { sections: [{
    title: "订阅额度",
    rows: [{
      label: "Team Plan",
      key: "ext:sample",
      icon: "provider",
      icon_url: "/api/ext/sample/icon?v=abc123",
      value: "19:14",
      tone: "muted",
      badges: [
        { text: "Enterprise Team Plan", tone: "" },
        { text: "可用", tone: "ok" },
      ],
      action: { name: "set_header_focus", args: { focus: "ext:sample" }, label: "点击在顶栏固定显示 Team Plan" },
      meters: [
        { label: "当期额度 (月额 $1500)", value: "剩 99% ($2.43 / $483.87)", percent: 99.5, tone: "ok", sub: "9d4h 后（01-01 00:00）" },
        { label: "5H", value: "剩 97%", percent: 97, tone: "ok", sub: "4h43m 后（12-23 00:00）" },
      ],
      fold: {
        label: "模型负载",
        key: "ext:sample:models",
        expanded: false,
        folded_rows: [
          { label: "Model Pro", value: "1.7x", badges: [{ text: "中负载", tone: "warn" }] },
        ],
      },
    }],
  }] } }];

  const collapsed = hs.render(slots, {
    openId: "usage",
    icons: { provider: '<svg data-ico="provider"></svg>' },
  });
  // Icon URL renders inside .hs-row-ico as .src-logo; fallback icon not used when icon_url is valid
  assert.match(collapsed, /<span class="hs-row-ico"[^>]*><img class="src-logo" src="\/api\/ext\/sample\/icon\?v=abc123" alt=""><\/span>/);
  // Card has .has-fold, and the clickable action region is .hs-row-main (sibling of .hs-card-fold, no nested button in role="button")
  assert.match(collapsed, /class="hs-row is-action has-fold"/);
  assert.match(collapsed, /<div class="hs-row-main is-action" role="button" tabindex="0"[^>]*data-hs-action="set_header_focus"/);
  assert.match(collapsed, /<div class="hs-card-fold" data-hs-key="usage:订阅额度:ext:sample:models">/);
  assert.match(collapsed, /class="hs-fold-row hs-card-fold-btn" data-hs-fold-row="usage:订阅额度:ext:sample:models" aria-expanded="false"/);
  assert.doesNotMatch(collapsed, /hs-card-fold[^>]*>.*hs-healthy-dot/);
  assert.doesNotMatch(collapsed, /Model Pro/);
  // Wide meter gets is-wide + is-wide-desktop and splits parenthesized amount into .hs-val-detail; compact meter stays plain
  assert.match(collapsed, /class="hs-item hs-ok is-wide is-wide-desktop"[^>]*>.*当期额度/);
  assert.match(collapsed, /class="hs-val">剩 99% <span class="hs-val-detail">\(\$2\.43 \/ \$483\.87\)<\/span><\/span>/);
  assert.match(collapsed, /class="hs-item hs-ok"[^>]*>.*>5H</);
  // Long badge has title attribute for truncated labels; short status badge stays clean
  assert.match(collapsed, /class="hs-badge" title="Enterprise Team Plan">Enterprise Team Plan<\/span>/);
  assert.match(collapsed, /class="hs-badge hs-ok">可用<\/span>/);

  // Expanded in-card fold reveals children inside .hs-card-fold
  const expanded = hs.render(slots, {
    openId: "usage",
    expandedFolds: { [key]: true },
  });
  assert.match(expanded, /aria-expanded="true"/);
  assert.match(expanded, /Model Pro/);
  assert.match(expanded, />收起</);
});

test("long reset subtext (such as native cache age) gets is-long-sub while short reset stays compact", () => {
  const html = hs.render([{
    id: "usage",
    state: "ok",
    status: {
      sections: [{
        title: "订阅额度",
        rows: [{
          label: "Gemini",
          icon: "agy",
          meters: [
            { label: "5H", value: "剩 97%", percent: 97, tone: "ok", sub: "4h43m 后（12-23 00:00）" },
            { label: "Partner 7D", value: "剩 73%", percent: 73, tone: "ok", sub: "6d19h 后（12-29 15:08） · 缓存 12h 前" },
          ],
        }],
      }],
    },
  }], { openId: "usage" });
  assert.match(html, /class="hs-item hs-ok"[^>]*><span class="hs-lab">5H<\/span>/);
  assert.match(html, /class="hs-item hs-ok is-long-sub"[^>]*><span class="hs-lab">Partner 7D<\/span>/);
});

test("row icon_url rejects unsafe URLs and falls back to built-in icon", () => {
  const html = hs.render([{
    id: "usage",
    state: "ok",
    status: {
      sections: [{
        title: "订阅额度",
        rows: [
          { label: "BadScheme", icon: "provider", icon_url: "javascript:alert(1)" },
          { label: "BadHost", icon: "provider", icon_url: "https://evil.example/a.svg" },
          { label: "NoURL", icon: "provider" },
        ],
      }],
    },
  }], { openId: "usage", icons: { provider: '<svg data-ico="provider"></svg>' } });
  assert.doesNotMatch(html, /javascript:/);
  assert.doesNotMatch(html, /evil\.example/);
  assert.equal((html.match(/data-ico="provider"/g) || []).length, 3);
});

test("compactCandidates drops cache, today, account count, and brand before 5H/7D windows", () => {
  assert.deepEqual(
    [...hs.compactCandidates("Claude 3/3 · 5H 90% · 7D 92% · 今日 3.12B · 缓存 97.7%")],
    [
      "Claude 3/3 · 5H 90% · 7D 92% · 今日 3.12B · 缓存 97.7%",
      "Claude 3/3 · 5H 90% · 7D 92% · 今日 3.12B",
      "Claude 3/3 · 5H 90% · 7D 92%",
      "Claude · 5H 90% · 7D 92%",
      "5H 90% · 7D 92%",
    ],
  );
  assert.deepEqual(
    [...hs.compactCandidates("Claude 3/3 · 5H 90% · 7D 92% · Today 3.12B · Cache 97.7%")],
    [
      "Claude 3/3 · 5H 90% · 7D 92% · Today 3.12B · Cache 97.7%",
      "Claude 3/3 · 5H 90% · 7D 92% · Today 3.12B",
      "Claude 3/3 · 5H 90% · 7D 92%",
      "Claude · 5H 90% · 7D 92%",
      "5H 90% · 7D 92%",
    ],
  );
  assert.deepEqual(
    [...hs.compactCandidates("Team Quota 剩 99% ($2.43 / $483.87)")],
    ["Team Quota 剩 99% ($2.43 / $483.87)"],
  );
});
