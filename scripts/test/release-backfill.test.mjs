import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";

import { git, initRepo, makeCommit, makeTempRoot, tag } from "./release-publish-harness.mjs";

const scripts = fileURLToPath(new URL("../", import.meta.url));
const released = "v2026.1212.1";
const current = "v2026.1212.3";
const install = "Install the desktop apps.";
const marker = "<!-- duomu-release:ci-install-only -->";

const cleanRevision = {
  zh: [{ kind: "fix", title: "保存筛选条件", description: "搜索会保留筛选条件。" }],
  en: [{ kind: "fix", title: "Save search filters", description: "Search keeps the filters you selected." }],
};

function fixture(t, {
  review = "approve", revision, edited = false, pendingRelease = true, legacy = false, empty = false,
} = {}) {
  const temp = makeTempRoot(t, "duomu-notes-");
  const repo = path.join(temp, "checkout");
  const scriptsDir = path.join(repo, "scripts");
  const bin = path.join(temp, "bin");
  fs.mkdirSync(scriptsDir, { recursive: true });
  fs.mkdirSync(bin);
  for (const name of ["release-backfill.mjs", "release-copy.mjs", "release-notes.mjs", "release-notes.sh"]) {
    fs.copyFileSync(path.join(scripts, name), path.join(scriptsDir, name));
  }

  initRepo(repo);
  makeCommit(repo, "chore: add release tools");
  tag(repo, released);
  makeCommit(repo, empty ? "chore: update release tools" : "fix(web): retain desktop search filters");
  tag(repo, "v2026.1212.2"); // exists in Git but was never published
  makeCommit(repo, empty ? "chore: update tests" : "fix(web): restore saved desktop search");
  tag(repo, current);
  const bare = path.join(temp, "origin.git");
  initRepo(bare);
  git(["remote", "add", "origin", bare], repo);
  git(["push", "origin", "HEAD:main", "--tags"], repo);

  const legacyNotes = spawnSync("sh", [path.join(scriptsDir, "release-notes.sh")], {
    encoding: "utf8", env: { ...process.env, COLLIE_RELEASE_INSTALL_NOTES_ONLY: "1" },
  }).stdout.slice(marker.length).trim();
  const pending = {
    tag_name: current, id: 2, author: { login: legacy ? "maintainer" : "github-actions[bot]" },
    body: legacy ? legacyNotes : marker + "\n\n" + install,
  };
  const bodyLog = path.join(temp, "edited");
  const hookLog = path.join(temp, "hook");
  const promptLog = path.join(temp, "review-prompt");
  function stub(name, code) {
    fs.writeFileSync(path.join(bin, name), "#!/usr/bin/env node\n" + code, { mode: 0o755 });
  }
  stub("gh", `
    const fs = require("node:fs");
    const args = process.argv.slice(2);
    if (args.includes("--paginate")) {
      console.log(JSON.stringify([[{tag_name: ${JSON.stringify(released)}, id: 1}, ...${JSON.stringify(pendingRelease ? [pending] : [])}]]));
    } else if (args[0] === "api") {
      console.log(JSON.stringify(${JSON.stringify(edited ? { ...pending, body: "Written by a maintainer" } : pending)}));
    } else if (args[0] === "release" && args[1] === "edit" && args[2] === ${JSON.stringify(current)}) {
      fs.writeFileSync(${JSON.stringify(bodyLog)}, fs.readFileSync(0, "utf8"));
    } else {
      process.exit(2);
    }
  `);
  stub("claude", `
    const fs = require("node:fs");
    const args = process.argv.slice(2);
    if (args[0] === "auth" && args[1] === "status") {
      const loggedIn = process.env.TEST_CLAUDE_LOGGED_IN === "true";
      console.log(JSON.stringify({loggedIn}));
      process.exit(loggedIn ? 0 : 1);
    }
    const schema = JSON.parse(args[args.indexOf("--json-schema") + 1]);
    const input = fs.readFileSync(0, "utf8");
    if (schema.properties.approved) {
      fs.writeFileSync(${JSON.stringify(promptLog)}, input);
      const countLog = ${JSON.stringify(promptLog)} + ".count";
      const count = fs.existsSync(countLog) ? Number(fs.readFileSync(countLog, "utf8")) + 1 : 1;
      fs.writeFileSync(countLog, String(count));
      const mode = process.env.TEST_CLAUDE_REVIEW_MODE || ${JSON.stringify(review)};
      if (mode === "unavailable") {
        console.error("review service unavailable");
        process.exit(7);
      }
      if (mode === "bad-flag") {
        console.error("error: unknown option --restricted");
        process.exit(1);
      }
      if (mode === "rate-429") {
        console.error("API Error: Request rejected (429)");
        process.exit(1);
      }
      if (mode === "invalid") {
        console.log(JSON.stringify({structured_output: {issues: ["wrong platform"]}}));
        return;
      }
      if (mode === "refuse-timeout-watch") {
        console.log(JSON.stringify({structured_output: {
          approved: false,
          issues: ["the probe logs show gateway timeout and 503 service unavailable, not a product change"],
        }}));
        return;
      }
      const approved = mode === "approve" || (mode === "revise" && count === 2);
      console.log(JSON.stringify({structured_output: {approved, issues: approved ? [] : ["wrong platform"]}}));
    } else if (fs.existsSync(${JSON.stringify(promptLog)}) && ${revision !== undefined}) {
      let next = ${JSON.stringify(revision)};
      if (Array.isArray(next)) {
        const revLog = ${JSON.stringify(promptLog)} + ".rev";
        const i = fs.existsSync(revLog) ? Number(fs.readFileSync(revLog, "utf8")) : 0;
        fs.writeFileSync(revLog, String(i + 1));
        next = next[Math.min(i, next.length - 1)];
      }
      console.log(JSON.stringify({structured_output: next}));
    } else {
      const zh = [{kind: "fix", title: "保留筛选条件", description: "恢复已保存的桌面搜索。"}];
      const en = [{kind: "fix", title: "Retain search filters", description: "Restore saved desktop searches."}];
      console.log(JSON.stringify({structured_output: {zh, en}}));
    }
  `);
  stub("collie", `
    const fs = require("node:fs");
    const args = process.argv.slice(2);
    if (args[0] !== "say" || args[1] !== "--client-id" || args[3] !== "-" ||
      !(args[2] === "release-notes:TaoSama/duomu:2" || args[2]?.startsWith("release-notes-auth:"))) process.exit(1);
    fs.appendFileSync(${JSON.stringify(hookLog)}, fs.readFileSync(0, "utf8") + "\\n");
    console.log('{"ok":true,"entry":"e1"}');
  `);
  function run(loggedIn = true, ...args) {
    return spawnSync(process.execPath, ["scripts/release-backfill.mjs", "--state-dir", temp, ...args], {
      cwd: repo, encoding: "utf8", env: {
        ...process.env, PATH: bin + path.delimiter + process.env.PATH,
        TEST_CLAUDE_LOGGED_IN: String(loggedIn),
        COLLIE_RELEASE_CLAUDE_BIN: path.join(bin, "claude"),
        COLLIE_RELEASE_NOTES_REPORTER: path.join(bin, "collie"),
      },
    });
  }
  return { run, bodyLog, hookLog, promptLog, legacyNotes, stateFile: path.join(temp, "rejected.json") };
}

test("backfill reviews the actual published range and edits with bilingual notes", t => {
  const fx = fixture(t);
  const result = fx.run();
  assert.equal(result.status, 0, result.stderr);
  const prompt = fs.readFileSync(fx.promptLog, "utf8");
  assert.match(prompt, /retain desktop search filters/);
  assert.match(prompt, /restore saved desktop search/);
  assert.match(prompt, /仅在证据表明存在严重事实错误时拒绝/);
  assert.match(prompt, /效果描述偏强、遗漏改动.*都应通过/);
  const body = fs.readFileSync(fx.bodyLog, "utf8");
  assert.match(body, /duomu-release:zh/);
  assert.match(body, /duomu-release:en/);
  assert.ok(body.endsWith(install));
  assert.equal(fs.existsSync(fx.hookLog), false);
});

test("exhausted semantic review publishes the latest revised bilingual draft", t => {
  const finalRevision = {
    zh: [{ kind: "fix", title: "恢复桌面搜索", description: "重新打开已保存的搜索。" }],
    en: [{ kind: "fix", title: "Restore desktop searches", description: "Reopen saved searches." }],
  };
  const fx = fixture(t, { review: "refuse", revision: [cleanRevision, finalRevision] });
  const result = fx.run();
  assert.equal(result.status, 0, result.stderr);
  assert.match(result.stderr, /publishing last valid release notes.*wrong platform/);
  assert.equal(fs.readFileSync(fx.promptLog + ".count", "utf8"), "3");
  assert.equal(fs.readFileSync(fx.promptLog + ".rev", "utf8"), "2");
  const body = fs.readFileSync(fx.bodyLog, "utf8");
  assert.match(body, /恢复桌面搜索/);
  assert.match(body, /Restore desktop searches/);
  assert.doesNotMatch(body, /Retain search filters/);
  assert.ok(body.endsWith(install));
  assert.equal(fs.existsSync(fx.stateFile), false);
  assert.equal(fs.existsSync(fx.hookLog), false);
});

test("backfill preserves notes edited by a maintainer during review", t => {
  const fx = fixture(t, { edited: true });
  const result = fx.run();
  assert.equal(result.status, 0, result.stderr);
  assert.equal(fs.existsSync(fx.bodyLog), false);
});


test("missing Claude auth fails with no releases and reports once per outage", t => {
  const fx = fixture(t, { pendingRelease: false });
  for (let i = 0; i < 2; i++) {
    const result = fx.run(false);
    assert.equal(result.status, 1, result.stderr);
    assert.match(result.stderr, /Claude authentication is unavailable/);
  }
  assert.equal(fx.run().status, 0);
  assert.equal(fx.run(false).status, 1);
  const reports = fs.readFileSync(fx.hookLog, "utf8").trimEnd().split("\n");
  assert.equal(reports.length, 2);
  assert.ok(reports.every(report => report.includes("发布说明补写失败") && report.includes("认证不可用")));
  assert.equal(fs.existsSync(fx.bodyLog), false);
});

test("an explicit install-only published release is backfilled and retains its installation notes", t => {
  const fx = fixture(t, { legacy: true });
  assert.equal(fx.run().status, 0);
  assert.equal(fs.existsSync(fx.bodyLog), false);
  const result = fx.run(true, "--release", current);
  assert.equal(result.status, 0, result.stderr);
  const body = fs.readFileSync(fx.bodyLog, "utf8");
  assert.match(body, /duomu-release:zh/);
  assert.match(body, /duomu-release:en/);
  assert.ok(body.endsWith(fx.legacyNotes));
});


test("backfill rewrites once after reviewer feedback and reviews the replacement", t => {
  const fx = fixture(t, { review: "revise" });
  const result = fx.run();
  assert.equal(result.status, 0, result.stderr);
  assert.equal(fs.readFileSync(fx.promptLog + ".count", "utf8"), "2");
  assert.match(fs.readFileSync(fx.bodyLog, "utf8"), /duomu-release:en/);
  assert.equal(fs.existsSync(fx.hookLog), false);
});

test("backfill posts a bilingual release entry for a range without user-facing commits", t => {
  const fx = fixture(t, { empty: true });
  const result = fx.run();
  assert.equal(result.status, 0, result.stderr);
  const body = fs.readFileSync(fx.bodyLog, "utf8");
  assert.match(body, /duomu-release:zh.*没有单独列出的变更/s);
  assert.match(body, /duomu-release:en.*no individual changes listed/s);
  assert.ok(body.endsWith(install));
  assert.equal(fs.existsSync(fx.promptLog), false);
});

for (const { name, revision, error } of [
  {
    name: "empty revisions", revision: { zh: [], en: [] },
    error: /修订后至少保留一条有证据的双语说明/,
  },
  {
    name: "revisions missing one language", revision: { zh: [] },
    error: /修订结果只能包含 zh 和 en/,
  },
  {
    name: "revisions with an unexpected field",
    revision: { zh: [], en: [], error: "generation failed" },
    error: /修订结果只能包含 zh 和 en/,
  },
]) {
  test(`backfill preserves the last valid draft after ${name}`, t => {
    const fx = fixture(t, { review: "refuse", revision: [cleanRevision, revision] });
    const result = fx.run();
    assert.equal(result.status, 0, result.stderr);
    assert.match(result.stderr, error);
    assert.match(fs.readFileSync(fx.bodyLog, "utf8"), /Save search filters/);
    assert.equal(fs.existsSync(fx.hookLog), false);
    assert.equal(fs.existsSync(fx.stateFile), false);
  });
}

test("backfill reports an invalid semantic review response", t => {
  const fx = fixture(t, { review: "invalid" });
  const result = fx.run();
  assert.equal(result.status, 1, result.stderr);
  assert.match(result.stderr, /invalid semantic review response/);
  assert.equal(fs.existsSync(fx.bodyLog), false);
  assert.match(fs.readFileSync(fx.hookLog, "utf8"), /发布说明补写失败/);
});

// "worker" is a forbidden internal term, so this revision fails the local scan.
const forbiddenRevision = {
  zh: [{ kind: "fix", title: "保留筛选条件", description: "恢复已保存的桌面搜索。" }],
  en: [{ kind: "fix", title: "Retain search filters", description: "The worker retries searches automatically." }],
};

test("a transient review service failure stays retriable and succeeds on the next poll", t => {
  const fx = fixture(t);
  process.env.TEST_CLAUDE_REVIEW_MODE = "unavailable";
  const failed = fx.run();
  delete process.env.TEST_CLAUDE_REVIEW_MODE;
  assert.equal(failed.status, 1, failed.stderr);
  assert.match(failed.stderr, /review service unavailable/);
  assert.equal(fs.existsSync(fx.bodyLog), false);
  assert.equal(fs.existsSync(fx.hookLog), false);
  assert.equal(fs.existsSync(fx.stateFile), false);

  const recovered = fx.run();
  assert.equal(recovered.status, 0, recovered.stderr);
  assert.match(fs.readFileSync(fx.bodyLog, "utf8"), /duomu-release:en/);
});

// A non-zero CLI exit carrying the parenthesized rate-limit diagnostic used by
// the real CLI ("API Error: Request rejected (429)") is transient: the first
// poll must not blacklist the release, and the next poll recovers.
test("a parenthesized CLI 429 stays retriable and recovers on the next poll", t => {
  const fx = fixture(t);
  process.env.TEST_CLAUDE_REVIEW_MODE = "rate-429";
  const failed = fx.run();
  delete process.env.TEST_CLAUDE_REVIEW_MODE;
  assert.equal(failed.status, 1, failed.stderr);
  assert.match(failed.stderr, /API Error: Request rejected \(429\)/);
  assert.equal(fs.existsSync(fx.bodyLog), false);
  assert.equal(fs.existsSync(fx.hookLog), false);
  assert.equal(fs.existsSync(fx.stateFile), false, "rate limit must not be blacklisted");

  const recovered = fx.run();
  assert.equal(recovered.status, 0, recovered.stderr);
  assert.match(fs.readFileSync(fx.bodyLog, "utf8"), /duomu-release:en/);
});

test("a revision failing the local copy scan is fed back and self-heals in a later round", t => {
  const fx = fixture(t, { review: "revise", revision: [forbiddenRevision, cleanRevision] });
  const result = fx.run();
  assert.equal(result.status, 0, result.stderr);
  assert.match(result.stdout, /revising .* after semantic review/);
  // Only two real semantic reviews ran: round two reused the scan diagnostic.
  assert.equal(fs.readFileSync(fx.promptLog + ".count", "utf8"), "2");
  const body = fs.readFileSync(fx.bodyLog, "utf8");
  assert.match(body, /duomu-release:zh/);
  assert.doesNotMatch(body, /worker retries/);
  assert.equal(fs.existsSync(fx.hookLog), false);
});

test("exhausted copy-scan revisions publish the last draft that passed the scan", t => {
  const fx = fixture(t, { review: "refuse", revision: forbiddenRevision });
  const result = fx.run();
  assert.equal(result.status, 0, result.stderr);
  assert.match(result.stderr, /publishing last valid release notes.*内部术语/);
  const body = fs.readFileSync(fx.bodyLog, "utf8");
  assert.match(body, /Retain search filters/);
  assert.doesNotMatch(body, /worker retries/);
  assert.equal(fs.existsSync(fx.hookLog), false);
  assert.equal(fs.existsSync(fx.stateFile), false);
});

// A permanent CLI error (bad flag, unsupported option) is deterministic: it
// must be hard-rejected and persisted, not re-run on every timer tick.
test("a permanent CLI error hard-rejects instead of retrying forever", t => {
  const fx = fixture(t, { review: "bad-flag" });
  const result = fx.run();
  assert.equal(result.status, 1, result.stderr);
  assert.match(result.stderr, /unknown option --restricted/);
  const state = JSON.parse(fs.readFileSync(fx.stateFile, "utf8"));
  assert.equal(state[2], true, "permanent CLI failure must be blacklisted");
  assert.match(fs.readFileSync(fx.hookLog, "utf8"), /发布说明补写失败/);

  // The next poll skips the blacklisted release without re-invoking the CLI;
  // the permanent mark exits cleanly and emits no duplicate report.
  const before = fs.readFileSync(fx.promptLog + ".count", "utf8");
  const reportsBefore = fs.readFileSync(fx.hookLog, "utf8").trimEnd().split("\n").length;
  const second = fx.run();
  assert.equal(second.status, 0);
  assert.equal(fs.readFileSync(fx.promptLog + ".count", "utf8"), before);
  const reportsAfter = fs.readFileSync(fx.hookLog, "utf8").trimEnd().split("\n").length;
  assert.equal(reportsAfter, reportsBefore);
});

test("review feedback mentioning transport errors does not trigger a retry", t => {
  const fx = fixture(t, { review: "refuse-timeout-watch" });
  const result = fx.run();
  assert.equal(result.status, 0, result.stderr);
  assert.match(result.stderr, /publishing last valid release notes.*gateway timeout/);
  assert.match(fs.readFileSync(fx.bodyLog, "utf8"), /Retain search filters/);
  assert.equal(fs.existsSync(fx.stateFile), false);
});
