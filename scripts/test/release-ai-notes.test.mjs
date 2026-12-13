import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";

import { buildNotes, requestOpenAI } from "../release-ai-notes.mjs";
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

test("missing or rejected model output falls back to bilingual Git facts", async () => {
  let calls = 0;
  const body = await buildNotes({
    entries, warn: () => {},
    compareURL: "https://github.com/example/fixture/compare/v2026.1212.1...v2026.1212.3",
    complete: async () => { calls++; throw new Error("OpenAI HTTP 401"); },
  });
  assert.equal(calls, 1);
  assert.match(body, /此版本包含 1 项.*This release includes 1 feature or fix commit topic/s);
  assert.match(body, /View all changes.*example\/fixture\/compare/);
  assert.doesNotMatch(body, /retain search filters/);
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
