import { readdir, readFile, stat } from "node:fs/promises";
import path from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";
import { parseArgs } from "node:util";

const CODE_EXTS = new Set([".go", ".js", ".mjs", ".css", ".kt", ".swift", ".py"]);
const SKIP_DIRS = new Set([".git", ".claude", "bin", "dist", "docs", "node_modules", "testdata", "vendor"]);
const INTERNAL_ID_RE = /#t\d{5,}\b/g;
const READ_CONCURRENCY = 64;

function extractPythonComments(source) {
  const comments = [];
  let state = "normal"; // normal | string | triple | comment
  let quote = "";
  let lineNo = 1;
  let spanStart = 0;

  for (let i = 0; i < source.length; i++) {
    const ch = source[i];
    const next = source[i + 1];

    if (state === "comment") {
      if (ch === "\n") {
        comments.push({ line: lineNo, text: source.slice(spanStart, i) });
        state = "normal";
        lineNo++;
      }
      continue;
    }
    if (state === "triple") {
      if (ch === "\\" && next !== undefined) {
        if (next === "\n") lineNo++;
        i++;
        continue;
      }
      if (ch === "\n") {
        lineNo++;
        continue;
      }
      if (ch === quote && source[i + 1] === quote && source[i + 2] === quote) {
        i += 2;
        state = "normal";
      }
      continue;
    }
    if (state === "string") {
      if (ch === "\\" && next !== undefined) {
        if (next === "\n") lineNo++;
        i++;
        continue;
      }
      if (ch === "\n") {
        state = "normal";
        lineNo++;
        continue;
      }
      if (ch === quote) state = "normal";
      continue;
    }

    if (ch === "\n") {
      lineNo++;
    } else if (ch === "#") {
      state = "comment";
      spanStart = i;
    } else if (ch === "'" || ch === '"') {
      if (source[i + 1] === ch && source[i + 2] === ch) {
        state = "triple";
        quote = ch;
        i += 2;
      } else {
        state = "string";
        quote = ch;
      }
    }
  }
  if (state === "comment") {
    comments.push({ line: lineNo, text: source.slice(spanStart) });
  }
  return comments;
}

// Extract comment spans (preserving line numbers) for C-style and Python source files.
export function extractComments(source, ext) {
  if (ext === ".py") return extractPythonComments(source);

  const comments = [];
  let state = "normal"; // normal | line-comment | block-comment | string | triple | template
  let quote = "";
  let lineNo = 1;
  let spanStart = 0;
  let spanLine = 1;
  const allowBacktick = ext === ".js" || ext === ".mjs" || ext === ".go";
  const isJsTemplate = ext === ".js" || ext === ".mjs";
  const allowTripleQuote = ext === ".kt" || ext === ".swift";
  const tripleHasEscape = ext === ".swift";
  const templateBraceDepths = [];

  for (let i = 0; i < source.length; i++) {
    const ch = source[i];
    const next = source[i + 1];

    if (state === "line-comment") {
      if (ch === "\n") {
        comments.push({ line: spanLine, text: source.slice(spanStart, i) });
        state = "normal";
        lineNo++;
      }
      continue;
    }
    if (state === "block-comment") {
      if (ch === "\n") {
        comments.push({ line: spanLine, text: source.slice(spanStart, i) });
        spanStart = i + 1;
        spanLine = lineNo + 1;
        lineNo++;
      } else if (ch === "*" && next === "/") {
        comments.push({ line: spanLine, text: source.slice(spanStart, i + 2) });
        i++;
        state = "normal";
      }
      continue;
    }
    if (state === "triple") {
      if (tripleHasEscape && ch === "\\" && next !== undefined) {
        if (next === "\n") lineNo++;
        i++;
        continue;
      }
      if (ch === "\n") {
        lineNo++;
        continue;
      }
      if (ch === '"' && source[i + 1] === '"' && source[i + 2] === '"') {
        i += 2;
        state = "normal";
      }
      continue;
    }
    if (state === "template") {
      if (ch === "\\" && next !== undefined) {
        if (next === "\n") lineNo++;
        i++;
        continue;
      }
      if (ch === "\n") {
        lineNo++;
        continue;
      }
      if (ch === "`") {
        state = "normal";
      } else if (ch === "$" && next === "{") {
        templateBraceDepths.push(0);
        i++;
        state = "normal";
      }
      continue;
    }
    if (state === "string") {
      if (ch === "\\" && quote !== "`" && next !== undefined) {
        if (next === "\n") lineNo++;
        i++;
        continue;
      }
      if (ch === "\n") {
        if (quote !== "`") state = "normal";
        lineNo++;
        continue;
      }
      if (ch === quote) state = "normal";
      continue;
    }

    if (ch === "\n") {
      lineNo++;
    } else if (ch === "/" && next === "/" && ext !== ".css") {
      state = "line-comment";
      spanStart = i;
      spanLine = lineNo;
      i++;
    } else if (ch === "/" && next === "*") {
      state = "block-comment";
      spanStart = i;
      spanLine = lineNo;
      i++;
    } else if (allowTripleQuote && ch === '"' && source[i + 1] === '"' && source[i + 2] === '"') {
      state = "triple";
      i += 2;
    } else if (isJsTemplate && ch === "`") {
      state = "template";
    } else if (ch === '"' || ch === "'" || (ch === "`" && allowBacktick)) {
      state = "string";
      quote = ch;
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
  if (state === "line-comment" || state === "block-comment") {
    comments.push({ line: spanLine, text: source.slice(spanStart) });
  }
  return comments;
}

export function findInternalTicketComments(source, file = "fixture.js") {
  const ext = path.extname(file);
  const violations = [];
  for (const comment of extractComments(source, ext)) {
    const ids = [...new Set([...comment.text.matchAll(INTERNAL_ID_RE)].map((m) => m[0]))];
    if (ids.length > 0) {
      violations.push({
        file,
        line: comment.line,
        ids,
        snippet: comment.text.trim().slice(0, 120),
      });
    }
  }
  return violations;
}

export function formatViolation(v) {
  return `${v.file}:${v.line}: [no-internal-ticket-comments] internal message ID (${v.ids.join(", ")}) in public-repo comment — describe the behavior or invariant directly instead (see REVIEW.md)`;
}

async function collectFiles(dir, root, out) {
  const entries = await readdir(dir, { withFileTypes: true });
  for (const entry of entries.sort((a, b) => a.name.localeCompare(b.name))) {
    if (entry.isDirectory()) {
      if (SKIP_DIRS.has(entry.name)) continue;
      await collectFiles(path.join(dir, entry.name), root, out);
    } else if (entry.isFile()) {
      const ext = path.extname(entry.name);
      if (!CODE_EXTS.has(ext)) continue;
      const full = path.join(dir, entry.name);
      const rel = path.relative(root, full).split(path.sep).join("/");
      if (rel.startsWith("web/vendor/")) continue;
      out.push({ full, rel });
    }
  }
}

export async function scanPublicComments(target) {
  const st = await stat(target);
  if (st.isFile()) {
    const source = await readFile(target, "utf8");
    return { scanned: 1, violations: findInternalTicketComments(source, path.basename(target)) };
  }
  const files = [];
  await collectFiles(target, target, files);
  const violations = [];
  for (let i = 0; i < files.length; i += READ_CONCURRENCY) {
    const chunk = files.slice(i, i + READ_CONCURRENCY);
    const hits = await Promise.all(
      chunk.map(async (f) => {
        const source = await readFile(f.full, "utf8");
        // Fast path: skip comment lexing when the file has no #t prefix at all.
        if (!source.includes("#t")) return [];
        return findInternalTicketComments(source, f.rel);
      }),
    );
    for (const list of hits) violations.push(...list);
  }
  return { scanned: files.length, violations };
}

async function main() {
  const { values, positionals } = parseArgs({
    args: process.argv.slice(2),
    options: { help: { type: "boolean", short: "h" } },
    allowPositionals: true,
  });
  if (values.help) {
    process.stdout.write("Usage: node scripts/check-public-comments.mjs [repo-root-or-file]\n\nReject internal #tNNNNN message IDs in public-repo source and test comments.\n");
    return;
  }
  const root = positionals[0] || fileURLToPath(new URL("../", import.meta.url));
  const { scanned, violations } = await scanPublicComments(root);
  for (const v of violations) {
    process.stderr.write(`${formatViolation(v)}\n  ${v.snippet}\n`);
  }
  if (violations.length > 0) {
    throw new Error(`public-comments: ${violations.length} violation(s) in ${scanned} file(s)`);
  }
  process.stdout.write(`public-comments: ok (0 violations in ${scanned} file(s))\n`);
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  try {
    await main();
  } catch (error) {
    process.stderr.write(`${error.message}\n`);
    process.exitCode = 1;
  }
}
