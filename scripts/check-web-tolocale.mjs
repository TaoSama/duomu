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

function braceDepthAndEnclosingBlock(masked, offset) {
  const openBraces = [];
  for (let i = 0; i < offset; i++) {
    const ch = masked[i];
    if (ch === "{") openBraces.push(i);
    else if (ch === "}" && openBraces.length > 0) openBraces.pop();
  }
  const depth = openBraces.length;
  const blockStart = depth > 0 ? openBraces[depth - 1] : 0;
  const blockEnd = depth > 0 ? findMatching(masked, blockStart, "{", "}") : masked.length;
  return { depth, blockStart, blockEnd: blockEnd === -1 ? masked.length : blockEnd };
}

function isExplicitDateReceiver(prefix) {
  return /new\s+Date\s*\([^)]*\)\s*$/.test(prefix);
}

function escapeRegExp(s) {
  return s.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

function isLocalFormatterCached(tail, name) {
  const id = escapeRegExp(name);
  // Stored in a Map/cache, assigned to a property/slot, or returned from a factory.
  if (new RegExp(`\\.set\\s*\\([^;\\n]*\\b${id}\\b`).test(tail)) return true;
  if (new RegExp(`(?:\\.|\\])\\s*=\\s*${id}\\b`).test(tail)) return true;
  if (new RegExp(`\\breturn\\s+${id}\\b`).test(tail)) return true;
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

  // 2. Per-call `new Intl.*Format(...)` built and used immediately or in an uncached nested local.
  const intlRe = /\bnew\s+Intl\.(DateTimeFormat|NumberFormat|RelativeTimeFormat|ListFormat)\s*\(/g;
  for (const match of masked.matchAll(intlRe)) {
    const ctor = `new Intl.${match[1]}`;
    const openParen = match.index + match[0].length - 1;
    const closeParen = findMatching(masked, openParen, "(", ")");
    const after = closeParen === -1 ? "" : masked.slice(closeParen + 1);

    // Chained `.format(...)` / `.formatToParts(...)` / `.formatRange(...)` is never cached.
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

    // Ignore `.resolvedOptions()` timezone probes.
    if (/^\s*\.\s*resolvedOptions\s*\(/.test(after)) continue;

    // Local `const/let/var fmt = new Intl.*Format(...)` inside a nested function/block without caching.
    const { depth, blockEnd } = braceDepthAndEnclosingBlock(masked, match.index);
    if (depth >= 2) {
      const before = masked.slice(Math.max(0, match.index - 60), match.index);
      const decl = before.match(/\b(?:const|let|var)\s+([A-Za-z_$][\w$]*)\s*=\s*$/);
      if (decl && closeParen !== -1) {
        const tail = masked.slice(closeParen + 1, blockEnd);
        if (!isLocalFormatterCached(tail, decl[1])) {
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
