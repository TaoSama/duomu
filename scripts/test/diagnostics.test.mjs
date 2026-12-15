import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const ctx = { window: { duomuIcons: { svg: (name) => name } } };
vm.runInNewContext(readFileSync(new URL("../../web/diagnostics.js", import.meta.url), "utf8"), ctx);
const { render, copyReport } = ctx.window.duomuDiagnostics;

test("diagnostic statuses outside the allowed set render with the skip class", () => {
  const checks = [
    { id: "disk", state: 'ok" data-injected="true', value: "47%" },
    { id: "proxy", state: "constructor", value: "未知" },
    { id: "memory", state: "warn", value: "超时" },
  ];
  const html = render({ name: "fixture", online: true }, {
    report: { at: "2026-11-29T00:00:00Z", ms: 18000, checks }, open: new Set(),
  }, { esc: String, bytesText: String, updateCmd: "" });
  assert.doesNotMatch(html, /data-injected|dg-status constructor/);
  assert.match(html, /dg-value skip">47%/);
  assert.match(html, /dg-value skip">未知/);
  assert.match(html, /dg-value warn">超时/);
});

test("diagnostics version check labels the shell program Duomu in rows, warnings, and copied reports", () => {
  const checks = [
    { id: "heartbeat", state: "ok", value: "38 ms", evidence: [["方式", "Duomu 隧道往返"]] },
    { id: "proxy", state: "ok", value: "端口可达", sub: "Duomu 进程的代理环境", evidence: [["来源", "HTTPS_PROXY"]] },
    { id: "version", state: "warn", value: "可更新", evidence: [["当前版本", "v2026.1208.16"], ["最新发布", "v2026.1208.17"]] },
  ];
  const report = { at: "2026-12-08T08:00:00Z", ms: 1200, checks };
  const html = render({ name: "hub", online: true }, { report, open: new Set(["heartbeat", "proxy"]) }, { esc: String, bytesText: String, updateCmd: "" });
  assert.match(html, /<span class="dg-title">Duomu<\/span>/);
  assert.match(html, /<h3>Duomu：可更新<\/h3>/);
  assert.match(html, /Duomu 隧道往返/);
  assert.match(html, /Duomu 进程的代理环境/);
  assert.doesNotMatch(html, /<span class="dg-title">Collie<\/span>|<h3>Collie：|Collie 隧道往返|Collie 进程的代理环境/);
  const copied = copyReport("hub", report);
  assert.match(copied, /Duomu：可更新/);
  assert.match(copied, /Duomu · 可更新/);
  assert.match(copied, /Duomu 隧道往返/);
  assert.doesNotMatch(copied, /Collie：|Collie ·|Collie 隧道往返|Collie 进程的代理环境/);
});

test("legacy saved reports and old-node frames normalize old shell copy in render and copyReport without touching unrelated fields", () => {
  const legacyChecks = [
    { id: "heartbeat", state: "ok", value: "38 ms", evidence: [["方式", "Collie 隧道往返"], ["最近一次", "2026-12-08T08:00:00Z"]] },
    { id: "proxy", state: "ok", value: "直连", sub: "Collie 进程的代理环境", evidence: [["来源", "HTTPS_PROXY"]] },
    { id: "claude", state: "ok", value: "2.1.0", evidence: [["路径", "/opt/Collie/bin/claude"]] },
  ];
  const report = { at: "2026-12-08T08:00:00Z", ms: 1200, checks: legacyChecks };

  const html = render({ name: "mac", online: true }, { report, open: new Set(["heartbeat", "proxy", "claude"]) }, { esc: String, bytesText: String, updateCmd: "" });
  assert.match(html, /Duomu 隧道往返/);
  assert.match(html, /Duomu 进程的代理环境/);
  assert.match(html, /\/opt\/Collie\/bin\/claude/);
  assert.doesNotMatch(html, /Collie 隧道往返|Collie 进程的代理环境/);

  const liveHtml = render({ name: "mac", online: true }, { run: true, partial: legacyChecks, open: new Set(["heartbeat", "proxy"]) }, { esc: String, bytesText: String, updateCmd: "" });
  assert.match(liveHtml, /Duomu 隧道往返/);
  assert.match(liveHtml, /Duomu 进程的代理环境/);
  assert.doesNotMatch(liveHtml, /Collie 隧道往返|Collie 进程的代理环境/);

  const copied = copyReport("mac", report);
  assert.match(copied, /方式 · Duomu 隧道往返/);
  assert.match(copied, /\/opt\/Collie\/bin\/claude/);
  assert.doesNotMatch(copied, /Collie 隧道往返|Collie 进程的代理环境/);
});
