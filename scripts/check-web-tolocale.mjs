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

function findMatchingParen(source, openIndex) {
  let depth = 0;
  for (let i = openIndex; i < source.length; i++) {
    const ch = source[i];
    if (ch === "(") depth++;
    else if (ch === ")") {
      depth--;
      if (depth === 0) return i;
    }
  }
  return -1;
}

function isDateReceiver(prefix) {
  const trimmed = prefix.trimEnd();
  if (/new\s+Date\s*\([^)]*\)$/.test(trimmed)) return true;
  if (/(?:^|[^\w$])(?:at|date|d|when|ts|time)$/i.test(trimmed)) return true;
  return false;
}

export function findPerCallToLocale(source, file = "fixture.js") {
  const masked = maskJs(source);
  const lineAt = lineIndex(source);
  const rawLines = source.split("\n");
  const violations = [];
  const callRe = /\.\s*(toLocale(?:Time|Date)?String)\s*\(/g;

  for (const match of masked.matchAll(callRe)) {
    const method = match[1];
    const openParen = match.index + match[0].length - 1;
    let flagged = method !== "toLocaleString";
    if (!flagged) {
      const closeParen = findMatchingParen(masked, openParen);
      const args = closeParen === -1 ? masked.slice(openParen + 1) : masked.slice(openParen + 1, closeParen);
      const hasArgs = args.trim().length > 0;
      const prefix = masked.slice(Math.max(0, match.index - 120), match.index);
      flagged = hasArgs || isDateReceiver(prefix);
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
    process.stdout.write("Usage: node scripts/check-web-tolocale.mjs [repo-root-or-file]\n\nReject per-call toLocale*String formatter allocations in web/*.js.\n");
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
