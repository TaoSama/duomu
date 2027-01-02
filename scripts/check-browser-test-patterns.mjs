import { readdir, readFile } from "node:fs/promises";
import path from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";
import { parseArgs } from "node:util";

const HELPER_PATH = "scripts/test/activity-log-browser-harness.mjs";
const SKIP_FILES = new Set([
  "scripts/test/check-browser-test-patterns.test.mjs",
]);

const NETWORKIDLE_RE = /\bwaitUntil\s*:\s*["'`]networkidle["'`]|\bwaitForLoadState\s*\(\s*["'`]networkidle["'`]/g;
const DIRECT_CTX_OPEN_RE = /(?:\.\s*newContext|\bopenDemoPage|\bopenLogs)\s*\(/;
const INLINE_CLOSE_RE = /(?:\??\.\s*close|\bclose)\s*\(\)/;

function splitTafterCalls(maskedBody, rawBody) {
  let hasTafterClose = false;
  let stripped = "";
  let cursor = 0;
  const re = /\.\s*after\s*\(/g;
  let m;
  while ((m = re.exec(maskedBody)) !== null) {
    if (m.index < cursor) continue;
    const lparen = maskedBody.indexOf("(", m.index);
    const rparen = matchDelim(maskedBody, lparen, "(", ")");
    const callText = rawBody.slice(m.index, rparen + 1);
    if (INLINE_CLOSE_RE.test(callText)) hasTafterClose = true;
    stripped += rawBody.slice(cursor, m.index);
    cursor = rparen + 1;
  }
  stripped += rawBody.slice(cursor);
  return { hasTafterClose, stripped };
}

// Strip // and /* */ comments while keeping string literals and line numbers intact.
export function stripComments(source) {
  const chars = source.split("");
  let state = "normal";
  let quote = "";
  const templateBraceDepths = [];

  for (let i = 0; i < chars.length; i++) {
    const ch = chars[i];
    const next = chars[i + 1];

    if (state === "line-comment") {
      if (ch === "\n") state = "normal";
      else chars[i] = " ";
      continue;
    }
    if (state === "block-comment") {
      if (ch === "*" && next === "/") {
        chars[i] = chars[i + 1] = " ";
        i++;
        state = "normal";
      } else if (ch !== "\n") {
        chars[i] = " ";
      }
      continue;
    }
    if (state === "string") {
      if (ch === "\n") {
        state = "normal";
      } else if (ch === "\\" && next !== undefined) {
        i++;
      } else if (ch === quote) {
        state = "normal";
      }
      continue;
    }
    if (state === "template") {
      if (ch === "\\" && next !== undefined) {
        i++;
      } else if (ch === "`") {
        state = "normal";
      } else if (ch === "$" && next === "{") {
        templateBraceDepths.push(0);
        i++;
        state = "normal";
      }
      continue;
    }

    if (ch === "/" && next === "/") {
      chars[i] = chars[i + 1] = " ";
      i++;
      state = "line-comment";
    } else if (ch === "/" && next === "*") {
      chars[i] = chars[i + 1] = " ";
      i++;
      state = "block-comment";
    } else if (ch === "'" || ch === '"') {
      quote = ch;
      state = "string";
    } else if (ch === "`") {
      state = "template";
    } else if (ch === "{" && templateBraceDepths.length > 0) {
      templateBraceDepths[templateBraceDepths.length - 1]++;
    } else if (ch === "}" && templateBraceDepths.length > 0) {
      if (templateBraceDepths[templateBraceDepths.length - 1] === 0) {
        templateBraceDepths.pop();
        state = "template";
      } else {
        templateBraceDepths[templateBraceDepths.length - 1]--;
      }
    }
  }
  return chars.join("");
}

// Mask comments and string/template interiors so brace/paren matching never confuses literals.
export function maskCode(source) {
  const chars = source.split("");
  let state = "normal";
  let quote = "";
  const templateBraceDepths = [];

  for (let i = 0; i < chars.length; i++) {
    const ch = chars[i];
    const next = chars[i + 1];

    if (state === "line-comment") {
      if (ch === "\n") state = "normal";
      else chars[i] = " ";
      continue;
    }
    if (state === "block-comment") {
      if (ch === "*" && next === "/") {
        chars[i] = chars[i + 1] = " ";
        i++;
        state = "normal";
      } else if (ch !== "\n") {
        chars[i] = " ";
      }
      continue;
    }
    if (state === "string") {
      if (ch === "\n") {
        state = "normal";
      } else if (ch === "\\" && next !== undefined) {
        chars[i] = " ";
        if (next !== "\n") chars[i + 1] = " ";
        i++;
      } else if (ch === quote) {
        chars[i] = " ";
        state = "normal";
      } else {
        chars[i] = " ";
      }
      continue;
    }
    if (state === "template") {
      if (ch === "\\" && next !== undefined) {
        chars[i] = " ";
        if (next !== "\n") chars[i + 1] = " ";
        i++;
      } else if (ch === "`") {
        chars[i] = " ";
        state = "normal";
      } else if (ch === "$" && next === "{") {
        chars[i] = chars[i + 1] = " ";
        templateBraceDepths.push(0);
        i++;
        state = "normal";
      } else if (ch !== "\n") {
        chars[i] = " ";
      }
      continue;
    }

    if (ch === "/" && next === "/") {
      chars[i] = chars[i + 1] = " ";
      i++;
      state = "line-comment";
    } else if (ch === "/" && next === "*") {
      chars[i] = chars[i + 1] = " ";
      i++;
      state = "block-comment";
    } else if (ch === "'" || ch === '"') {
      chars[i] = " ";
      quote = ch;
      state = "string";
    } else if (ch === "`") {
      chars[i] = " ";
      state = "template";
    } else if (ch === "{" && templateBraceDepths.length > 0) {
      templateBraceDepths[templateBraceDepths.length - 1]++;
    } else if (ch === "}" && templateBraceDepths.length > 0) {
      if (templateBraceDepths[templateBraceDepths.length - 1] === 0) {
        templateBraceDepths.pop();
        chars[i] = " ";
        state = "template";
      } else {
        templateBraceDepths[templateBraceDepths.length - 1]--;
      }
    }
  }
  return chars.join("");
}

function matchDelim(str, start, openCh, closeCh) {
  let depth = 0;
  for (let i = start; i < str.length; i++) {
    if (str[i] === openCh) depth++;
    else if (str[i] === closeCh) {
      depth--;
      if (depth === 0) return i;
    }
  }
  return str.length - 1;
}

function lineAt(source, offset) {
  let line = 1;
  for (let i = 0; i < offset; i++) {
    if (source[i] === "\n") line++;
  }
  return line;
}

export function findBrowserTestPatternViolations(source, file = "fixture.test.mjs") {
  const violations = [];
  const noComments = stripComments(source);
  const masked = maskCode(source);
  const lines = source.split("\n");

  // Rule 1: no-networkidle
  NETWORKIDLE_RE.lastIndex = 0;
  let match;
  while ((match = NETWORKIDLE_RE.exec(noComments)) !== null) {
    const line = lineAt(source, match.index);
    violations.push({
      rule: "no-networkidle",
      file,
      line,
      snippet: (lines[line - 1] || "").trim().slice(0, 120),
    });
  }

  // Rule 2: no-loop-context-leak (direct newContext / openDemoPage / openLogs in a loop
  // without closing per iteration, or deferring close to t.after).
  const loopRe = /\b(?:for\s*(?:await\s*)?|while\s*)\(/g;
  while ((match = loopRe.exec(masked)) !== null) {
    const lparen = masked.indexOf("(", match.index);
    const rparen = matchDelim(masked, lparen, "(", ")");
    let pos = rparen + 1;
    while (pos < masked.length && /\s/.test(masked[pos])) pos++;
    if (pos >= masked.length) continue;

    let endBody;
    if (masked[pos] === "{") {
      endBody = matchDelim(masked, pos, "{", "}");
    } else {
      const semi = masked.indexOf(";", pos);
      const brace = masked.indexOf("{", pos);
      if (brace !== -1 && (semi === -1 || brace < semi)) {
        endBody = matchDelim(masked, brace, "{", "}");
      } else {
        endBody = semi !== -1 ? semi : pos;
      }
    }
    const body = masked.slice(pos, endBody + 1);
    if (!DIRECT_CTX_OPEN_RE.test(body)) continue;

    // Top-level test registration loops (`for (...) { test(...); }`) run each test with its own lifecycle.
    if (/\b(?:test|describe|it)\s*\(/.test(body) && !/\bawait\s+\w+\.test\b/.test(body)) continue;
    // Sequential subtests (`await t.test(..., async (st) => ...)`) that register cleanup on `st` close per subtest.
    const subtestMatch = body.match(/\bawait\s+\w+\.test\s*\([^)]*async\s*\(\s*(\w+)\s*\)/);
    if (subtestMatch) {
      const stVar = subtestMatch[1];
      if (!new RegExp(`\\b(?!${stVar}\\b)\\w+\\.after\\s*\\([^;\\n]*?close`).test(body)) continue;
    }

    const rawBody = noComments.slice(pos, endBody + 1);
    const { hasTafterClose, stripped } = splitTafterCalls(body, rawBody);
    const hasInlineClose = INLINE_CLOSE_RE.test(stripped);

    if (hasTafterClose || !hasInlineClose) {
      const line = lineAt(source, match.index);
      violations.push({
        rule: "no-loop-context-leak",
        file,
        line,
        snippet: (lines[line - 1] || "").trim().slice(0, 120),
      });
    }
  }

  return violations;
}

export function withoutBaseline(violations, baseline) {
  const remaining = new Map();
  for (const [rule, files] of Object.entries(baseline || {})) {
    for (const [file, count] of Object.entries(files || {})) {
      remaining.set(`${rule}\0${file}`, count);
    }
  }
  return violations.filter((item) => {
    const key = `${item.rule}\0${item.file}`;
    const count = remaining.get(key) || 0;
    if (count === 0) return true;
    remaining.set(key, count - 1);
    return false;
  });
}

export function buildBaseline(violations) {
  const baseline = { "no-networkidle": {}, "no-loop-context-leak": {} };
  for (const item of violations) {
    baseline[item.rule] ||= {};
    baseline[item.rule][item.file] = (baseline[item.rule][item.file] || 0) + 1;
  }
  for (const rule of Object.keys(baseline)) {
    baseline[rule] = Object.fromEntries(Object.entries(baseline[rule]).sort(([a], [b]) => a.localeCompare(b)));
  }
  return baseline;
}

export function formatViolation(v) {
  if (v.rule === "no-networkidle") {
    return `${v.file}:${v.line}: [no-networkidle] avoid waitUntil: "networkidle" / waitForLoadState("networkidle") — use gotoApp(page, url), reloadApp(page), or openDemoPage(...) from ${HELPER_PATH} (${v.snippet})`;
  }
  return `${v.file}:${v.line}: [no-loop-context-leak] browser context opened in a loop without closing per iteration — use withDemoPage(...) from ${HELPER_PATH} or close the context in try/finally inside the loop (${v.snippet})`;
}

async function collectMjs(dir, root, out) {
  const entries = await readdir(dir, { withFileTypes: true });
  for (const entry of entries.sort((a, b) => a.name.localeCompare(b.name))) {
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) {
      await collectMjs(full, root, out);
    } else if (entry.isFile() && entry.name.endsWith(".mjs")) {
      const rel = path.relative(root, full).split(path.sep).join("/");
      if (!SKIP_FILES.has(rel)) out.push({ full, rel });
    }
  }
}

export async function scanBrowserTestPatterns(root) {
  const files = [];
  await collectMjs(path.join(root, "scripts", "test"), root, files);
  const violations = [];
  for (const { full, rel } of files) {
    const source = await readFile(full, "utf8");
    violations.push(...findBrowserTestPatternViolations(source, rel));
  }
  return { filesScanned: files.length, violations };
}

async function main() {
  const { values } = parseArgs({
    options: {
      help: { type: "boolean", short: "h" },
      "print-baseline": { type: "boolean" },
    },
    allowPositionals: false,
  });
  if (values.help) {
    process.stdout.write(
      "Usage: node scripts/check-browser-test-patterns.mjs [--print-baseline]\n\n" +
      "Reject new networkidle waits and direct loop context leaks in scripts/test/**/*.mjs.\n",
    );
    return;
  }
  const root = fileURLToPath(new URL("../", import.meta.url));
  const { filesScanned, violations } = await scanBrowserTestPatterns(root);
  if (values["print-baseline"]) {
    process.stdout.write(JSON.stringify(buildBaseline(violations), null, 2) + "\n");
    return;
  }
  const baselinePath = path.join(root, "scripts", "browser-test-patterns-baseline.json");
  const baseline = JSON.parse(await readFile(baselinePath, "utf8"));
  const additions = withoutBaseline(violations, baseline);
  if (additions.length > 0) {
    for (const item of additions) {
      process.stderr.write(formatViolation(item) + "\n");
    }
    throw new Error(`browser-test-patterns: ${additions.length} new violation(s)`);
  }
  process.stdout.write(
    `browser-test-patterns: ok (${filesScanned} files scanned, ${violations.length} baseline, 0 new violations)\n`,
  );
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  try {
    await main();
  } catch (err) {
    process.stderr.write(`${err.message}\n`);
    process.exitCode = 1;
  }
}
