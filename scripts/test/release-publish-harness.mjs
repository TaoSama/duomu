// Shared fixtures for release.sh end-to-end tests: temporary git repositories,
// prebuilt dist assets and stubbed go/codesign/gh/claude executables, so the
// real release.sh wiring runs without building binaries, calling a model or
// touching the network.

import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { execFileSync } from "node:child_process";
import { fileURLToPath } from "node:url";

const repoRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../..");
const releaseShPath = path.join(repoRoot, "scripts/release.sh");
const releaseNotesCliPath = path.join(repoRoot, "scripts/release-notes.mjs");
const releaseCopyCliPath = path.join(repoRoot, "scripts/release-copy.mjs");

export function makeTempRoot(t, prefix = "collie-release-") {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), prefix));
  t.after(() => fs.rmSync(root, { recursive: true, force: true }));
  return root;
}

export function git(args, cwd) {
  return execFileSync("git", args, { cwd, encoding: "utf8" });
}

export function initRepo(dir) {
  fs.mkdirSync(dir, { recursive: true });
  git(["init", "-q"], dir);
  git(["config", "user.email", "test@example.com"], dir);
  git(["config", "user.name", "Test"], dir);
  return git(["symbolic-ref", "--short", "HEAD"], dir).trim();
}

let defaultCommitSeq = 0;

// seq may be a number, a zero-arg nextSeq() function, or omitted (a process
// wide counter) so callers can keep per-repo numbering or stay terse.
export function makeCommit(repo, message, seqOrNext) {
  const seq = typeof seqOrNext === "function"
    ? seqOrNext()
    : Number.isInteger(seqOrNext)
      ? seqOrNext
      : ++defaultCommitSeq;
  // A distinct file per commit keeps branch merges conflict-free.
  fs.writeFileSync(path.join(repo, `change-${seq}.txt`), `change ${seq}\n`);
  git(["add", "."], repo);
  git(["commit", "-q", "-m", message], repo);
}

export function tag(repo, name) {
  git(["tag", name], repo);
}

function writeExecutable(filePath, content) {
  fs.writeFileSync(filePath, content, { mode: 0o755 });
}

// Write a fake `claude` executable. Modes simulate success/echo and every
// required failure class; the echo mode turns prompt entries into aligned copy.
export function writeFakeClaude(file, mode = "echo") {
  const script = `#!/usr/bin/env node
const fs = require("node:fs");
let input = "";
process.stdin.setEncoding("utf8");
process.stdin.on("data", (c) => { input += c; });
process.stdin.on("end", () => {
  if (process.env.FAKE_STDIN_LOG) fs.writeFileSync(process.env.FAKE_STDIN_LOG, input);
  if (process.env.FAKE_ARGV_LOG) fs.writeFileSync(process.env.FAKE_ARGV_LOG, process.argv.slice(2).join("\\n"));
  const mode = ${JSON.stringify(mode)};
  if (mode === "fail") { process.stderr.write("fake claude boom\\n"); process.exit(7); }
  if (mode === "bad-json") { process.stdout.write("this is not json {{{"); return; }
  const entries = [];
  for (const line of input.split(/\\r?\\n/)) {
    const m = line.match(/^- \\[(feature|fix|feat)\\]\\s+(.+?)\\s*$/);
    if (m) entries.push({ kind: m[1] === "fix" ? "fix" : "feature", desc: m[2] });
  }
  const echoZh = entries.map((e) => ({ kind: e.kind, title: e.desc, description: e.desc + "。" }));
  const echoEn = entries.map((e) => ({ kind: e.kind, title: e.desc, description: e.desc + "." }));
  let payload = { zh: echoZh, en: echoEn };
  if (mode === "missing-en") payload = { zh: echoZh };
  if (mode === "missing-zh") payload = { en: echoEn };
  if (mode === "unequal") payload = { zh: echoZh, en: echoEn.slice(0, Math.max(0, echoEn.length - 1)) };
  if (mode === "kind-mismatch") { if (payload.zh[0]) payload.zh[0].kind = payload.zh[0].kind === "feature" ? "fix" : "feature"; }
  if (mode === "empty-field") { if (payload.zh[0]) payload.zh[0].title = "   "; }
  const fixed = {
    "too-long": [{ kind: "feature", title: "x".repeat(300), description: "太长的标题。" }, { kind: "feature", title: "ok", description: "Too long title case." }],
    sentences: [{ kind: "feature", title: "三句", description: "第一句。第二句。第三句。" }, { kind: "feature", title: "Three", description: "One. Two. Three." }],
    sha: [{ kind: "feature", title: "哈希", description: "对应提交 abc1234def 已上线。" }, { kind: "feature", title: "Hash", description: "Shipped in abc1234def." }],
    path: [{ kind: "feature", title: "路径", description: "改动见 scripts/release-copy.mjs。" }, { kind: "feature", title: "Path", description: "See scripts/release-copy.mjs." }],
    "abs-path": [{ kind: "feature", title: "本机路径", description: "日志在 /home/example/Workspaces/x 下。" }, { kind: "feature", title: "Home path", description: "Logs live under /home/example/Workspaces/x." }],
    word: [{ kind: "fix", title: "机器", description: "在 buildbox 机器上复现并修复。" }, { kind: "fix", title: "Machine", description: "Reproduced on machine buildbox." }],
    branch: [{ kind: "feature", title: "分支", description: "来自 feat/new-widget 分支。" }, { kind: "feature", title: "Branch", description: "From feat/new-widget branch." }],
  };
  if (fixed[mode]) payload = { zh: [fixed[mode][0]], en: [fixed[mode][1]] };
  if (mode === "envelope-structured") {
    process.stdout.write(JSON.stringify({ type: "result", structured_output: payload }));
    return;
  }
  if (mode === "envelope-result") {
    process.stdout.write(JSON.stringify({ type: "result", result: JSON.stringify(payload) }));
    return;
  }
  process.stdout.write(JSON.stringify(payload));
});
`;
  writeExecutable(file, script);
}

// Build a --publish fixture whose options can omit the previous date tag or
// either generator, and can make the fake Claude CLI fail.
export function setupReleasePublish(t, options = {}) {
  const {
    withDateTags = true,
    withGenerator = true,
    withCopyGenerator = true,
    claudeMode = "echo",
  } = options;
  const includeCopy = withGenerator && withCopyGenerator;

  const root = makeTempRoot(t, "collie-release-sh-");
  const repo = path.join(root, "repo");
  const bin = path.join(root, "bin");
  const origin = path.join(root, "origin.git");
  const ghLog = path.join(root, "gh-args.log");
  fs.mkdirSync(path.join(repo, "scripts"), { recursive: true });
  fs.mkdirSync(bin, { recursive: true });
  fs.copyFileSync(releaseShPath, path.join(repo, "scripts/release.sh"));
  fs.copyFileSync(path.join(repoRoot, "scripts/release-verify.sh"), path.join(repo, "scripts/release-verify.sh"));
  fs.copyFileSync(path.join(repoRoot, "scripts/release-notes.sh"), path.join(repo, "scripts/release-notes.sh"));
  if (withGenerator) fs.copyFileSync(releaseNotesCliPath, path.join(repo, "scripts/release-notes.mjs"));
  if (includeCopy) fs.copyFileSync(releaseCopyCliPath, path.join(repo, "scripts/release-copy.mjs"));
  fs.writeFileSync(path.join(repo, ".gitignore"), "dist/\n");
  fs.writeFileSync(path.join(repo, "LICENSE"), "Test License\n");

  initRepo(repo);
  let n = 0;
  const next = () => ++n;
  makeCommit(repo, "init release fixture", next);
  if (withDateTags) {
    makeCommit(repo, "feat(web): shell feature one", next);
    makeCommit(repo, "fix(server): shell fix one", next);
    tag(repo, "v2026.1210.10");
    makeCommit(repo, "feat(web): shell feature two", next);
    makeCommit(repo, "fix(ui): shell fix two", next);
  }

  execFileSync("git", ["init", "--bare", "-q", origin]);
  git(["remote", "add", "origin", origin], repo);

  const version = "v2026.1210.11";
  const revision = git(["rev-parse", "HEAD"], repo).trim();
  const assets = [
    "duomu-darwin-amd64",
    "duomu-darwin-arm64",
    "duomu-linux-amd64",
    "duomu-linux-arm64",
    "collie-darwin-amd64",
    "collie-darwin-arm64",
    "collie-linux-amd64",
    "collie-linux-arm64",
  ];
  fs.mkdirSync(path.join(repo, "dist"), { recursive: true });
  for (const asset of assets) {
    const target = asset.replace(/^(?:duomu|collie)-/, "");
    const osName = target.split("-")[0];
    const arch = target.split("-")[1];
    fs.writeFileSync(path.join(repo, "dist", asset), `bin:${osName}/${arch}\n`);
  }
  fs.copyFileSync(path.join(repo, "LICENSE"), path.join(repo, "dist/LICENSE"));
  fs.writeFileSync(path.join(repo, "dist/release.txt"), `${version}\n${revision}\n`);
  execFileSync("sh", ["-c", `cd dist && shasum -a 256 ${assets.join(" ")} > checksums.txt`], {
    cwd: repo,
  });

  writeExecutable(path.join(bin, "uname"), `#!/bin/sh
if [ "$1" = "-s" ]; then echo Darwin; exit 0; fi
exec /usr/bin/uname "$@"
`);
  writeExecutable(path.join(bin, "codesign"), `#!/bin/sh
case "$1" in
  --verify) exit 0 ;;
  -dvv)
    printf 'Identifier=%s\\nAuthority=%s\\n' "io.github.taosama.collie" "Collie Code Signing" >&2
    exit 0 ;;
  -dr)
    printf 'designated => identifier "%s" and certificate leaf = H"%s"\\n' "io.github.taosama.collie" "32e2de5b44691296a57169e4e94f319cc616c9cc"
    exit 0 ;;
esac
exit 1
`);
  writeExecutable(path.join(bin, "go"), `#!/bin/sh
if [ "$1" = version ] && [ "$2" = -m ]; then
  line=$(cat "$3")
  target=\${line#bin:}
  printf '\\tbuild\\tvcs.revision=%s\\n\\tbuild\\tvcs.modified=false\\n\\tbuild\\tGOOS=%s\\n\\tbuild\\tGOARCH=%s\\n' ${JSON.stringify(revision)} "\${target%/*}" "\${target#*/}"
  exit 0
fi
exec /usr/bin/go "$@"
`);
  writeExecutable(path.join(bin, "gh"), `#!/bin/sh
log=${JSON.stringify(ghLog)}
: > "$log"
for arg in "$@"; do printf '%s\\0' "$arg" >> "$log"; done
`);
  const claudeBin = path.join(bin, "claude");
  writeFakeClaude(claudeBin, claudeMode);

  const env = {
    ...process.env,
    PATH: `${bin}:${process.env.PATH}`,
    COLLIE_RELEASE_CLAUDE_BIN: claudeBin,
  };
  return { root, repo, origin, bin, env, ghLog, version, revision };
}
