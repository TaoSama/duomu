import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { spawnSync } from "node:child_process";

import {
  COPY_SCHEMA,
  buildReleasePrompt,
  claudeArgs,
  isTransientCopyError,
  main,
  parseClaudeOutput,
  renderBilingualMarkdown,
  TransientCopyError,
  validateCopy,
} from "../release-copy.mjs";
import {
  git,
  initRepo,
  makeCommit,
  makeTempRoot,
  setupReleasePublish,
  tag,
  writeFakeClaude,
} from "./release-publish-harness.mjs";

function validCopy(overrides = {}) {
  const zh = [
    { kind: "feature", title: "新增深色模式", description: "现在可以在设置里切换深色外观。" },
    { kind: "fix", title: "修复通知重复", description: "修复部分设备通知重复弹出的问题。" },
  ];
  const en = [
    { kind: "feature", title: "Dark mode", description: "You can now switch to a dark appearance in settings." },
    { kind: "fix", title: "Duplicate notifications", description: "Fixed notifications appearing twice on some devices." },
  ];
  return { zh, en, ...overrides };
}

async function runMain(argv, options = {}) {
  let out = "";
  let err = "";
  const code = await main(argv, {
    stdout: { write: (s) => { out += s; } },
    stderr: { write: (s) => { err += s; } },
    claudeBin: options.claudeBin,
    env: options.env,
  });
  return { code, out, err };
}

test("schema contract requires aligned bilingual item arrays", () => {
  assert.equal(COPY_SCHEMA.type, "object");
  assert.deepEqual(COPY_SCHEMA.required, ["zh", "en"]);
  const item = COPY_SCHEMA.properties.zh.items;
  assert.deepEqual(item.properties.kind.enum, ["feature", "fix"]);
  assert.equal(item.properties.title.maxLength, 80);
  assert.equal(item.properties.description.maxLength, 240);
  assert.deepEqual(COPY_SCHEMA.properties.en.items, item);
  const args = claudeArgs();
  assert.deepEqual(args.slice(0, 6), [
    "-p", "--output-format", "json", "--no-session-persistence", "--restricted", "--json-schema",
  ]);
  assert.ok(JSON.parse(args[6]).required.includes("zh"));
});

test("buildReleasePrompt carries deduped entries and explicit rewriting rules", () => {
  const prompt = buildReleasePrompt([
    { type: "feat", description: "add widget" },
    { type: "fix", description: "correct retry" },
  ]);
  assert.match(prompt, /- \[feature\] add widget/);
  assert.match(prompt, /- \[fix\] correct retry/);
  assert.match(prompt, /禁止逐字照搬/);
  assert.match(prompt, /严禁出现.*SHA/s);
  assert.match(prompt, /router、worker、trigger、herdr、socket、pane、daemon/);
  assert.match(prompt, /一一对应/);
});

test("parseClaudeOutput accepts structured_output, result JSON string and top-level", () => {
  const copy = validCopy();
  assert.deepEqual(parseClaudeOutput(JSON.stringify({ structured_output: copy })), copy);
  assert.deepEqual(parseClaudeOutput(JSON.stringify({ result: JSON.stringify(copy) })), copy);
  assert.deepEqual(parseClaudeOutput(JSON.stringify({ result: copy })), copy);
  assert.deepEqual(parseClaudeOutput(JSON.stringify(copy)), copy);
  const fenced = `\`\`\`json\n${JSON.stringify({ result: JSON.stringify(copy) })}\n\`\`\``;
  assert.deepEqual(parseClaudeOutput(fenced), copy);
  assert.throws(() => parseClaudeOutput("not json"), /合法 JSON/);
  assert.throws(() => parseClaudeOutput(JSON.stringify({ is_error: true, error: "boom" })), /错误/);
  assert.throws(() => parseClaudeOutput(JSON.stringify({ type: "result" })), /structured_output/);
});

test("validateCopy accepts aligned copy and rejects every structural defect", () => {
  assert.doesNotThrow(() => validateCopy(validCopy()));
  assert.throws(() => validateCopy({ zh: validCopy().zh }), /zh 与 en/);
  assert.throws(() => validateCopy({ en: validCopy().en }), /zh 与 en/);
  assert.equal(renderBilingualMarkdown({ zh: [], en: [] }), "");
  assert.throws(() => validateCopy({ zh: validCopy().zh, en: validCopy().en.slice(1) }), /不一致/);
  const mismatch = validCopy();
  mismatch.en[0].kind = "fix";
  assert.throws(() => validateCopy(mismatch), /kind 不一致/);
  const emptyTitle = validCopy();
  emptyTitle.zh[0].title = "  ";
  assert.throws(() => validateCopy(emptyTitle), /title 不能为空/);
  const badKind = validCopy();
  badKind.zh[0].kind = "unknown";
  assert.throws(() => validateCopy(badKind), /kind/);
  const longTitle = validCopy();
  longTitle.zh[0].title = "x".repeat(81);
  assert.throws(() => validateCopy(longTitle), /title 超过/);
  const longDesc = validCopy();
  longDesc.en[0].description = "word ".repeat(60);
  assert.throws(() => validateCopy(longDesc), /description 超过/);
  const threeSentences = validCopy();
  threeSentences.zh[0].description = "第一句。第二句。第三句。";
  assert.throws(() => validateCopy(threeSentences), /两句话/);
});

test("validateCopy rejects SHA, real paths, branches and explicit machine references", () => {
  for (const mutate of [
    (c) => { c.zh[0].description = "提交 abc1234def 修复。"; },
    (c) => { c.en[0].description = "See scripts/release-copy.mjs."; },
    (c) => { c.en[0].description = "See internal/duomu/releases.go."; },
    (c) => { c.zh[0].description = "路径 /home/example/Workspaces/x 泄露。"; },
    (c) => { c.en[0].description = "From feat/new-widget branch."; },
    (c) => { c.zh[0].description = "在 buildbox 机器上验证。"; }, (c) => { c.en[0].description = "Reproduced on machine buildbox."; },
    (c) => { c.en[0].description = "Requests now retry from the server buildbox-7."; },
    (c) => { c.en[0].description = "Runs on the host buildbox-1 when paired."; },
    (c) => { c.en[0].description = "Runs on the server side-01 in the fleet."; },
    (c) => { c.en[0].description = "Runs on the host end.example when paired."; },
    (c) => { c.en[0].description = "Runs on the machine sidecar during startup."; },
    (c) => { c.en[0].description = "The router worker now uses a herdr socket."; },
    (c) => { c.zh[0].description = "调整工作进程和触发器。"; },
    (c) => { c.en[0].description = "Used op://TEST-VAULT/x."; },
  ]) {
    const copy = validCopy();
    mutate(copy);
    assert.throws(() => validateCopy(copy), /内部信息/, JSON.stringify(mutate.toString()));
  }
});

test("validateCopy accepts ordinary English phrases around server, host and machine", () => {
  for (const phrase of [
    "The fix works on the server side of the connection.",
    "Recovery starts from the host when the network returns.",
    "The queue drains from the machine after pairing completes.",
    "Errors surfaced on the host end are now retried.",
    "Calls from the server before startup were dropped.",
    "Processing happens on the server side.",
    "Runs on the machine side, by default.",
    "Runs on the server side; retry later.",
  ]) {
    const copy = validCopy();
    copy.en[0].description = phrase;
    assert.doesNotThrow(() => validateCopy(copy), phrase);
  }
});

test("validateCopy rejects hostname-shaped continuations after common words", () => {
  for (const phrase of [
    "Runs on the server side-01 in the fleet.",
    "Runs on the host end.example when paired.",
    "Runs on the machine sidecar during startup.",
    "Runs on the server when-2 after deploy.",
    "Runs on the host end_example node.",
  ]) {
    const copy = validCopy();
    copy.en[0].description = phrase;
    assert.throws(() => validateCopy(copy), /内部信息/, phrase);
  }
});

test("isTransientCopyError only matches transport and service-side failures", () => {
  for (const message of [
    "Claude CLI 超时或被终止（90000ms）",
    "Command timed out after 330000 milliseconds",
    "Claude CLI 执行失败（exit 7）: review service unavailable",
    "fetch failed",
    "HTTP 429 rate limited, retry later",
    "API Error: 503 service unavailable",
    "socket hang up",
  ]) {
    assert.equal(isTransientCopyError(new Error(message)), true, message);
  }
  // The real CLI renders rate limits and 5xx with a parenthesized status code
  // inside a longer diagnostic sentence; the boundary classifier must treat
  // those as retriable even though the code is not adjacent to the prefix.
  for (const stderr of [
    "API Error: Request rejected (429)",
    "API Error: Request failed (503)",
    "Claude CLI 执行失败（exit 1）: API Error: Request rejected (429)",
  ]) {
    assert.equal(isTransientCopyError({ status: 1, stderr }), true, stderr);
  }
  for (const message of [
    "semantic review refused v2026.1213.6: wrong platform",
    "release copy scan refused v2026.1213.6: 第 en[2] 条文案包含禁止的内部信息（机器名或主机名）",
    "第 zh[1] 条文案包含禁止的内部信息（内部术语），请改写后重试",
    "invalid semantic review response for v2026.1213.6",
  ]) {
    assert.equal(isTransientCopyError(new Error(message)), false, message);
  }
});

// The backfill decides retriability from the error class, not message text:
// a deterministic refusal mentioning transport words must stay hard-rejected.
test("TransientCopyError is the retriable boundary and plain refusals are not", () => {
  const refusal = new Error("semantic review refused v9: review text mentions gateway timeout and 503");
  assert.equal(refusal instanceof TransientCopyError, false);
  assert.equal(new TransientCopyError("gateway timeout") instanceof TransientCopyError, true);
  // The raw-text helper is only meant for child-process stderr classification.
  assert.equal(isTransientCopyError({ stderr: "release-copy: fetch failed" }), true);
  assert.equal(isTransientCopyError({ stderr: "release-copy: 第 zh[1] 条文案包含禁止的内部信息" }), false);
});

// execFileSync kills a timed-out child with a structured ETIMEDOUT code and an
// empty stderr; the structured code must classify it before any text match.
test("isTransientCopyError trusts structured codes and ignores empty stderr", () => {
  const timeout = { code: "ETIMEDOUT", signal: "SIGTERM", stderr: "", message: "spawnSync claude ETIMEDOUT" };
  assert.equal(isTransientCopyError(timeout), true);
  for (const code of ["ECONNRESET", "ECONNREFUSED", "ECONNABORTED", "ENETUNREACH", "ENOTFOUND", "EAI_AGAIN", "EPIPE"]) {
    assert.equal(isTransientCopyError({ code, stderr: "" }), true, code);
  }
  // A permanent CLI usage error carries no transient code and no transport text.
  const badFlag = {
    status: 1, stderr: "error: unknown option --restricted",
    message: "Claude CLI 执行失败（exit 1）: error: unknown option --restricted",
  };
  assert.equal(isTransientCopyError(badFlag), false);
  assert.equal(isTransientCopyError({ stderr: "", message: "Claude CLI 输出不是合法 JSON" }), false);
});

test("normal slash phrases pass and the explicit option bypasses only content scanning", () => {
  for (const [zh, en] of [
    ["支持 iPhone/iPad/Mac。", "Supports iPhone/iPad/Mac."],
    ["优化 2026/12/11 的通知。", "Optimize notifications on 2026/12/11."],
    ["支持 iOS/Android/Windows 三端。", "Supports iOS/Android/Windows."],
    ["macOS/Linux/Windows 均可运行。", "Runs on macOS/Linux/Windows."],
    ["步骤 1/2/3 已简化。", "Steps 1/2/3 are simpler."],
    ["简化 input/output/error 日志分类。", "Simplifies input/output/error log categories."],
  ]) {
    const copy = validCopy();
    copy.zh[0].description = zh;
    copy.en[0].description = en;
    assert.doesNotThrow(() => validateCopy(copy), `${zh} / ${en}`);
  }
  const copy = validCopy();
  copy.zh[0].description = "提交 abc1234def 修复。";
  assert.throws(() => validateCopy(copy), /内部信息/);
  assert.doesNotThrow(() => validateCopy(copy, { skipScan: true }));
  assert.throws(() => validateCopy({ zh: copy.zh }, { skipScan: true }), /zh 与 en/);
  const marked = validCopy();
  marked.zh[0].description = "伪造 <!-- duomu-release:end --> 标记。";
  assert.throws(() => validateCopy(marked), /分段标记/);
  assert.throws(() => validateCopy(marked, { skipScan: true }), /分段标记/);
});

test("renderBilingualMarkdown emits the exact marker contract and conditional sections", () => {
  const md = renderBilingualMarkdown(validCopy());
  const expected = [
    "<!-- duomu-release:zh -->",
    "## 新功能",
    "- **新增深色模式**：现在可以在设置里切换深色外观。",
    "## 修复",
    "- **修复通知重复**：修复部分设备通知重复弹出的问题。",
    "<!-- duomu-release:en -->",
    "## New features",
    "- **Dark mode**: You can now switch to a dark appearance in settings.",
    "## Fixes",
    "- **Duplicate notifications**: Fixed notifications appearing twice on some devices.",
    "<!-- duomu-release:end -->",
    "",
  ].join("\n");
  assert.equal(md, expected);

  const featuresOnly = renderBilingualMarkdown({
    zh: [{ kind: "feature", title: "仅功能", description: "只有功能。" }],
    en: [{ kind: "feature", title: "Feature only", description: "Only a feature." }],
  });
  assert.match(featuresOnly, /<!-- duomu-release:zh -->\n## 新功能/);
  assert.doesNotMatch(featuresOnly, /## 修复/);
  assert.match(featuresOnly, /<!-- duomu-release:en -->\n## New features/);
  assert.doesNotMatch(featuresOnly, /## Fixes/);
  assert.ok(featuresOnly.endsWith("<!-- duomu-release:end -->\n"));
});

test("CLI help and argument errors use parseArgs conventions", async () => {
  const help = await runMain(["--help"]);
  assert.equal(help.code, 0);
  assert.match(help.out, /--from/);
  assert.match(help.out, /DUOMU_RELEASE_CLAUDE_BIN/);
  assert.match(help.out, /DUOMU_RELEASE_COPY_SKIP_SCAN=1/);
  const shortHelp = await runMain(["-h"]);
  assert.equal(shortHelp.code, 0);
  const bad = await runMain(["--bogus"]);
  assert.equal(bad.code, 2);
  assert.match(bad.err, /参数错误/);
  const missing = await runMain(["--from", "v1"]);
  assert.equal(missing.code, 1);
  assert.match(missing.err, /--to/);
});

test("real git range: fake CLI receives prompt and schema args, bilingual markers are printed", async (t) => {
  const root = makeTempRoot(t, "collie-copy-git-");
  const repo = path.join(root, "repo");
  initRepo(repo);
  makeCommit(repo, "chore: init");
  tag(repo, "v2026.1210.1");
  makeCommit(repo, "feat(web): add widget");
  makeCommit(repo, "fix(server): correct retry");
  makeCommit(repo, "feat(app): add widget"); // duplicate topic
  tag(repo, "v2026.1210.2");

  const fake = path.join(root, "claude-fake");
  writeFakeClaude(fake, "echo");
  const stdinLog = path.join(root, "stdin.log");
  const argvLog = path.join(root, "argv.log");
  const result = await runMain(
    ["--repo", repo, "--from", "v2026.1210.1", "--to", "v2026.1210.2"],
    { claudeBin: fake, env: { ...process.env, FAKE_STDIN_LOG: stdinLog, FAKE_ARGV_LOG: argvLog } },
  );
  assert.equal(result.code, 0, result.err);
  assert.match(result.out, /<!-- duomu-release:zh -->/);
  assert.match(result.out, /<!-- duomu-release:en -->/);
  assert.match(result.out, /<!-- duomu-release:end -->/);
  assert.match(result.out, /- \*\*add widget\*\*：add widget。/);
  assert.equal((result.out.match(/add widget/g) || []).length >= 2, true);
  assert.match(result.out, /correct retry/);
  assert.doesNotMatch(result.out, /\(web\)|\(server\)/);

  const prompt = fs.readFileSync(stdinLog, "utf8");
  assert.match(prompt, /- \[feature\] add widget/);
  assert.match(prompt, /- \[fix\] correct retry/);
  assert.equal((prompt.match(/add widget/g) || []).length, 1, "cross-scope duplicate is deduped before the prompt");
  const argv = fs.readFileSync(argvLog, "utf8").split("\n");
  assert.ok(argv.includes("-p") && argv.includes("--restricted"));
  assert.ok(argv.includes("--output-format") && argv.includes("json"));
  assert.ok(argv.includes("--json-schema"));
  assert.ok(JSON.parse(argv[argv.indexOf("--json-schema") + 1]).required.includes("zh"));
});

test("empty git range prints nothing and never invokes the CLI", async (t) => {
  const root = makeTempRoot(t, "collie-copy-empty-");
  const repo = path.join(root, "repo");
  initRepo(repo);
  makeCommit(repo, "chore: first");
  tag(repo, "v2026.1210.1");
  makeCommit(repo, "docs: readme only");

  const called = path.join(root, "called.flag");
  const fake = path.join(root, "claude-marker");
  fs.writeFileSync(fake, `#!/bin/sh\ntouch ${JSON.stringify(called)}\necho '{}'\n`, { mode: 0o755 });
  const result = await runMain(["--repo", repo, "--from", "v2026.1210.1", "--to", "HEAD"], {
    claudeBin: fake,
  });
  assert.equal(result.code, 0, result.err);
  assert.equal(result.out, "");
  assert.equal(fs.existsSync(called), false, "Claude must not be called without entries");
});

for (const [mode, pattern] of [
  ["fail", /Claude CLI 执行失败/],
  ["bad-json", /合法 JSON/],
  ["missing-en", /zh 与 en/],
  ["unequal", /不一致/],
  ["kind-mismatch", /kind 不一致/],
  ["empty-field", /title 不能为空/],
  ["too-long", /title 超过/],
  ["sentences", /两句话/],
  ["sha", /内部信息/],
  ["path", /内部信息/],
  ["abs-path", /内部信息/],
  ["word", /内部信息/],
  ["branch", /内部信息/],
  ["envelope-result", null], // valid envelope variant must succeed
]) {
  test(`fake CLI mode ${mode} is fail-closed${mode === "envelope-result" ? " and envelope-result succeeds" : ""}`, async (t) => {
    const root = makeTempRoot(t, `collie-copy-${mode}-`);
    const repo = path.join(root, "repo");
    initRepo(repo);
    makeCommit(repo, "chore: base");
    tag(repo, "v2026.1210.1");
    makeCommit(repo, "feat: sample feature");
    makeCommit(repo, "fix: sample fix");
    const fake = path.join(root, "claude-fake");
    writeFakeClaude(fake, mode);
    const result = await runMain(["--repo", repo, "--from", "v2026.1210.1", "--to", "HEAD"], {
      claudeBin: fake,
    });
    if (mode === "envelope-result") {
      assert.equal(result.code, 0, result.err);
      assert.match(result.out, /duomu-release:zh/);
    } else {
      assert.equal(result.code, 1);
      assert.equal(result.out, "");
      assert.match(result.err, pattern);
    }
  });
}

test("skip-scan environment warns and leaves structural failures closed", async (t) => {
  const root = makeTempRoot(t, "collie-copy-skip-scan-");
  const repo = path.join(root, "repo");
  initRepo(repo);
  makeCommit(repo, "chore: base");
  tag(repo, "v2026.1210.1");
  makeCommit(repo, "feat: sample feature");
  const fake = path.join(root, "claude-fake");
  writeFakeClaude(fake, "sha");
  const env = { ...process.env, DUOMU_RELEASE_COPY_SKIP_SCAN: "1" };
  const args = ["--repo", repo, "--from", "v2026.1210.1", "--to", "HEAD"];
  const allowed = await runMain(args, { claudeBin: fake, env });
  assert.equal(allowed.code, 0, allowed.err);
  assert.match(allowed.out, /duomu-release:zh/);
  assert.match(allowed.err, /警告：DUOMU_RELEASE_COPY_SKIP_SCAN=1/);

  const legacyEnv = { ...process.env, COLLIE_RELEASE_COPY_SKIP_SCAN: "1" };
  delete legacyEnv.DUOMU_RELEASE_COPY_SKIP_SCAN;
  const legacyAllowed = await runMain(args, { claudeBin: fake, env: legacyEnv });
  assert.equal(legacyAllowed.code, 0, legacyAllowed.err);
  assert.match(legacyAllowed.err, /警告：COLLIE_RELEASE_COPY_SKIP_SCAN=1/);

  writeFakeClaude(fake, "missing-en");
  const invalid = await runMain(args, { claudeBin: fake, env });
  assert.equal(invalid.code, 1);
  assert.equal(invalid.out, "");
  assert.match(invalid.err, /zh 与 en/);
});

test("missing Claude binary fails non-zero with a install hint", async (t) => {
  const root = makeTempRoot(t, "collie-copy-no-bin-");
  const repo = path.join(root, "repo");
  initRepo(repo);
  makeCommit(repo, "chore: init");
  tag(repo, "v2026.1210.1");
  makeCommit(repo, "feat: x");
  const result = await runMain(["--repo", repo, "--from", "v2026.1210.1", "--to", "HEAD"], {
    claudeBin: path.join(root, "does-not-exist-claude"),
  });
  assert.equal(result.code, 1);
  assert.match(result.err, /找不到 Claude CLI/);
});

// ---- release.sh real fixture wiring ---------------------------------------

function readGhNotes(fx) {
  const args = fs.readFileSync(fx.ghLog, "utf8").split("\0").filter(Boolean);
  return args[args.indexOf("--notes") + 1];
}

test("release.sh --publish embeds bilingual marker copy before install notes", (t) => {
  const fx = setupReleasePublish(t);
  const result = spawnSync("sh", ["scripts/release.sh", fx.version, "--publish"], {
    cwd: fx.repo,
    env: fx.env,
    encoding: "utf8",
  });
  assert.equal(result.status, 0, result.stderr);
  assert.ok(fs.existsSync(fx.ghLog), "gh release create must run");
  const notes = readGhNotes(fx);
  assert.ok(notes.indexOf("<!-- duomu-release:zh -->") < notes.indexOf("## 新功能"));
  assert.ok(notes.indexOf("## 新功能") < notes.indexOf("## 修复"));
  assert.ok(notes.indexOf("<!-- duomu-release:en -->") < notes.indexOf("## New features"));
  assert.ok(notes.indexOf("<!-- duomu-release:end -->") < notes.indexOf("https://duomu.taoai.site/install.sh"));
  assert.match(notes, /shell feature two/);
  assert.match(notes, /shell fix two/);
  assert.doesNotMatch(notes, /shell feature one/);
  assert.equal(git(["rev-parse", "--verify", `${fx.version}^{commit}`], fx.repo).trim(), fx.revision);
});

test("release.sh --publish fail-closes when the copy CLI fails", (t) => {
  const fx = setupReleasePublish(t, { claudeMode: "fail" });
  const result = spawnSync("sh", ["scripts/release.sh", fx.version, "--publish"], {
    cwd: fx.repo,
    env: fx.env,
    encoding: "utf8",
  });
  assert.notEqual(result.status, 0);
  assert.match(result.stderr, /failed to generate bilingual release copy/);
  assert.equal(fs.existsSync(fx.ghLog), false, "gh must not run when copy generation fails");
  assert.throws(
    () => git(["rev-parse", "--verify", fx.version], fx.repo),
    /Needed a single revision|unknown revision/,
  );
});

test("release.sh --publish fails when release-copy.mjs is missing", (t) => {
  const fx = setupReleasePublish(t, { withCopyGenerator: false });
  const result = spawnSync("sh", ["scripts/release.sh", fx.version, "--publish"], {
    cwd: fx.repo,
    env: fx.env,
    encoding: "utf8",
  });
  assert.notEqual(result.status, 0);
  assert.match(result.stderr, /release copy generator is missing/);
  assert.equal(fs.existsSync(fx.ghLog), false);
});
