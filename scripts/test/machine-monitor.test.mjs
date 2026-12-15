import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import test from "node:test";
import vm from "node:vm";
import { fileURLToPath } from "node:url";

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../..");
const chartsSrc = fs.readFileSync(path.join(root, "web/machine-monitor-charts.js"), "utf8");
const bbSrc = fs.readFileSync(path.join(root, "web/machine-monitor-blackbox.js"), "utf8");
const monitorSrc = fs.readFileSync(path.join(root, "web/machine-monitor.js"), "utf8");

function loadMonitor(extra = {}) {
  const ctx = {
    URLSearchParams,
    AbortController,
    Date,
    Math,
    Number,
    String,
    Array,
    Map,
    Set,
    setInterval: () => 1,
    clearInterval: () => {},
    document: {
      visibilityState: "visible",
      activeElement: null,
      addEventListener() {},
      removeEventListener() {},
    },
    window: {
      addEventListener() {},
      removeEventListener() {},
    },
    ...extra,
  };
  ctx.globalThis = ctx;
  vm.runInNewContext(chartsSrc, ctx);
  vm.runInNewContext(bbSrc, ctx);
  vm.runInNewContext(monitorSrc, ctx);
  return ctx.duomuMachineMonitor;
}

test("extractGaps preserves backend 40m gaps and offline tails across 7d and 30d", () => {
  const mod = loadMonitor();
  const now = 1703000000;
  const from30d = now - 30 * 86400;
  const gapStart = now - 5 * 86400;
  const gapEnd = gapStart + 40 * 60;
  const deadAt = now - 600; // offline 10m (< 2h step on 30d)
  const pts = [
    { t: gapStart - 7200, cpu: 20, mem_used: 10e9, mem_total: 64e9 },
    { t: deadAt, cpu: 96, mem_used: 62e9, mem_total: 64e9 },
  ];
  const apiGaps = [
    { from: gapStart, to: gapEnd, kind: "historical" },
    { from: deadAt, to: now, kind: "offline" },
  ];
  const gaps = mod.extractGaps(pts, from30d, now, 7200, false, apiGaps);
  assert.equal(gaps.length, 2);
  assert.equal(gaps[0].kind, "historical");
  assert.equal(gaps[0].start, gapStart);
  assert.equal(gaps[0].end, gapEnd);
  assert.equal(gaps[1].kind, "offline");
  assert.equal(gaps[1].start, deadAt);
  assert.equal(gaps[1].end, now);

  const histFrac = (gapStart + 1200 - from30d) / (now - from30d);
  const hHist = mod.resolveHoverAt(pts, gaps, from30d, now, histFrac);
  assert.equal(hHist.gap, true);
  assert.equal(hHist.gapInfo.kind, "historical");

  const offFrac = ((now - 300) - from30d) / (now - from30d);
  const hOff = mod.resolveHoverAt(pts, gaps, from30d, now, offFrac);
  assert.equal(hOff.gap, true);
  assert.equal(hOff.gapInfo.kind, "offline");
});

test("clusterSnapshots keeps spaced desktop dots separate and merges tight long-window/mobile dots", () => {
  const mod = loadMonitor();
  const now = 1703000000;
  const snaps = [
    { t: now - 1010, mem_used: 856, mem_total: 1000 },
    { t: now - 690,  mem_used: 894, mem_total: 1000 },
    { t: now - 20,   mem_used: 861, mem_total: 1000 },
  ];
  const x1h = (t) => 42 + ((t - (now - 3600)) / 3600) * 388;
  assert.equal(mod.clusterSnapshots(snaps, x1h, false).length, 3);

  const mob1h = mod.clusterSnapshots(snaps, x1h, true);
  assert.equal(mob1h.length, 2);
  assert.equal(mob1h[0].items.length, 2);
  assert.equal(mob1h[0].peakSnap.t, now - 690);

  const x24h = (t) => 42 + ((t - (now - 86400)) / 86400) * 388;
  const desk24h = mod.clusterSnapshots(snaps, x24h, false);
  assert.equal(desk24h.length, 1);
  assert.equal(desk24h[0].items.length, 3);
  assert.equal(desk24h[0].peakSnap.t, now - 690);
});

test("guardCritPct uses backend effective threshold directly without local recomputation", () => {
  const mod = loadMonitor();
  assert.equal(mod.guardCritPct({ guard_mem_crit_pct: 79.9, blackbox_mem_pct: 85 }), 79.9);
  assert.equal(mod.guardCritPct({ guard_mem_crit_pct: 92.0, blackbox_mem_pct: 85 }), 92);
  assert.equal(mod.guardCritPct({}), 92);
  assert.equal(mod.fmtDurationShort(3600), "1h");
  assert.equal(mod.fmtDurationShort(7 * 86400), "7d");
  assert.equal(mod.fmtDurationShort(30 * 86400), "30d");
});

test("offline 26h empty 24h offers anchor=last pre-death playback and stops looping when anchored", async () => {
  const mod = loadMonitor();
  const now = 1703000000;
  const deadAt = now - 26 * 3600;
  let renderedHTML = "";
  const anchorBtns = [];
  const fakePanel = {
    set innerHTML(v) { renderedHTML = v; anchorBtns.length = 0; },
    get innerHTML() { return renderedHTML; },
    contains: () => false,
    querySelector: () => null,
    querySelectorAll: (sel) => {
      if (sel === "[data-mon-anchor]" && renderedHTML.includes('data-mon-anchor="last"')) {
        const b = { dataset: { monAnchor: "last" }, onclick: null };
        anchorBtns.push(b);
        return [b];
      }
      return [];
    },
  };
  const calls = [];
  const monitor = mod.mount({
    api: async (url) => {
      calls.push(url);
      if (url.includes("anchor=last")) {
        return {
          machine: "node-a", online: false, range: "24h", step: 240,
          from: deadAt - 86400, to: deadAt, anchored: true, last_sample_at: deadAt,
          system: { cores: 8 },
          points: [{ t: deadAt, cpu: 91, mem_used: 7.5e9, mem_total: 8e9 }],
          gaps: [],
          blackbox: [{ t: deadAt, mem_used: 7.5e9, mem_total: 8e9, procs: [{ pid: 1, name: "agy", rss: 4e9 }] }],
          watermarks: { blackbox_mem_pct: 85, guard_mem_crit_pct: 79.9, guard_load_warn_per_core: 1.5, guard_load_crit_per_core: 3.0 },
          retention: { raw_seconds: 3600, one_min_seconds: 7 * 86400, ten_min_seconds: 30 * 86400 },
        };
      }
      return {
        machine: "node-a", online: false, range: "24h", step: 240,
        from: now - 86400, to: now, anchored: false, last_sample_at: deadAt,
        system: { cores: 8 }, points: [], gaps: [], blackbox: [],
        latest_blackbox: { t: deadAt, mem_used: 7.5e9, mem_total: 8e9, procs: [] },
        watermarks: { blackbox_mem_pct: 85, guard_mem_crit_pct: 79.9, guard_load_warn_per_core: 1.5, guard_load_crit_per_core: 3.0 },
        retention: { raw_seconds: 3600, one_min_seconds: 7 * 86400, ten_min_seconds: 30 * 86400 },
      };
    },
    esc: (s) => String(s ?? "").replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;"),
    ico: () => "<svg></svg>",
    narrow: () => false,
    bytesText: (n) => `${n} B`,
    rateText: (n) => `${n} B/s`,
    pctText: (v) => v == null ? "—" : `${v.toFixed(1)}%`,
  });

  monitor.attach(fakePanel, { id: "node-a", name: "node-a", online: false });
  await new Promise((r) => setImmediate(r));
  assert.match(calls[0], /range=24h/);
  assert.ok(!renderedHTML.includes("Infinity") && !renderedHTML.includes("NaN"));
  assert.match(renderedHTML, /data-mon-anchor="last"/);
  assert.equal(anchorBtns.length, 1);

  // Clicking anchor=last requests anchored pre-death 24h playback and renders curve + 79.9% guard watermark!
  anchorBtns[0].onclick();
  await new Promise((r) => setImmediate(r));
  assert.match(calls[1], /range=24h&anchor=last/);
  assert.match(renderedHTML, /约 79\.9% 护栏熔断参考/);
  assert.ok(!renderedHTML.includes('data-mon-anchor="last"'), "anchored view must not loop jump button");
  monitor.detach();
});

test("30d hover 7200s before a 40m gap returns real sampled point and narrow gap exposes independent marker", () => {
  const mod = loadMonitor();
  const gapStart = 1727998800;
  const gapEnd = 1728001200; // 40m outage
  const to = gapEnd + 86400;
  const from = to - 30 * 86400; // 30d
  const sampledBefore = { t: gapStart - 7200, cpu: 31.5, mem_used: 4e9, mem_total: 8e9 };
  const sampledAfter = { t: gapEnd + 600, cpu: 44.0, mem_used: 4.5e9, mem_total: 8e9 };
  const strayInside = { t: 1728000000, cpu: 99.0, mem_used: 7e9, mem_total: 8e9 };
  const gaps = mod.extractGaps([], from, to, 7200, true, [{ from: gapStart, to: gapEnd, kind: "historical" }]);

  // Hovering 7200s before the 40m gap MUST return the real sampled point, NOT snap to gap!
  const fracBefore = (sampledBefore.t - from) / (to - from);
  const hBefore = mod.resolveHoverAt([sampledBefore, strayInside, sampledAfter], gaps, from, to, fracBefore);
  assert.equal(hBefore.gap, false);
  assert.equal(hBefore.point.t, sampledBefore.t);
  assert.equal(hBefore.point.cpu, 31.5);

  // Hovering strictly inside the real 40m gap reports gap.
  const fracInside = ((gapStart + gapEnd) / 2 - from) / (to - from);
  const hInside = mod.resolveHoverAt([sampledBefore, strayInside, sampledAfter], gaps, from, to, fracInside);
  assert.equal(hInside.gap, true);
  assert.equal(hInside.gapInfo.start, gapStart);
});

test("8 GiB memory footer uses backend guard_mem_crit_avail_bytes in both zh and en without stale <max(8%,2G)", async () => {
  const i18nSrc = fs.readFileSync(path.join(root, "web/i18n-settings.js"), "utf8");
  const chartsSrc = fs.readFileSync(path.join(root, "web/machine-monitor-charts.js"), "utf8");
  const bbSrc = fs.readFileSync(path.join(root, "web/machine-monitor-blackbox.js"), "utf8");
  const monSrc = fs.readFileSync(path.join(root, "web/machine-monitor.js"), "utf8");

  for (const lang of ["zh", "en"]) {
    const ctx = {
      globalThis: null,
      DuomuI18n: null,
      document: { visibilityState: "visible", activeElement: null, addEventListener() {}, removeEventListener() {} },
      window: { addEventListener() {}, removeEventListener() {} },
      AbortController,
      URLSearchParams,
      setInterval: () => 1,
      clearInterval: () => {},
    };
    ctx.globalThis = ctx;
    vm.createContext(ctx);
    // Load real i18n-settings.js dictionary via minimal register shim
    const dict = {};
    ctx.DuomuI18n = {
      isEn: () => lang === "en",
      add(m) { Object.assign(dict, m); },
      t(key, params = {}) {
        const entry = dict[key];
        if (!entry) return key;
        const raw = lang === "en" ? entry[1] : entry[0];
        return raw.replace(/\{(\w+)\}/g, (_, k) => (params[k] == null ? "" : String(params[k])));
      },
    };
    vm.runInContext(i18nSrc, ctx);
    vm.runInContext(chartsSrc, ctx);
    vm.runInContext(bbSrc, ctx);
    vm.runInContext(monSrc, ctx);

    const bytesText = (n) => `${(n / 1024 ** 3).toFixed(2)} GB`;
    const cfgs = ctx.duomuMachineMonitorCharts.buildChartConfigs({
      system: { cores: 4 },
      points: [{ t: 1728000000, cpu: 20, mem_used: 4 * 1024 ** 3, mem_total: 8 * 1024 ** 3 }],
      blackbox: [],
      watermarks: {
        blackbox_mem_pct: 85,
        guard_mem_crit_pct: 79.9,
        guard_mem_crit_avail_bytes: 1728053248, // 1648 MiB -> 1.61 GB
        guard_psi_crit: 15,
        guard_confirm_samples: 2,
      },
    }, "1h", { esc: (s) => s, bytesText, rateText: (n) => `${n}`, pctText: (v) => `${v}%` });

    const memCfg = cfgs.find((c) => c.id === "mem");
    assert.ok(memCfg.refs.some((r) => r.label.includes("79.9%")), `${lang}: ref must show 79.9%`);
    assert.ok(memCfg.footLeft.includes("1.61 GB"), `${lang}: footer must use backend avail 1.61 GB, got: ${memCfg.footLeft}`);
    assert.ok(!memCfg.footLeft.includes("max(8%,2G)"), `${lang}: footer must not contain stale <max(8%,2G), got: ${memCfg.footLeft}`);
  }
});

test("layoutGapMarkers prevents hit-target overlap between adjacent 30d historical and offline gaps on desktop and mobile", () => {
  const ctx = {
    URLSearchParams, AbortController, Date, Math, Number, String, Array, Map, Set,
    setInterval: () => 1, clearInterval: () => {},
    document: { visibilityState: "visible", activeElement: null, addEventListener() {}, removeEventListener() {} },
    window: { addEventListener() {}, removeEventListener() {} },
  };
  ctx.globalThis = ctx;
  vm.runInNewContext(chartsSrc, ctx);
  const C = ctx.duomuMachineMonitorCharts;

  // Match demo 30d geometry: historical 40m gap 18h ago + offline tail 3.17h ago + high-mem blackbox cluster near right edge.
  const candidates = [
    { gi: 0, g: { kind: "historical" }, mx: 420.48, leftPct: (420.48 / 440) * 100, gLabel: "hist" },
    { gi: 1, g: { kind: "offline" }, mx: 428.0, leftPct: (428.0 / 440) * 100, gLabel: "offline" },
  ];
  const overlaps = (a, b) => !(a.x2 <= b.x1 || a.x1 >= b.x2 || a.y2 <= b.y1 || a.y1 >= b.y2);

  for (const isNarrow of [false, true]) {
    const svgH = isNarrow ? 126 : 148;
    const bbHalf = isNarrow ? 22 : 14;
    const bbY = isNarrow ? 10.3 : 12.1;
    const bbObs = [{ leftPct: 97.25, yPx: bbY, halfW: bbHalf, halfH: bbHalf }];

    for (const obstacles of [[], bbObs]) {
      const placed = C.layoutGapMarkers(candidates, obstacles, isNarrow);
      assert.equal(placed.length, 2);
      assert.ok(!overlaps(placed[0].box, placed[1].box),
        `narrow=${isNarrow} obs=${obstacles.length}: gap buttons overlap ${JSON.stringify(placed[0].box)} vs ${JSON.stringify(placed[1].box)}`);
      for (const m of placed) {
        assert.ok(m.box.y1 >= 0 && m.box.y2 <= svgH,
          `narrow=${isNarrow}: marker out of vertical chart bounds [0,${svgH}]: ${JSON.stringify(m.box)}`);
        assert.match(m.leftCss, /^clamp\(/, "left CSS must stay clamped inside chart bounds");
      }
      if (obstacles.length) {
        const minEstW = isNarrow ? 260 : 280;
        const ox = Math.max(bbHalf, Math.min(minEstW - bbHalf, (bbObs[0].leftPct / 100) * minEstW));
        const obBox = { x1: ox - bbHalf, x2: ox + bbHalf, y1: bbY - bbHalf, y2: bbY + bbHalf };
        for (const m of placed) {
          assert.ok(!overlaps(m.box, obBox),
            `narrow=${isNarrow}: gap marker overlaps blackbox marker ${JSON.stringify(m.box)} vs ${JSON.stringify(obBox)}`);
        }
      }
    }
  }
});
