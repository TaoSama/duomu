#!/usr/bin/env node
// Generate bilingual, user-facing release copy from a Git range of non-merge
// feat/fix commits, using the locally installed Claude CLI with a strict JSON
// schema. The raw Conventional Commit subjects are only input material: the
// model must rewrite them into plain Chinese/English summaries.
//
// Safety contract:
//   - No input entries  -> empty stdout, the Claude CLI is never invoked.
//   - Any CLI/parse/structure/content failure -> non-zero exit; there is no
//     fallback to raw commit subjects, because those are not user-facing copy.
//
// Usage:
//   node scripts/release-copy.mjs --from <tag> --to <ref> [--repo <dir>]
//   DUOMU_RELEASE_CLAUDE_BIN=/path/to/claude node scripts/release-copy.mjs ...

import { spawn } from "node:child_process";
import { parseArgs } from "node:util";

import { collectReleaseEntries, dedupeTopics, isMainEntry } from "./release-notes.mjs";

const SKIP_SCAN_ENV = "DUOMU_RELEASE_COPY_SKIP_SCAN";
const LEGACY_SKIP_SCAN_ENV = "COLLIE_RELEASE_COPY_SKIP_SCAN";

export const HELP_TEXT = `用法:
  node scripts/release-copy.mjs --from <ref> --to <ref> [--repo <dir>]

把 Git 区间内的 feat/fix 提交改写为中英双语、面向用户的 Release 摘要。

参数:
  --from <ref>          区间起点，通常是上一个正式日期版本 tag
  --to <ref>            区间终点，通常是当前 revision
  --repo <dir>          Git 仓库目录，默认当前工作目录
  -h, --help            显示本帮助

环境变量:
  DUOMU_RELEASE_CLAUDE_BIN   覆盖 Claude CLI 可执行路径（测试用）
  DUOMU_RELEASE_COPY_TIMEOUT_MS  调用超时毫秒，默认 300000
  ${SKIP_SCAN_ENV}=1  跳过内容扫描（维护者应急，stderr 显式告警）

说明:
  - 调用本机已登录的 Claude CLI（-p --output-format json --restricted
    --json-schema），prompt 经 stdin 传入，不使用任何 SDK
  - 输出严格使用 <!-- duomu-release:zh/en/end --> 分段标记
  - 没有 feat/fix 条目时输出空字符串且不调用 Claude
  - 默认在 CLI 缺失、调用失败、JSON 结构或内容校验不合格时非零退出；
    ${SKIP_SCAN_ENV}=1 只跳过内容扫描，其余闭锁不变，绝不回退为原始标题`;

export const KIND_FEATURE = "feature";
export const KIND_FIX = "fix";
const KINDS = new Set([KIND_FEATURE, KIND_FIX]);

export const LIMITS = {
  titleMax: 80,
  descriptionMax: 240,
  maxItems: 100,
  defaultTimeoutMs: 5 * 60 * 1000,
};

// Strict structured-output contract handed to `claude --json-schema`. The item
// schema is inlined (no $ref) so every CLI/API schema validator accepts it.
const itemSchema = {
  type: "object",
  additionalProperties: false,
  required: ["kind", "title", "description"],
  properties: {
    kind: { type: "string", enum: [KIND_FEATURE, KIND_FIX] },
    title: { type: "string", minLength: 1, maxLength: LIMITS.titleMax },
    description: { type: "string", minLength: 1, maxLength: LIMITS.descriptionMax },
  },
};

export const COPY_SCHEMA = {
  type: "object",
  additionalProperties: false,
  required: ["zh", "en"],
  properties: {
    zh: { type: "array", items: itemSchema },
    en: { type: "array", items: itemSchema },
  },
};

// Content that must never reach a public release page. The checks are
// intentionally conservative: they guard against leaked internals, not style.
const SHA_RE = /\b(?=[0-9a-fA-F]*\d)[0-9a-fA-F]{7,40}\b/;
const HASH_LABEL_RE = /\b(?:commit|sha|hash)\s*:?\s*[0-9a-f]{7,40}\b/i;
const PR_REF_RE = /#\d+\b/;
const PATH_PATTERNS = [
  /[A-Za-z]:\\[^\s"'<>|?*]+/, // Windows path
  /(?:^|[\s"'(（【\[])(?:\/(?:home|Users|data00|root|tmp|var|etc|usr|opt|mnt|Volumes|private)\/|~\/)[^\s"'）)】\]]+/,
  /[A-Za-z0-9_@.-]+\/[A-Za-z0-9_@./-]*\.[A-Za-z0-9]{1,10}(?=$|[\s"'）)】\].,;:!?])/, // file with extension
];
export const RELEASE_MARKER_RE = /duomu-release\s*:/i;
// Opens a release body that still lists commit titles where copy belongs. The
// hub keeps such a body for a short time only (internal/duomu/releases.go).
export const PENDING_MARKER = "<!-- duomu-release:pending -->";
const BRANCH_RE =
  /\b(?:feat|fix|hotfix|bugfix|chore|docs|refactor|test|ci|build|perf|merge|wip|release)\/[A-Za-z0-9._/-]+/i;
const FORBIDDEN_TERM_RE =
  /\b(?:routers?|workers?|triggers?|herdr|sockets?|panes?|daemons?)\b|工作进程|触发器|守护进程|套接字|窗格|提交号|分支名/i;
// Reject explicit machine references without embedding any real host names in
// this public repository. The prompt independently prohibits unlabeled names.
// The word after "on/from the machine|host|server" is only an ordinary phrase
// when the COMPLETE following token is a common English word. A hyphen or
// underscore (which never end a sentence), or a dot followed by another
// hostname character, makes it hostname-shaped; a trailing sentence period is
// not a separator, so "server side." passes while "server side-01" and
// "host end.example" are rejected.
const MACHINE_FOLLOWUP_COMMON =
  "side|end|part|level|layer|when|while|if|unless|because|since|although|though|that|which|who|what|after|before|during|until|once|to|for|with|without|via|into|onto|upon|in|on|at|by|of|from|is|are|was|were|be|been|being|itself|now|then|here|there|also|already|still|only|can|could|will|would|should|may|might|must|shall|need|needs|do|does|did|has|have|had|restarts?|reboots?|crashes?|fails?|starts?|stops?";
const MACHINE_FOLLOWUP_SEPARATOR = "(?:[-_]|\\.(?=[a-z0-9]))";
const MACHINE_REF_RE =
  new RegExp(
    "\\b(?:host(?:name)?|machine|server)\\s*[:=]\\s*[a-z0-9][a-z0-9._-]*\\b|" +
    "\\b(?:on|from)\\s+(?:the\\s+)?(?:machine|host|server)\\s+(?!(?:" +
      MACHINE_FOLLOWUP_COMMON +
    ")\\b(?!" + MACHINE_FOLLOWUP_SEPARATOR + "))[a-z0-9][a-z0-9._-]*\\b|" +
    "(?:在|从)\\s*[a-z0-9][a-z0-9._-]*\\s*(?:机器|主机|服务器)|" +
    "(?:机器|主机|服务器)(?:名|地址)?\\s*[:：]\\s*[a-z0-9][a-z0-9._-]*",
    "i",
  );
const CREDENTIAL_REF_RE = /op:\/\//i;

// Transport/service failures a later timer tick can clear. Content scans and
// contract failures are not transient: the same input fails the same way.
const TRANSIENT_COPY_ERROR_RE =
  /超时|timed?\s*out|ETIMEDOUT|EAI_AGAIN|ECONN(?:RESET|REFUSED|ABORTED)|ENETUNREACH|ENOTFOUND|EPIPE|socket hang up|fetch failed|network\s+(?:error|timeout)|bad gateway|gateway timeout|service unavailable|overloaded|\b(?:HTTP|API Error:|status(?:\s+code)?\s*:?)\s*(?:429|5\d{2})\b|api error:[^(]*\(\s*(?:429|5\d{2})\s*\)/i;

// TransientCopyError marks a failure raised at a transport boundary (the
// Claude CLI invocation or the generator subprocess). Deterministic content
// refusals are plain Errors even when their review text happens to mention
// words like "gateway timeout", so callers must decide on the error type, not
// re-scan the refusal message.
export class TransientCopyError extends Error {}

// Structured system error codes that always mean a transport/process failure.
const TRANSIENT_COPY_CODE_RE =
  /^(?:ETIMEDOUT|ECONNRESET|ECONNREFUSED|ECONNABORTED|ENETUNREACH|ENOTFOUND|EAI_AGAIN|EPIPE)$/;

// Boundary classifier for raw errors coming from a child process, where only
// message/stderr text is available. The structured error.code is checked
// first: execFileSync reports an ETIMEDOUT kill with an empty stderr, so a
// text-only match would misfile a real timeout as a permanent refusal.
// In-process code should throw TransientCopyError directly.
export function isTransientCopyError(error) {
  if (!error) return false;
  if (error instanceof TransientCopyError) return true;
  if (TRANSIENT_COPY_CODE_RE.test(String(error.code ?? "").toUpperCase())) return true;
  // Empty stderr is "no output", not an empty message: fall through to the
  // message instead of testing the regex against "".
  const text = String(error.stderr || error.message || error);
  return TRANSIENT_COPY_ERROR_RE.test(text);
}

export class ReleaseCopyError extends Error {}

function codePoints(value) {
  return Array.from(String(value ?? "")).length;
}

export function compactSingleLine(value) {
  return String(value ?? "")
    .replace(/[\u0000-\u001f\u007f]+/g, " ")
    .replace(/\s+/g, " ")
    .trim();
}

// Count sentence terminators. ASCII periods only count when followed by
// whitespace/end so decimal numbers and abbreviations like "2.0" do not count.
export function countSentences(text) {
  const matches = String(text ?? "").match(/[。！？!?]+|(?:\.)(?=\s|$)/g);
  return matches ? matches.length : 0;
}

// Build the prompt. Entries are the deduped, type/scope-stripped descriptions.
export function buildReleasePrompt(entries) {
  const lines = [
    "你是 Duomu 的发布文案编辑。请把下面这段 Git 区间的原始提交主题改写成面向普通用户的中英双语 Release 摘要。",
    "",
    "写作要求：",
    "1. 这些主题只是素材，禁止逐字照搬作为标题或说明；同一主题的多个提交必须合并成一条。",
    "2. 只保留普通用户可感知的功能与修复；省略纯内部重构、评审过程、测试/构建/CI、依赖升级等没有用户价值的内容。",
    "3. 必须覆盖所有用户可感知的关键更新，不得遗漏重要改动；无法判断是否用户可感知时，倾向保留并写成用户能理解的价值。",
    "4. 每条标题简短（中文不超过 24 个字，英文不超过 8 个单词）；说明一到两句大白话，讲清用户能做什么或解决什么问题，不要堆砌实现细节。",
    "5. 文案中严禁出现：提交号或 SHA、PR/Issue 编号、Git 分支名、文件路径、机器名或主机名、内网地址、内部系统与术语、凭证引用。尤其不要使用 router、worker、trigger、herdr、socket、pane、daemon 及其复数；把这些内部概念改写成普通用户能感知的行为。",
    "6. 中文 zh 与英文 en 数组必须一一对应：长度相同、顺序一致、对应 kind 相同（feature=新功能，fix=修复）。",
    "7. 严格按给定 JSON Schema 输出，只输出 JSON 对象本身，不要 Markdown 代码块或任何解释文字。",
    "8. 如果素材全部属于纯内部改动，zh 与 en 都返回空数组，不要硬凑用户更新。",
    "",
    `素材共 ${entries.length} 条，格式为「- [kind] 原始主题」：`,
  ];
  for (const entry of entries) {
    const kind = entry.type === "feat" ? KIND_FEATURE : KIND_FIX;
    lines.push(`- [${kind}] ${entry.description}`);
  }
  return lines.join("\n");
}

export function scanForbidden(text, location) {
  const checks = [
    [SHA_RE, "提交号/SHA"],
    [HASH_LABEL_RE, "提交号/SHA"],
    [PR_REF_RE, "PR/Issue 编号"],
    [BRANCH_RE, "Git 分支名"],
    [FORBIDDEN_TERM_RE, "内部术语"],
    [MACHINE_REF_RE, "机器名或主机名"],
    [CREDENTIAL_REF_RE, "凭证引用"],
    ...PATH_PATTERNS.map((re) => [re, "文件路径"]),
  ];
  for (const [re, label] of checks) {
    if (re.test(text)) {
      throw new ReleaseCopyError(`第 ${location} 条文案包含禁止的内部信息（${label}），请改写后重试`);
    }
  }
}

function normalizeItem(raw, location, skipScan) {
  if (!raw || typeof raw !== "object") {
    throw new ReleaseCopyError(`${location} 不是对象`);
  }
  const kind = compactSingleLine(raw.kind);
  if (!KINDS.has(kind)) {
    throw new ReleaseCopyError(`${location}.kind 必须是 feature 或 fix`);
  }
  const title = compactSingleLine(raw.title);
  const description = compactSingleLine(raw.description);
  if (!title) throw new ReleaseCopyError(`${location}.title 不能为空`);
  if (!description) throw new ReleaseCopyError(`${location}.description 不能为空`);
  if (codePoints(title) > LIMITS.titleMax) {
    throw new ReleaseCopyError(`${location}.title 超过 ${LIMITS.titleMax} 字上限`);
  }
  if (codePoints(description) > LIMITS.descriptionMax) {
    throw new ReleaseCopyError(`${location}.description 超过 ${LIMITS.descriptionMax} 字上限`);
  }
  if (countSentences(description) > 2) {
    throw new ReleaseCopyError(`${location}.description 最多两句话`);
  }
  if (RELEASE_MARKER_RE.test(`${title} ${description}`)) {
    throw new ReleaseCopyError(`${location} 不得包含 Release 分段标记`);
  }
  if (!skipScan) scanForbidden(`${title} ${description}`, location);
  return { kind, title, description };
}

// Validate the model contract and return normalized {zh, en}.
export function validateCopy(value, options = {}) {
  const skipScan = options.skipScan === true;
  if (!value || typeof value !== "object" || Array.isArray(value)) {
    throw new ReleaseCopyError("结构化结果必须是对象");
  }
  const { zh, en } = value;
  if (!Array.isArray(zh) || !Array.isArray(en)) {
    throw new ReleaseCopyError("结构化结果必须包含 zh 与 en 数组");
  }
  if (zh.length > LIMITS.maxItems || en.length > LIMITS.maxItems) {
    throw new ReleaseCopyError(`摘要条目数超过 ${LIMITS.maxItems} 上限`);
  }
  if (zh.length !== en.length) {
    throw new ReleaseCopyError(`zh/en 条目数不一致：${zh.length} 对 ${en.length}`);
  }
  const normalizedZh = zh.map((item, i) => normalizeItem(item, `zh[${i + 1}]`, skipScan));
  const normalizedEn = en.map((item, i) => normalizeItem(item, `en[${i + 1}]`, skipScan));
  for (let i = 0; i < normalizedZh.length; i += 1) {
    if (normalizedZh[i].kind !== normalizedEn[i].kind) {
      throw new ReleaseCopyError(`第 ${i + 1} 条中英 kind 不一致`);
    }
  }
  return { zh: normalizedZh, en: normalizedEn };
}

function parseJsonLenient(text) {
  const raw = String(text ?? "");
  try {
    return JSON.parse(raw);
  } catch {
    const fenced = raw.match(/```(?:json)?\s*([\s\S]*?)```/i);
    if (!fenced) throw new ReleaseCopyError("Claude CLI 输出不是合法 JSON");
    try {
      return JSON.parse(fenced[1]);
    } catch {
      throw new ReleaseCopyError("Claude CLI 输出的代码块不是合法 JSON");
    }
  }
}

// The `--output-format json` envelope may carry the contract in
// `structured_output` (object) or `result` (a JSON string). Accept the
// contract at the top level too, which keeps fake/fixture CLIs simple.
export function parseClaudeOutput(stdout) {
  const envelope = parseJsonLenient(String(stdout ?? ""));
  if (!envelope || typeof envelope !== "object" || Array.isArray(envelope)) {
    throw new ReleaseCopyError("Claude CLI JSON 外层结果不是对象");
  }
  if (envelope.is_error === true) {
    throw new ReleaseCopyError(`Claude CLI 返回错误: ${String(envelope.error ?? "is_error=true")}`);
  }
  if (envelope.structured_output && typeof envelope.structured_output === "object") {
    return envelope.structured_output;
  }
  if (typeof envelope.result === "string") {
    const inner = parseJsonLenient(envelope.result);
    if (inner && typeof inner === "object" && !Array.isArray(inner)) return inner;
    throw new ReleaseCopyError("Claude CLI result 字符串中没有结构化 JSON");
  }
  if (envelope.result && typeof envelope.result === "object") {
    return envelope.result;
  }
  if (Array.isArray(envelope.zh) || Array.isArray(envelope.en)) {
    return envelope;
  }
  throw new ReleaseCopyError("Claude CLI 输出缺少 structured_output/result 结构化结果");
}

export function claudeArgs(schema = COPY_SCHEMA) {
  return [
    "-p",
    "--output-format",
    "json",
    "--no-session-persistence",
    "--restricted",
    "--json-schema",
    JSON.stringify(schema),
  ];
}

// Invoke the local Claude CLI with the prompt on stdin. Never uses a network
// client directly; the CLI owns auth and transport.
export function invokeClaude(prompt, options = {}) {
  const env = options.env ?? process.env;
  const bin = options.bin ?? env.DUOMU_RELEASE_CLAUDE_BIN ?? env.COLLIE_RELEASE_CLAUDE_BIN ?? "claude";
  const timeoutMs = options.timeoutMs ?? resolveTimeout(env);
  const maxBuffer = 16 * 1024 * 1024;
  return new Promise((resolve, reject) => {
    let stdout = "";
    let stderr = "";
    let stdoutBytes = 0;
    let stderrBytes = 0;
    let stderrCapped = false;
    let settled = false;
    let timedOut = false;
    let overflow = false;

    const child = spawn(bin, claudeArgs(options.schema), {
      env,
      stdio: ["pipe", "pipe", "pipe"],
    });

    const timer = setTimeout(() => {
      timedOut = true;
      child.kill("SIGTERM");
      const forceKill = setTimeout(() => {
        if (!settled) child.kill("SIGKILL");
      }, 1000);
      forceKill.unref();
    }, timeoutMs);

    const finish = (error, value) => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      if (error) reject(error);
      else resolve(value);
    };

    child.stdout.on("data", (chunk) => {
      stdout += chunk;
      stdoutBytes += chunk.length;
      if (stdoutBytes > maxBuffer && !overflow) {
        overflow = true;
        child.kill("SIGKILL");
        finish(new ReleaseCopyError(`Claude CLI 输出超过 ${maxBuffer} 字节上限`));
      }
    });
    child.stderr.on("data", (chunk) => {
      if (stderrCapped) return;
      stderr += chunk;
      stderrBytes += chunk.length;
      if (stderrBytes > maxBuffer) {
        stderr = stderr.slice(0, maxBuffer);
        stderrCapped = true;
      }
    });
    // A broken stdin pipe (e.g. the CLI exits early) fails the generation.
    child.stdin.on("error", (error) => {
      finish(new ReleaseCopyError(`写入 Claude CLI 输入失败: ${error.message}`));
      child.kill("SIGTERM");
    });
    child.on("error", (error) => {
      if (error.code === "ENOENT") {
        finish(
          new ReleaseCopyError(
            `找不到 Claude CLI 可执行文件: ${bin}（安装 Claude Code 或用 DUOMU_RELEASE_CLAUDE_BIN 指定）`,
          ),
        );
        return;
      }
      finish(new ReleaseCopyError(`无法启动 Claude CLI: ${error.message}`));
    });
    child.on("close", (code, signal) => {
      if (overflow) return; // already rejected
      if (timedOut) {
        finish(new ReleaseCopyError(`Claude CLI 超时或被终止（${timeoutMs}ms）`));
        return;
      }
      if (code !== 0) {
        const detail = compactSingleLine(stderr).slice(0, 400) || signal || "unknown";
        finish(new ReleaseCopyError(`Claude CLI 执行失败（exit ${code ?? "?"}）: ${detail}`));
        return;
      }
      finish(null, stdout);
    });

    child.stdin.end(prompt);
  });
}

function resolveTimeout(env) {
  const raw = env.DUOMU_RELEASE_COPY_TIMEOUT_MS ?? env.COLLIE_RELEASE_COPY_TIMEOUT_MS;
  const value = Number(raw);
  return Number.isFinite(value) && value > 0 ? value : LIMITS.defaultTimeoutMs;
}

function appendSection(lines, heading, items, language) {
  if (items.length === 0) return;
  lines.push(`## ${heading}`);
  for (const item of items) {
    if (language === "zh") {
      lines.push(`- **${item.title}**：${item.description}`);
    } else {
      lines.push(`- **${item.title}**: ${item.description}`);
    }
  }
}

// Render the exact marker contract. The contract is validated first so callers
// never emit malformed or partial sections.
export function renderBilingualMarkdown(copy, options = {}) {
  const valid = validateCopy(copy, options);
  if (valid.zh.length === 0) return "";
  const zhFeatures = valid.zh.filter((item) => item.kind === KIND_FEATURE);
  const zhFixes = valid.zh.filter((item) => item.kind === KIND_FIX);
  const enFeatures = valid.en.filter((item) => item.kind === KIND_FEATURE);
  const enFixes = valid.en.filter((item) => item.kind === KIND_FIX);

  const lines = ["<!-- duomu-release:zh -->"];
  appendSection(lines, "新功能", zhFeatures, "zh");
  appendSection(lines, "修复", zhFixes, "zh");
  lines.push("<!-- duomu-release:en -->");
  appendSection(lines, "New features", enFeatures, "en");
  appendSection(lines, "Fixes", enFixes, "en");
  lines.push("<!-- duomu-release:end -->");
  return `${lines.join("\n")}\n`;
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
    stderr.write(`release-copy: 参数错误: ${error.message}\n${HELP_TEXT}\n`);
    return 2;
  }
  const options = parsed.values;
  if (options.help) {
    stdout.write(`${HELP_TEXT}\n`);
    return 0;
  }

  try {
    if (!options.from || !options.to) {
      throw new ReleaseCopyError("生成摘要需要 --from <tag> 与 --to <ref>");
    }
    const repo = options.repo ?? process.cwd();
    const entries = dedupeTopics(
      await collectReleaseEntries({ repo, from: options.from, to: options.to }),
    );
    if (entries.length === 0) {
      // Nothing user-facing to report: stay silent and never start the Agent.
      return 0;
    }
    const runEnv = io.env ?? process.env;
    const skipScanRaw = runEnv[SKIP_SCAN_ENV] ?? runEnv[LEGACY_SKIP_SCAN_ENV];
    const skipScan = skipScanRaw === "1";
    const skipScanKey = runEnv[SKIP_SCAN_ENV] !== undefined ? SKIP_SCAN_ENV : LEGACY_SKIP_SCAN_ENV;
    if (skipScan) {
      stderr.write(`release-copy: 警告：${skipScanKey}=1，已跳过文案内容扫描；结构校验与 CLI 失败闭锁仍生效\n`);
    }
    const prompt = buildReleasePrompt(entries);
    const rawOutput = await invokeClaude(prompt, {
      bin: io.claudeBin,
      env: io.env,
      timeoutMs: io.timeoutMs,
    });
    const payload = parseClaudeOutput(rawOutput);
    const copy = validateCopy(payload, { skipScan });
    stdout.write(renderBilingualMarkdown(copy, { skipScan }));
    return 0;
  } catch (error) {
    stderr.write(`release-copy: ${error?.message ?? error}\n`);
    return 1;
  }
}

if (isMainEntry(process.argv[1], import.meta.url)) {
  main().then(
    (code) => {
      process.exitCode = code;
    },
    (error) => {
      process.stderr.write(`release-copy: ${error?.message ?? error}\n`);
      process.exitCode = 1;
    },
  );
}
