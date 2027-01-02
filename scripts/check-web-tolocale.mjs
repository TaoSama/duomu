import { readdir, readFile, stat } from "node:fs/promises";
import path from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";
import { parseArgs } from "node:util";

// Mask comments, string interiors, and template literal static segments while
// preserving line breaks, quotes, and ${...} template expressions.
export function maskJs(source) {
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
        continue;
      }
      if (ch === "\\" && next !== undefined) {
        if (next !== "\n") {
          chars[i] = "x";
          chars[i + 1] = "x";
        }
        i++;
      } else if (ch === quote) {
        state = "normal";
      } else {
        chars[i] = "x";
      }
      continue;
    }
    if (state === "template") {
      if (ch === "\\" && next !== undefined) {
        if (next !== "\n") {
          chars[i] = "x";
          chars[i + 1] = "x";
        }
        i++;
      } else if (ch === "`") {
        state = "normal";
      } else if (ch === "$" && next === "{") {
        templateBraceDepths.push(0);
        i++;
        state = "normal";
      } else if (ch !== "\n") {
        chars[i] = "x";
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

function lineIndex(source) {
  const starts = [0];
  for (let i = 0; i < source.length; i++) {
    if (source[i] === "\n") starts.push(i + 1);
  }
  return (offset) => {
    let low = 0;
    let high = starts.length;
    while (low + 1 < high) {
      const mid = (low + high) >> 1;
      if (starts[mid] <= offset) low = mid;
      else high = mid;
    }
    return low + 1;
  };
}

function findMatching(source, openIndex, openChar, closeChar) {
  let depth = 0;
  for (let i = openIndex; i < source.length; i++) {
    const ch = source[i];
    if (ch === openChar) depth++;
    else if (ch === closeChar) {
      depth--;
      if (depth === 0) return i;
    }
  }
  return -1;
}

const CONTROL_KEYWORDS = new Set(["if", "for", "while", "switch", "with", "catch"]);

function findMatchingBack(source, closeIndex, openChar, closeChar) {
  let depth = 0;
  for (let i = closeIndex; i >= 0; i--) {
    const ch = source[i];
    if (ch === closeChar) depth++;
    else if (ch === openChar) {
      depth--;
      if (depth === 0) return i;
    }
  }
  return -1;
}

function isOneShotBlock(masked, braceEnd, headStart) {
  const after = braceEnd === -1 ? "" : masked.slice(braceEnd + 1, braceEnd + 24);
  if (/^\s*(?:\)\s*\(|\(\s*\))/.test(after)) return true;
  const before = masked.slice(Math.max(0, headStart - 40), headStart);
  if (/\bduomuApp\s*\.\s*register\s*\(\s*$/.test(before)) return true;
  return false;
}

// Classify `{` at braceStart as a "repeatable" function body, a "oneshot" init
// wrapper (IIFE or duomuApp.register), or null (control block / object literal).
function classifyBrace(masked, braceStart, braceEnd) {
  const before = masked.slice(Math.max(0, braceStart - 160), braceStart).trimEnd();
  if (before.endsWith("=>")) {
    const arrowIdx = masked.lastIndexOf("=>", braceStart);
    let headStart = arrowIdx;
    const preArrow = masked.slice(0, arrowIdx).trimEnd();
    if (preArrow.endsWith(")")) {
      const openParen = findMatchingBack(masked, preArrow.length - 1, "(", ")");
      if (openParen !== -1) headStart = openParen;
    } else {
      const id = preArrow.match(/[A-Za-z_$][\w$]*$/);
      if (id) headStart = preArrow.length - id[0].length;
    }
    const asyncMatch = masked.slice(Math.max(0, headStart - 16), headStart).match(/\basync\s+$/);
    if (asyncMatch) headStart -= asyncMatch[0].length;
    return isOneShotBlock(masked, braceEnd, headStart) ? "oneshot" : "repeatable";
  }
  if (before.endsWith(")")) {
    const closeParen = masked.lastIndexOf(")", braceStart);
    const openParen = findMatchingBack(masked, closeParen, "(", ")");
    if (openParen === -1) return null;
    const preParenRaw = masked.slice(Math.max(0, openParen - 80), openParen);
    const fnMatch = preParenRaw.match(/(?:\basync\s+)?\bfunction\s*\*?(?:\s+[A-Za-z_$][\w$]*)?\s*$/);
    if (fnMatch) {
      const headStart = openParen - fnMatch[0].length;
      return isOneShotBlock(masked, braceEnd, headStart) ? "oneshot" : "repeatable";
    }
    const idMatch = preParenRaw.trimEnd().match(/(?:^|[^.\w$])([A-Za-z_$][\w$]*)$/);
    if (idMatch && !CONTROL_KEYWORDS.has(idMatch[1])) return "repeatable";
  }
  return null;
}

function isInsideExpressionArrow(masked, offset, stopAt) {
  let paren = 0;
  let bracket = 0;
  let brace = 0;
  for (let i = offset - 1; i >= stopAt; i--) {
    const ch = masked[i];
    if (ch === ")") { paren++; continue; }
    if (ch === "(") { if (paren > 0) paren--; continue; }
    if (ch === "]") { bracket++; continue; }
    if (ch === "[") { if (bracket > 0) bracket--; continue; }
    if (ch === "}") { brace++; continue; }
    if (ch === "{") { if (brace > 0) brace--; continue; }
    if (paren > 0 || bracket > 0 || brace > 0) continue;

    if (ch === ";") return false;
    if (ch === ">" && i > stopAt && masked[i - 1] === "=") {
      return !masked.slice(i + 1, offset).trimStart().startsWith("{");
    }
    if (/[A-Za-z_$]/.test(ch) && (i + 1 === offset || !/[\w$]/.test(masked[i + 1]))) {
      let start = i;
      while (start > stopAt && /[\w$]/.test(masked[start - 1])) start--;
      const word = masked.slice(start, i + 1);
      if (word === "const" || word === "let" || word === "var") return false;
      i = start;
    }
  }
  return false;
}

function enclosingRepeatableFunction(masked, offset) {
  const openBraces = [];
  for (let i = 0; i < offset; i++) {
    const ch = masked[i];
    if (ch === "{") openBraces.push(i);
    else if (ch === "}" && openBraces.length > 0) openBraces.pop();
  }
  let exprStop = 0;
  for (let i = openBraces.length - 1; i >= 0; i--) {
    const start = openBraces[i];
    const end = findMatching(masked, start, "{", "}");
    const kind = classifyBrace(masked, start, end);
    if (kind === "repeatable") {
      return { kind: "block", start, end: end === -1 ? masked.length : end };
    }
    if (kind === "oneshot" && exprStop === 0) exprStop = start + 1;
  }
  if (isInsideExpressionArrow(masked, offset, exprStop)) {
    return { kind: "expr-arrow" };
  }
  return null;
}

function isExplicitDateReceiver(prefix) {
  return /new\s+Date\s*\([^)]*\)\s*$/.test(prefix);
}

function escapeRegExp(s) {
  return s.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

function isLocalFormatterCached(tail, name) {
  const id = escapeRegExp(name);
  // Stored in a Map/cache, assigned to a property/slot, or returned as the
  // formatter object itself (not `obj.x = fmt.format(...)` or `return fmt.format(...)`).
  if (new RegExp(`\\.set\\s*\\([^;\\n]*,\\s*${id}\\s*\\)`).test(tail)) return true;
  if (new RegExp(`(?:\\.[A-Za-z_$][\\w$]*|\\])\\s*=\\s*${id}\\s*(?:;|,|\\)|\\}|\\r?\\n|$)`).test(tail)) return true;
  if (new RegExp(`\\breturn\\s*\\(?\\s*${id}\\s*\\)?\\s*(?:;|\\}|\\r?\\n|$)`).test(tail)) return true;
  return false;
}

export function findPerCallToLocale(source, file = "fixture.js") {
  const masked = maskJs(source);
  const lineAt = lineIndex(source);
  const rawLines = source.split("\n");
  const violations = [];

  // 1. Per-call Date/Number .toLocale*String() allocations.
  const toLocaleRe = /\.\s*(toLocale(?:Time|Date)?String)\s*\(/g;
  for (const match of masked.matchAll(toLocaleRe)) {
    const method = match[1];
    const openParen = match.index + match[0].length - 1;
    let flagged = method !== "toLocaleString";
    if (!flagged) {
      const closeParen = findMatching(masked, openParen, "(", ")");
      const args = closeParen === -1 ? masked.slice(openParen + 1) : masked.slice(openParen + 1, closeParen);
      const hasArgs = args.trim().length > 0;
      const prefix = masked.slice(Math.max(0, match.index - 120), match.index);
      flagged = hasArgs || isExplicitDateReceiver(prefix);
    }
    if (!flagged) continue;
    const line = lineAt(match.index);
    violations.push({
      file,
      line,
      method,
      snippet: (rawLines[line - 1] || "").trim().slice(0, 120),
    });
  }

  // 2. Per-call `new Intl.*Format(...)` inside repeatable functions.
  const intlRe = /\bnew\s+Intl\.(DateTimeFormat|NumberFormat|RelativeTimeFormat|ListFormat)\s*\(/g;
  for (const match of masked.matchAll(intlRe)) {
    const ctor = `new Intl.${match[1]}`;
    const openParen = match.index + match[0].length - 1;
    const closeParen = findMatching(masked, openParen, "(", ")");
    const after = closeParen === -1 ? "" : masked.slice(closeParen + 1);

    // Ignore `.resolvedOptions()` timezone/locale probes.
    if (/^\s*\.\s*resolvedOptions\s*\(/.test(after)) continue;

    const fn = enclosingRepeatableFunction(masked, match.index);
    if (!fn) continue;

    // Chained `.format*(...)` inside a repeatable function is never cached.
    if (/^\s*\.\s*format(?:ToParts|Range|RangeToParts)?\s*\(/.test(after)) {
      const line = lineAt(match.index);
      violations.push({
        file,
        line,
        method: ctor,
        snippet: (rawLines[line - 1] || "").trim().slice(0, 120),
      });
      continue;
    }

    // Expression-body arrow without `.format*(...)` returns the formatter itself.
    if (fn.kind === "expr-arrow") continue;

    const before = masked.slice(fn.start + 1, match.index);
    if (/\breturn\s*\(?$/.test(before)) continue;
    if (/\.set\s*\([^;{}]*,\s*$/.test(before)) continue;
    if (/(?:\.[A-Za-z_$][\w$]*|\])\s*=\s*\(?$/.test(before)) continue;

    const tail = closeParen === -1 ? "" : masked.slice(closeParen + 1, fn.end);
    const decl = before.match(/\b(?:const|let|var)\s+([A-Za-z_$][\w$]*)\s*=\s*$/);
    if (decl) {
      if (!isLocalFormatterCached(tail, decl[1])) {
        const line = lineAt(match.index);
        violations.push({
          file,
          line,
          method: ctor,
          snippet: (rawLines[line - 1] || "").trim().slice(0, 120),
        });
      }
      continue;
    }

    const assign = before.match(/(?:^|[^\w$.])([A-Za-z_$][\w$]*)\s*=\s*$/);
    if (assign) {
      const id = escapeRegExp(assign[1]);
      const declaredLocally = new RegExp(`\\b(?:const|let|var)\\s+(?:[^;=\\n]*,\\s*)?${id}\\b`).test(before);
      if (declaredLocally && !isLocalFormatterCached(tail, assign[1])) {
        const line = lineAt(match.index);
        violations.push({
          file,
          line,
          method: ctor,
          snippet: (rawLines[line - 1] || "").trim().slice(0, 120),
        });
      }
    }
  }

  violations.sort((a, b) => a.line - b.line);
  return violations;
}

export function formatViolation(v) {
  return `${v.file}:${v.line}: [no-per-call-tolocale] ${v.method}() allocates an Intl formatter per call and risks 12h/locale drift — reuse shared.hhmm / shared.fullTime / shared.sepTime / shared.calendarDate or a module-level cached Intl.DateTimeFormat / Intl.NumberFormat (see docs/pitfall/web-latency.md)`;
}

export async function scanWebToLocale(target) {
  const st = await stat(target);
  if (st.isFile()) {
    const source = await readFile(target, "utf8");
    return { scanned: 1, violations: findPerCallToLocale(source, path.basename(target)) };
  }
  const webDir = path.join(target, "web");
  const entries = (await readdir(webDir, { withFileTypes: true }))
    .filter((e) => e.isFile() && e.name.endsWith(".js") && !e.name.startsWith("i18n"))
    .sort((a, b) => a.name.localeCompare(b.name));

  const perFile = await Promise.all(
    entries.map(async (entry) => {
      const file = `web/${entry.name}`;
      const source = await readFile(path.join(webDir, entry.name), "utf8");
      return findPerCallToLocale(source, file);
    }),
  );
  return { scanned: entries.length, violations: perFile.flat() };
}

async function main() {
  const { values, positionals } = parseArgs({
    args: process.argv.slice(2),
    options: { help: { type: "boolean", short: "h" } },
    allowPositionals: true,
  });
  if (values.help) {
    process.stdout.write("Usage: node scripts/check-web-tolocale.mjs [repo-root-or-file]\n\nReject per-call toLocale*String and uncached new Intl.*Format allocations in web/*.js.\n");
    return;
  }
  const root = positionals[0] || fileURLToPath(new URL("../", import.meta.url));
  const { scanned, violations } = await scanWebToLocale(root);
  for (const v of violations) {
    process.stderr.write(`${formatViolation(v)}\n  ${v.snippet}\n`);
  }
  if (violations.length > 0) {
    throw new Error(`web-tolocale: ${violations.length} violation(s) in ${scanned} JS file(s)`);
  }
  process.stdout.write(`web-tolocale: ok (0 violations in ${scanned} JS file(s))\n`);
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  try {
    await main();
  } catch (error) {
    process.stderr.write(`${error.message}\n`);
    process.exitCode = 1;
  }
}
