// web/app-machine-metrics.js: node concurrency quota & resource guard status rendering.
import assert from "node:assert/strict";
import fs from "node:fs";
import test from "node:test";
import vm from "node:vm";

const i18nSource = fs.readFileSync(new URL("../../web/i18n.js", import.meta.url), "utf8");
const i18nSettings = fs.readFileSync(new URL("../../web/i18n-settings.js", import.meta.url), "utf8");
const metricsSource = fs.readFileSync(new URL("../../web/app-machine-metrics.js", import.meta.url), "utf8");

function loadMachineModule(lang = "zh") {
  let exportsObj;
  const ctx = {
    window: {
      duomuMachineDisk: { mount: () => ({ attach() {}, detach() {} }) },
    },
    document: { documentElement: { lang, dataset: {} }, querySelectorAll: () => [] },
    navigator: { language: lang },
    localStorage: { getItem: () => lang, setItem() {} },
    duomuApp: {
      register(genFn) {
        const shared = {
          api: async () => ({}),
          esc: (v) => String(v ?? ""),
          ico: () => "",
          narrow: () => false,
          when: () => "刚刚",
          fullTime: () => "",
          copy: () => {},
          toast: () => {},
          INSTALL: "",
          openLauncher: () => {},
          $: () => null,
          state: {
            agents: [
              { machine: "", status: "working" },
              { machine: "", status: "idle" },
              { machine: "node-warn", status: "working" },
              { machine: "node-warn", status: "idle" },
            ],
          },
          isLocalRouter: () => false,
          RANK: { working: 1, blocked: 0, idle: 2 },
          AGENT_KINDS: [["claude", "Claude"], ["codex", "Codex"], ["agy", "Antigravity"]],
          isOld: () => false,
          verTag: (v) => v || "",
          tilde: (p) => p || "",
          updateRow: () => "",
          machineOrder: (list) => list,
          machineUpdateBtn: () => "",
          versionBar: () => "",
          fleetUpBar: () => "",
          cardTitle: () => "",
          drawFleetUp: () => {},
          view: "devices",
        };
        const gen = genFn(shared);
        exportsObj = gen.next().value;
        gen.next();
      },
    },
    duomuMachines: {
      order: (list) => list,
    },
  };
  ctx.globalThis = ctx;
  ctx.window.localStorage = ctx.localStorage;
  vm.runInNewContext(i18nSource + "\n" + i18nSettings, ctx);
  ctx.DuomuI18n.setLang(lang);
  vm.runInNewContext(metricsSource, ctx);
  return exportsObj;
}

test("machine cards render worker quota and warning/critical guard status in zh", () => {
  const mod = loadMachineModule("zh");
  const resp = {
    latest: "v2026.1208.1",
    hub: {
      name: "hub-box", os: "linux/amd64", version: "v2026.1208.1", cores: 32,
      workers_running: 5, workers_limit: 64, guard: "ok",
    },
    devices: [
      {
        kind: "machine", id: "node-warn", name: "warn-box", os: "linux/amd64", online: true,
        cores: 32, workers_running: 12, workers_limit: 64,
        guard: "warning", guard_reason: "可用内存 8.0 GiB / 64.0 GiB (12.5%)",
      },
      {
        kind: "machine", id: "node-crit", name: "crit-box", os: "linux/amd64", online: true,
        cores: 16, workers_running: 10, workers_limit: 10, workers_limit_custom: true,
        guard: "critical", guard_reason: "1m 负载 55.00 / 16 核",
      },
    ],
  };

  const list = mod.machineList(resp);
  assert.equal(list.length, 3);

  // Expand details on all cards to verify detail rows too.
  mod.mcOpen.add("");
  mod.mcOpen.add("node-warn");
  mod.mcOpen.add("node-crit");
  const html = mod.machineCards(resp);

  assert.match(html, /2 个 Agent，1 个在工作/);
  assert.match(html, /class="mc-quota">运行中 5\/64</);
  assert.match(html, /class="mc-quota">运行中 12\/64</);
  assert.match(html, /class="mc-quota">运行中 10\/10</);
  assert.match(html, /tag attn[^>]*>资源预警</);
  assert.match(html, /tag bad[^>]*>已熔断</);
  assert.match(html, /并发上限/);
  assert.match(html, /运行中 12\/64（默认按 2× CPU 核心数）/);
  assert.doesNotMatch(html, /默认按 CPU 核心数/);
  assert.match(html, /运行中 10\/10（已自定义上限）/);
  assert.match(html, /资源防护/);
  assert.match(html, /1m 负载 55\.00 \/ 16 核/);
});

test("machine cards render English quota and guard labels when lang=en", () => {
  const mod = loadMachineModule("en");
  const resp = {
    latest: "v2026.1208.1",
    hub: {
      name: "hub-box", os: "linux/amd64", version: "v2026.1208.1", cores: 8,
      workers_running: 3, workers_limit: 16, guard: "warning", guard_reason: "low mem",
    },
    devices: [],
  };
  mod.mcOpen.add("");
  const html = mod.machineCards(resp);
  assert.match(html, /2 agents, 1 active/);
  assert.match(html, /class="mc-quota">Running 3\/16</);
  assert.match(html, /Resource warning/);
  assert.match(html, />Workers</);
  assert.match(html, />Guard</);
  assert.match(html, /Running 3\/16 \(default: 2× CPU cores\)/);
});
