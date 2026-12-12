#!/usr/bin/env node
// Generate a user-facing release-notes summary from a Git range of
// non-merge Conventional Commits. No network access or external services.
//
// Usage:
//   node scripts/release-notes.mjs --from <tag> --to <ref> [--repo <dir>]
//   node scripts/release-notes.mjs --resolve-previous --current <tag> [--repo <dir>]
//
// `feat` commits go under 新功能, `fix` commits under 修复. The type and scope
// prefixes are stripped and identical topics are deduplicated. Commits of
// other types (chore, perf, docs, ...) and merge commits are ignored.

import { execFile } from "node:child_process";
import fs from "node:fs";
import { parseArgs } from "node:util";
import { fileURLToPath } from "node:url";

export const DATE_TAG_RE = /^v(\d{4})\.(\d{2})(\d{2})\.(\d+)$/;

const CONVENTIONAL_RE =
  /^(?<type>[A-Za-z]+)(?:\([^()\r\n]*\))?!?[ \t]*:[ \t]+(?<description>\S.*?)\s*$/;

const SECTION_FEATURES = "新功能";
const SECTION_FIXES = "修复";

export const HELP_TEXT = `用法:
  node scripts/release-notes.mjs --from <ref> --to <ref> [--repo <dir>]
  node scripts/release-notes.mjs --resolve-previous --current <tag> [--repo <dir>]

从 Git 区间内的非合并 Conventional Commits 生成 Markdown 发版摘要。

参数:
  --from <ref>          区间起点，通常是上一个正式日期版本 tag
  --to <ref>            区间终点，通常是当前 revision
  --repo <dir>          Git 仓库目录，默认当前工作目录
  --resolve-previous    只输出严格早于 --current 的上一个 vYYYY.MMDD.N tag
  --current <tag>       当前版本 tag；即使它已存在也不会被选为上一个
  -h, --help            显示本帮助

说明:
  - feat 归入「新功能」，fix 归入「修复」；仅识别这两类（含 feat! / fix! 与可选 scope）
  - 输出去掉类型与 scope，重复主题只保留一条
  - 没有匹配提交时输出空字符串，由调用方保留安装说明
  - Git 失败或参数缺失时以非零状态退出，绝不输出伪造的空摘要`;

// Parse a formal date tag vYYYY.MMDD.N. Returns null for upstream v0.x tags,
// android-v* tags and any malformed name.
export function parseDateTag(tag) {
  const match = DATE_TAG_RE.exec(String(tag ?? ""));
  if (!match) return null;
  const year = Number(match[1]);
  const month = Number(match[2]);
  const day = Number(match[3]);
  const sequence = Number(match[4]);
  const date = new Date(Date.UTC(year, month - 1, day));
  if (
    date.getUTCFullYear() !== year ||
    date.getUTCMonth() !== month - 1 ||
    date.getUTCDate() !== day
  ) {
    return null;
  }
  return { year, month, day, sequence };
}

export function isDateReleaseTag(tag) {
  return parseDateTag(tag) !== null;
}

// Descending version order: newer date/sequence first.
function compareDateTagsDesc(a, b) {
  const keys = ["year", "month", "day", "sequence"];
  for (const key of keys) {
    if (a[key] !== b[key]) return b[key] - a[key];
  }
  return 0;
}

function runGit(args, repo) {
  return new Promise((resolve, reject) => {
    execFile(
      "git",
      ["-C", repo, ...args],
      { encoding: "utf8", maxBuffer: 32 * 1024 * 1024 },
      (error, stdout, stderr) => {
        if (error) {
          const detail = String(stderr || error.message).trim();
          reject(new Error(`git ${args.join(" ")} 失败: ${detail || error.message}`));
          return;
        }
        resolve(stdout);
      },
    );
  });
}

export async function listDateTags({ repo = process.cwd() } = {}) {
  const output = await runGit(
    // `short` prefixes tags/ when a branch shares the tag name and makes
    // the ref ambiguous; stripping refs/tags is unambiguous here.
    ["for-each-ref", "--format=%(refname:strip=2)", "refs/tags"],
    repo,
  );
  return output
    .split(/\r?\n/)
    .map((line) => line.trim())
    .filter((tag) => isDateReleaseTag(tag));
}

// Return the newest formal date tag strictly older than `current`, or null.
export async function resolvePreviousTag({ repo = process.cwd(), current } = {}) {
  if (!current || typeof current !== "string") {
    throw new Error("resolvePreviousTag 需要 --current <tag>");
  }
  const currentVersion = parseDateTag(current);
  if (!currentVersion) throw new Error(`当前版本不是正式日期 tag: ${current}`);
  const tags = await listDateTags({ repo });
  const candidates = tags
    .map((tag) => ({ tag, version: parseDateTag(tag) }))
    .filter((candidate) => compareDateTagsDesc(currentVersion, candidate.version) < 0)
    .sort((a, b) => compareDateTagsDesc(a.version, b.version));
  return candidates.length > 0 ? candidates[0].tag : null;
}

// Parse one commit subject. Returns null for non-Conventional-Commit subjects
// and for types other than feat/fix (the only sections this tool renders).
export function parseConventionalSubject(subject) {
  const match = CONVENTIONAL_RE.exec(String(subject ?? "").trim());
  if (!match) return null;
  const type = match.groups.type.toLowerCase();
  if (type !== "feat" && type !== "fix") return null;
  const description = compactWhitespace(match.groups.description);
  if (!description) return null;
  return {
    type,
    description,
  };
}

function compactWhitespace(value) {
  return String(value).replace(/\s+/g, " ").trim();
}

function topicKey(description) {
  return compactWhitespace(description).toLowerCase();
}

// Drop repeated topics (e.g. the same change committed through different
// scopes or cherry-picks). First occurrence wins.
export function dedupeTopics(entries) {
  const seen = new Map();
  for (const entry of entries) {
    const key = topicKey(entry.description);
    if (!seen.has(key)) seen.set(key, entry);
  }
  return [...seen.values()];
}

export async function collectReleaseEntries({ repo = process.cwd(), from, to } = {}) {
  if (!from || !to) {
    throw new Error("collectReleaseEntries 需要 --from 与 --to");
  }
  const output = await runGit(
    ["log", "--no-merges", "--format=%s", `${from}..${to}`],
    repo,
  );
  const subjects = output
    .split(/\r?\n/)
    .map((line) => line.trim())
    .filter(Boolean);
  const entries = [];
  for (const subject of subjects) {
    const parsed = parseConventionalSubject(subject);
    if (parsed) entries.push(parsed);
  }
  return entries;
}

function formatSection(title, entries) {
  const lines = [`## ${title}`, ""];
  for (const entry of entries) {
    lines.push(`- ${entry.description}`);
  }
  return lines.join("\n");
}

// Render the summary Markdown. Returns "" when there is nothing to report so
// callers can keep the install instructions without emitting empty headers.
export function renderReleaseNotes(entries) {
  const features = dedupeTopics(entries.filter((entry) => entry.type === "feat"));
  const fixes = dedupeTopics(entries.filter((entry) => entry.type === "fix"));
  const sections = [];
  if (features.length > 0) sections.push(formatSection(SECTION_FEATURES, features));
  if (fixes.length > 0) sections.push(formatSection(SECTION_FIXES, fixes));
  return sections.length > 0 ? `${sections.join("\n\n")}\n` : "";
}

function parseCliArgs(argv) {
  return parseArgs({
    args: argv,
    strict: true,
    allowPositionals: false,
    options: {
      from: { type: "string" },
      to: { type: "string" },
      repo: { type: "string" },
      current: { type: "string" },
      "resolve-previous": { type: "boolean" },
      help: { type: "boolean", short: "h" },
    },
  });
}

export async function main(argv = process.argv.slice(2), io = {}) {
  const stdout = io.stdout ?? process.stdout;
  const stderr = io.stderr ?? process.stderr;
  let parsed;
  try {
    parsed = parseCliArgs(argv);
  } catch (error) {
    stderr.write(`release-notes: 参数错误: ${error.message}\n`);
    stderr.write(`${HELP_TEXT}\n`);
    return 2;
  }
  const options = parsed.values;
  if (options.help) {
    stdout.write(`${HELP_TEXT}\n`);
    return 0;
  }

  const repo = options.repo ?? process.cwd();
  try {
    if (options["resolve-previous"]) {
      const previous = await resolvePreviousTag({ repo, current: options.current });
      if (!previous) {
        throw new Error(`找不到 ${options.current ?? ""} 之前的正式日期版本 tag`);
      }
      stdout.write(`${previous}\n`);
      return 0;
    }
    if (!options.from || !options.to) {
      throw new Error("生成摘要需要 --from <tag> 与 --to <ref>");
    }
    const entries = await collectReleaseEntries({
      repo,
      from: options.from,
      to: options.to,
    });
    stdout.write(renderReleaseNotes(entries));
    return 0;
  } catch (error) {
    stderr.write(`release-notes: ${error.message}\n`);
    return 1;
  }
}

// Compare real paths so symlinked entries still work: macOS resolves /tmp to
// /private/tmp, and a literal path-to-URL comparison would miss that and the
// CLI would exit without running main().
export function isMainEntry(argv1 = process.argv[1], moduleUrl = import.meta.url) {
  if (!argv1) return false;
  try {
    return fs.realpathSync(argv1) === fs.realpathSync(fileURLToPath(moduleUrl));
  } catch {
    return false;
  }
}

if (isMainEntry()) {
  main().then(
    (code) => {
      process.exitCode = code;
    },
    (error) => {
      process.stderr.write(`release-notes: ${error?.message ?? error}\n`);
      process.exitCode = 1;
    },
  );
}
