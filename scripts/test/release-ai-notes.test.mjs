import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";

import { buildNotes, requestOpenAI } from "../release-ai-notes.mjs";
import { TransientCopyError } from "../release-copy.mjs";
import { git, initRepo, makeCommit, makeTempRoot, tag } from "./release-publish-harness.mjs";

const entries = [{ type: "fix", description: "retain search filters" }];
const draft = {
  zh: [{ kind: "fix", title: "保留筛选条件", description: "搜索时保留已选筛选条件。" }],
  en: [{ kind: "fix", title: "Search filters", description: "Search retains the selected filters." }],
};
const revised = {
  zh: [{ kind: "fix", title: "恢复筛选条件", description: "重新打开搜索时恢复筛选条件。" }],
  en: [{ kind: "fix", title: "Restore search filters", description: "Reopening search restores selected filters." }],
};
const forbiddenDraft = {
  ...draft,
  en: [{ ...draft.en[0], description: "The worker retains the selected filters." }],
};

test("two locally rejected drafts are regenerated before the third draft is reviewed and published", async () => {
  const responses = [forbiddenDraft, { ...draft, en: [] }, draft];
  const calls = [];
  const body = await buildNotes({
    entries,
    async complete(prompt, type) {
      calls.push({ prompt, type });
      if (type === "release_review") return { approved: true, issues: [] };
      return responses.shift();
    },
  });
  assert.deepEqual(calls.map(call => call.type), ["release_copy", "release_copy", "release_copy", "release_review"]);
  assert.match(calls[1].prompt, /包含禁止的内部信息（内部术语）/);
  assert.match(calls[2].prompt, /zh\/en 条目数不一致/);
  assert.match(body, /保留筛选条件.*Search filters/s);
});

test("three locally rejected drafts fall back to bilingual Git facts without semantic review", async () => {
  const calls = [];
  const warnings = [];
  const body = await buildNotes({
    entries, warn: message => warnings.push(message),
    async complete(_prompt, type) {
      calls.push(type);
      return forbiddenDraft;
    },
  });
  assert.deepEqual(calls, ["release_copy", "release_copy", "release_copy"]);
  assert.equal(warnings.length, 1);
  assert.match(body, /此版本包含 1 项.*This release includes 1 feature or fix commit topic/s);
  assert.doesNotMatch(body, /worker|Search filters/);
});

test("notes revise serious factual errors and publish the latest usable draft after two revisions", async () => {
  let revisions = 0;
  const body = await buildNotes({
    entries, evidence: '{"version":"v2026.1213.1"}', warn: () => {},
    async complete(prompt, type) {
      if (type === "release_copy") return draft;
      if (type === "release_review") {
        assert.match(prompt, /轻微夸大、漏写改动.*都应通过/);
        return { approved: false, issues: ["wrong version"] };
      }
      assert.match(prompt, /wrong version/);
      revisions++;
      return revisions === 1 ? revised : null;
    },
  });
  assert.equal(revisions, 2);
  assert.match(body, /恢复筛选条件.*Restore search filters/s);
});

test("invalid review output and invalid revision JSON never prevent publishing a usable initial draft", async () => {
  const body = await buildNotes({
    entries, warn: () => {},
    async complete(_prompt, type) {
      if (type === "release_copy") return draft;
      if (type === "release_review") return { issues: [] };
      throw new Error("OpenAI returned invalid release copy JSON");
    },
  });
  assert.match(body, /保留筛选条件.*Search filters/s);
});

test("missing or rejected model output falls back to the public commit titles", async () => {
  let calls = 0;
  const body = await buildNotes({
    entries: [...entries, { type: "fix", description: "restart the worker" }], warn: () => {},
    compareURL: "https://github.com/example/fixture/compare/v2026.1212.1...v2026.1212.3",
    complete: async () => { calls++; throw new Error("OpenAI HTTP 401"); },
  });
  assert.equal(calls, 1);
  assert.match(body, /此版本包含 2 项.*\n- retain search filters\n.*This release includes 2 .*\n- retain search filters\n/s);
  assert.match(body, /View all changes.*example\/fixture\/compare/);
  assert.doesNotMatch(body, /worker/);
});

const manyEntries = Array.from({ length: 61 }, (_, i) => ({ type: "fix", description: `improve screen number ${i}.` }));
const asked = prompt => manyEntries.filter(entry => prompt.includes(`] ${entry.description}`)).map(entry => entry.description);
const copyOf = titles => ({
  zh: titles.map(title => ({ kind: "fix", title: `中文 ${title}`, description: "已改进。" })),
  en: titles.map(title => ({ kind: "fix", title: `Better ${title}`, description: "It is improved." })),
});

test("a big release is written in short parts at the same time and keeps every change in order", async () => {
  const sizes = [];
  let running = 0;
  let most = 0;
  const body = await buildNotes({
    entries: manyEntries,
    async complete(prompt, type) {
      if (type === "release_review") return { approved: true, issues: [] };
      const titles = asked(prompt);
      sizes.push(titles.length);
      most = Math.max(most, ++running);
      await new Promise(resolve => setImmediate(resolve));
      running--;
      return copyOf(titles);
    },
  });
  assert.ok(Math.max(...sizes) <= 12, `one request had to describe ${Math.max(...sizes)} changes`);
  assert.equal(most, sizes.length);
  assert.deepEqual([...body.matchAll(/Better improve screen number (\d+)\./g)].map(match => Number(match[1])),
    manyEntries.map((_, i) => i));
});

test("a part that keeps failing lists its titles beside the copy of the others", async () => {
  const warnings = [];
  const body = await buildNotes({
    entries: manyEntries, warn: message => warnings.push(message),
    async complete(prompt, type) {
      if (type === "release_review") return { approved: true, issues: [] };
      const titles = asked(prompt);
      if (titles.includes("improve screen number 0.")) throw new TransientCopyError("OpenAI request timed out");
      return copyOf(titles);
    },
  });
  const [zh, en] = body.split("<!-- duomu-release:en -->");
  for (const [part, copy] of [[zh, "中文"], [en, "Better"]]) {
    assert.match(part, /\n- improve screen number 0\.\n/);
    assert.match(part, new RegExp(`${copy} improve screen number 60\\.`));
  }
  assert.ok(body.endsWith("\n<!-- duomu-release:end -->"));
  assert.doesNotMatch(body, /此版本包含/);
  assert.match(warnings[0], /12 of 61 changes/);
});

test("the release build neither waits for the notes nor fails with them", t => {
  const workflow = fs.readFileSync(new URL("../../.github/workflows/publish-release.yml", import.meta.url), "utf8");
  const step = name => {
    const text = workflow.slice(workflow.indexOf(`- name: ${name}\n`)).split(/\n(?=      (?:- |# )|  \S)/)[0];
    return { text, script: text.split("run: |\n")[1]?.replace(/^ {10}/gm, "") ?? "" };
  };
  const start = step("Start bilingual release notes");
  const order = ["Start bilingual release notes", "Build candidate", "Publish release", "Complete the release notes"];
  const places = order.map(name => workflow.indexOf(`- name: ${name}\n`));
  assert.deepEqual(places, places.toSorted((a, b) => a - b));
  assert.ok(places[0] > 0);
  assert.match(step("Complete the release notes").text, /continue-on-error: true/);

  for (const [label, node, expected] of [
    ["slow", "sleep 5; echo late", /ci-install-only/],
    ["failed", "echo partial; exit 1", /ci-install-only/],
    ["ready", "echo real notes", /^real notes$/],
  ]) {
    const temp = fs.mkdtempSync(path.join(os.tmpdir(), "duomu-notes-step-"));
    t.after(() => fs.rmSync(temp, { recursive: true, force: true }));
    fs.writeFileSync(path.join(temp, "node"), `#!/bin/sh\n${node}\n`, { mode: 0o755 });
    const began = Date.now();
    const result = spawnSync("bash", ["-c", start.script], {
      cwd: fileURLToPath(new URL("../../", import.meta.url)), encoding: "utf8",
      env: { ...process.env, PATH: temp + path.delimiter + process.env.PATH, RUNNER_TEMP: temp, VERSION: "v2026.1212.3" },
    });
    assert.equal(result.status, 0, result.stderr);
    assert.ok(Date.now() - began < 3000, `${label} notes held the build`);
    if (label !== "slow") spawnSync("sleep", ["1"]);
    assert.match(fs.readFileSync(path.join(temp, "duomu-release-notes.md"), "utf8").trim(), expected, label);
  }
});

for (const [name, failure] of [
  ["429", () => new Response(null, { status: 429 })],
  ["503", () => new Response(null, { status: 503 })],
  ["timeout", () => { throw new DOMException("Timeout", "TimeoutError"); }],
  ["structured 429", () => Response.json({ is_error: true, error: "API Error: Request rejected (429)" })],
]) {
  test(`the Responses client retries ${name} and parses the bilingual JSON`, async () => {
    let attempts = 0;
    const result = await requestOpenAI("prompt", "release_copy", {}, {
      apiKey: "test-key", pause: async () => {},
      async fetcher(url, options) {
        assert.equal(url, "https://api.openai.com/v1/responses");
        assert.equal(options.headers.Authorization, "Bearer test-key");
        const request = JSON.parse(options.body);
        assert.equal(request.model, "gpt-6-luna");
        assert.equal(request.store, false);
        attempts++;
        if (attempts === 1) return failure();
        return Response.json({ output: [
          { type: "reasoning" }, { type: "message", content: [{ type: "output_text", text: JSON.stringify(draft) }] },
        ] });
      },
    });
    assert.deepEqual(result, draft);
    assert.equal(attempts, 2);
  });
}

test("CI notes and historical backfill use the last actually published ancestor", t => {
  const repo = makeTempRoot(t, "duomu-ai-notes-");
  const bin = path.join(repo, "bin");
  fs.mkdirSync(bin);
  fs.mkdirSync(path.join(repo, "scripts"));
  fs.copyFileSync(new URL("../release-notes.sh", import.meta.url), path.join(repo, "scripts", "release-notes.sh"));
  initRepo(repo);
  makeCommit(repo, "chore: start");
  tag(repo, "v2026.1212.1");
  makeCommit(repo, "feat: first feature");
  tag(repo, "v2026.1212.2");
  makeCommit(repo, "fix: sample filters");
  const current = "v2026.1212.3";
  tag(repo, current);
  const head = git(["rev-parse", "HEAD"], repo).trim();
  const install = spawnSync("sh", ["scripts/release-notes.sh", "--install-only"], { cwd: repo, encoding: "utf8" }).stdout.trim();
  const record = path.join(repo, "release.json");
  fs.writeFileSync(record, JSON.stringify({ id: 42, draft: false, prerelease: false, tag_name: current, body: install }));
  fs.writeFileSync(path.join(bin, "gh"), `#!/usr/bin/env node
    const fs = require("node:fs");
    const record = ${JSON.stringify(record)};
    const args = process.argv.slice(2);
    const item = JSON.parse(fs.readFileSync(record));
    if (args.includes("--paginate")) console.log("v2026.1212.1\\nv2026.1212.3");
    else if (args[0] === "api") console.log(JSON.stringify(item));
    else if (args[0] === "release" && args[1] === "edit") {
      fs.writeFileSync(record, JSON.stringify({ ...item, body: fs.readFileSync(0, "utf8") }));
    } else process.exit(1);
  `, { mode: 0o755 });
  const stub = `data:text/javascript,${encodeURIComponent(`
    let attempts = 0;
    globalThis.fetch = async (_url, options) => {
      const type = JSON.parse(options.body).text.format.name;
      const output = type === "release_review" ? JSON.stringify({ approved: true, issues: [] }) :
        ++attempts === 1 ? "invalid JSON" :
        JSON.stringify(attempts === 2 ? ${JSON.stringify(forbiddenDraft)} : ${JSON.stringify(draft)});
      return Response.json({ output: [{ type: "message", content: [{ type: "output_text", text: output }] }] });
    };
  `)}`;
  const run = (args, withModel = false) => spawnSync(process.execPath, [
    ...(withModel ? ["--import", stub] : []),
    fileURLToPath(new URL("../release-ai-notes.mjs", import.meta.url)), "--version", current, ...args,
  ], { cwd: repo, encoding: "utf8", env: {
    ...process.env, COLLIE_RELEASE_REPO: "example/fixture", DUOMU_RELEASE_OPENAI_API_KEY: withModel ? "test-key" : "",
    PATH: bin + path.delimiter + process.env.PATH,
  } });
  const generated = run(["--revision", head]);
  assert.equal(generated.status, 0, generated.stderr);
  assert.match(generated.stdout, /This release includes 2 feature or fix commit topics/);
  assert.match(generated.stdout, /v2026\.1212\.1\.\.\.v2026\.1212\.3/);
  assert.ok(generated.stdout.trim().endsWith(install));
  const backfilled = run(["--backfill"]);
  assert.equal(backfilled.status, 0, backfilled.stderr);
  assert.equal(JSON.parse(fs.readFileSync(record)).body, generated.stdout.trim());
  const unchanged = run(["--backfill"]);
  assert.equal(unchanged.status, 0, unchanged.stderr);
  assert.equal(unchanged.stdout, "");

  // Releases made before the titles were listed carry only the number of changes.
  const item = JSON.parse(fs.readFileSync(record));
  const countOnly = item.body.replace(/\n## [^\n]+(?:\n- [^\n]+)+/g, "");
  assert.notEqual(countOnly, item.body);
  fs.writeFileSync(record, JSON.stringify({ ...item, body: countOnly }));

  const upgraded = run(["--backfill"], true);
  assert.equal(upgraded.status, 0, upgraded.stderr);
  assert.match(upgraded.stdout, /Updated release notes/);
  const body = JSON.parse(fs.readFileSync(record)).body;
  assert.match(body, /保留筛选条件.*Search filters/s);
  assert.ok(body.endsWith(`<!-- duomu-release:end -->\n\n${install}`));
  const repeated = run(["--backfill"]);
  assert.equal(repeated.status, 0, repeated.stderr);
  assert.equal(repeated.stdout, "");
  assert.equal(JSON.parse(fs.readFileSync(record)).body, body);
});
