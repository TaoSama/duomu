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

function fixture(t, {
  review = "approve", revision, edited = false, pendingRelease = true, legacy = false,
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
  makeCommit(repo, "fix(web): retain desktop search filters");
  tag(repo, "v2026.1212.2"); // exists in Git but was never published
  makeCommit(repo, "fix(web): restore saved desktop search");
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
  const body = fs.readFileSync(fx.bodyLog, "utf8");
  assert.match(body, /duomu-release:zh/);
  assert.match(body, /duomu-release:en/);
  assert.ok(body.endsWith(install));
  assert.equal(fs.existsSync(fx.hookLog), false);
});

test("semantic refusal keeps install notes and reports once", t => {
  const fx = fixture(t, { review: "refuse" });
  const failed = fx.run();
  assert.equal(failed.status, 1, failed.stderr);
  assert.match(failed.stderr, /wrong platform/);
  assert.equal(fs.readFileSync(fx.promptLog + ".count", "utf8"), "3");
  assert.equal(fs.existsSync(fx.bodyLog), false);
  assert.equal(fx.run().status, 0);
  const reports = fs.readFileSync(fx.hookLog, "utf8").trimEnd().split("\n");
  assert.equal(reports.length, 1);
  assert.match(reports[0], /发布说明补写失败.*v2026\.1212\.3.*语义审核未通过/);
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

test("backfill keeps installation notes after a revision removes all bilingual items", t => {
  const fx = fixture(t, { review: "refuse", revision: { zh: [], en: [] } });
  const result = fx.run();
  assert.equal(result.status, 0, result.stderr);
  assert.match(result.stdout, /revising .* after semantic review/);
  assert.equal(fs.readFileSync(fx.promptLog + ".count", "utf8"), "1");
  assert.equal(fs.readFileSync(fx.bodyLog, "utf8"), install);
  assert.equal(fs.existsSync(fx.hookLog), false);
});

for (const { name, review, revision, error } of [
  {
    name: "a revision missing one language", review: "refuse", revision: { zh: [] },
    error: /必须包含 zh 与 en 数组/,
  },
  {
    name: "a revision with an unexpected field", review: "refuse",
    revision: { zh: [], en: [], error: "generation failed" }, error: /invalid release notes revision/,
  },
  {
    name: "an invalid review followed by a potentially empty revision", review: "invalid",
    revision: { zh: [], en: [] }, error: /invalid semantic review response/,
  },
]) {
  test(`backfill reports ${name} and leaves the release untouched`, t => {
    const fx = fixture(t, { review, revision });
    const result = fx.run();
    assert.equal(result.status, 1, result.stderr);
    assert.match(result.stderr, error);
    assert.equal(fs.existsSync(fx.bodyLog), false);
    assert.match(fs.readFileSync(fx.hookLog, "utf8"), /发布说明补写失败/);
  });
}

const cleanRevision = {
  zh: [{ kind: "fix", title: "保留筛选条件", description: "恢复已保存的桌面搜索。" }],
  en: [{ kind: "fix", title: "Retain search filters", description: "Restore saved desktop searches." }],
};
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

test("exhausted copy-scan revisions are reported as a deterministic content refusal", t => {
  const fx = fixture(t, { review: "refuse", revision: forbiddenRevision });
  const result = fx.run();
  assert.equal(result.status, 1, result.stderr);
  assert.match(result.stderr, /release copy scan refused/);
  assert.equal(fs.existsSync(fx.bodyLog), false);
  const report = fs.readFileSync(fx.hookLog, "utf8");
  assert.match(report, /文案校验未通过/);
  const state = JSON.parse(fs.readFileSync(fx.stateFile, "utf8"));
  assert.equal(state[2], true);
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

// A semantic refusal is deterministic even when its issue text quotes
// transport words: it must be persisted and never retried every timer tick.
test("a semantic refusal quoting gateway timeouts stays a hard rejection", t => {
  const fx = fixture(t, { review: "refuse-timeout-watch" });
  const result = fx.run();
  assert.equal(result.status, 1, result.stderr);
  assert.match(result.stderr, /semantic review refused/);
  assert.match(result.stderr, /gateway timeout/);
  const state = JSON.parse(fs.readFileSync(fx.stateFile, "utf8"));
  assert.equal(state[2], true, "deterministic refusal must be blacklisted");
  assert.match(fs.readFileSync(fx.hookLog, "utf8"), /语义审核未通过/);

  // The next poll skips the persisted release instead of re-running reviews;
  // the permanent mark exits cleanly and does not emit a duplicate report.
  const before = fs.readFileSync(fx.promptLog + ".count", "utf8");
  const reportsBefore = fs.readFileSync(fx.hookLog, "utf8").trimEnd().split("\n").length;
  const second = fx.run();
  assert.equal(second.status, 0);
  assert.equal(fs.readFileSync(fx.promptLog + ".count", "utf8"), before);
  const reportsAfter = fs.readFileSync(fx.hookLog, "utf8").trimEnd().split("\n").length;
  assert.equal(reportsAfter, reportsBefore);
});
