import { readdir, readFile } from "node:fs/promises";
import path from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";
import { parseArgs } from "node:util";
import {
  applyControlExemptions,
  scanWebControlSizes,
} from "./check-design-system-controls.mjs";

const SIZE_PROPERTIES = new Set([
  "height",
  "min-height",
  "width",
  "min-width",
  "block-size",
  "min-block-size",
  "inline-size",
  "min-inline-size",
]);
const VIEWPORT_HEIGHT_PROPERTIES = new Set([
  "height",
  "min-height",
  "max-height",
  "block-size",
  "min-block-size",
  "max-block-size",
  "flex",
  "flex-basis",
  "grid",
  "grid-template",
  "grid-template-rows",
  "grid-auto-rows",
]);
const TOUCH_SIZE = /\b44px\b/i;
const MOBILE_MAX_WIDTH_PX = 760;
const SELECT_CHEVRON_MIN_PADDING_PX = 24;
const SELECT_RIGHT_PADDING_PROPERTIES = new Set(["padding-inline", "padding-right", "padding-inline-end"]);
// Pre-existing compact toolbar <select data-native> filters (settings/dialog selects must use .pick).
const NATIVE_SELECT_ALLOWLIST = new Set([
  "web/inbox-docs.js",
  "web/inbox-github.js",
]);

// Preserve offsets while hiding comments and strings from the block parser.
export function maskCss(source) {
  const chars = source.split("");
  let state = "normal";
  let quote = "";
  for (let i = 0; i < chars.length; i++) {
    const char = chars[i];
    const next = chars[i + 1];
    if (state === "comment") {
      if (char === "*" && next === "/") {
        chars[i] = chars[i + 1] = " ";
        i++;
        state = "normal";
      } else if (char !== "\n") {
        chars[i] = " ";
      }
      continue;
    }
    if (state === "string") {
      if (char !== "\n") chars[i] = " ";
      if (char === "\\" && next !== undefined) {
        if (next !== "\n") chars[i + 1] = " ";
        i++;
      } else if (char === quote) {
        state = "normal";
      }
      continue;
    }
    if (char === "/" && next === "*") {
      chars[i] = chars[i + 1] = " ";
      i++;
      state = "comment";
    } else if (char === '"' || char === "'") {
      chars[i] = " ";
      quote = char;
      state = "string";
    }
  }
  return chars.join("");
}

function splitMediaQueries(query) {
  const parts = [];
  let start = 0;
  let depth = 0;
  for (let i = 0; i < query.length; i++) {
    if (query[i] === "(") depth++;
    if (query[i] === ")") depth--;
    if (query[i] === "," && depth === 0) {
      parts.push(query.slice(start, i));
      start = i + 1;
    }
  }
  parts.push(query.slice(start));
  return parts;
}

export function isTouchMediaQuery(query) {
  return splitMediaQueries(query).every((part) => {
    const branch = part.trim().toLowerCase();
    if (!branch || /\b(?:not|or)\b/.test(branch)) return false;
    if (/\(\s*pointer\s*:\s*coarse\s*\)/.test(branch)) return true;
    const width = branch.match(/\(\s*max-width\s*:\s*(\d+(?:\.\d+)?)px\s*\)/);
    return width !== null && Number(width[1]) <= MOBILE_MAX_WIDTH_PX;
  });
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
      const middle = (low + high) >> 1;
      if (starts[middle] <= offset) low = middle;
      else high = middle;
    }
    return low + 1;
  };
}

export function findDesktopTouchSizes(source, file = "fixture.css") {
  const masked = maskCss(source);
  const lineAt = lineIndex(source);
  const violations = [];

  function inspectDeclaration(start, end, context, touchMedia) {
    if (touchMedia) return;
    const statement = masked.slice(start, end);
    const leading = statement.match(/^\s*/)[0].length;
    const match = statement.slice(leading).match(/^([a-zA-Z-]+)\s*:\s*([\s\S]*?)\s*$/);
    if (!match) return;
    const property = match[1].toLowerCase();
    const value = match[2].trim().replace(/\s+/g, " ");
    if (!SIZE_PROPERTIES.has(property) || !TOUCH_SIZE.test(value)) return;
    violations.push({
      file,
      line: lineAt(start + leading),
      context: context.join(" > ") || "<root>",
      property,
      value,
    });
  }

  function scanBlock(start, context, touchMedia, expectsClose) {
    let statementStart = start;
    let parentheses = 0;
    let brackets = 0;
    for (let i = start; i < masked.length; i++) {
      const char = masked[i];
      if (char === "\\") {
        i++;
        continue;
      }
      if (char === "(") parentheses++;
      else if (char === ")") {
        parentheses--;
        if (parentheses < 0) throw new Error(`${file}:${lineAt(i)}: unmatched closing parenthesis`);
      } else if (char === "[") brackets++;
      else if (char === "]") {
        brackets--;
        if (brackets < 0) throw new Error(`${file}:${lineAt(i)}: unmatched closing bracket`);
      }
      if (parentheses !== 0 || brackets !== 0) continue;

      if (char === "{") {
        const prelude = masked.slice(statementStart, i).trim().replace(/\s+/g, " ");
        const media = prelude.match(/^@media(?=\s|\()([\s\S]+)$/i);
        const childTouchMedia = touchMedia || (media !== null && isTouchMediaQuery(media[1]));
        const close = scanBlock(i + 1, [...context, prelude], childTouchMedia, true);
        i = close;
        statementStart = close + 1;
        parentheses = 0;
        brackets = 0;
      } else if (char === ";") {
        inspectDeclaration(statementStart, i, context, touchMedia);
        statementStart = i + 1;
      } else if (char === "}") {
        if (!expectsClose) throw new Error(`${file}:${lineAt(i)}: unexpected closing brace`);
        inspectDeclaration(statementStart, i, context, touchMedia);
        return i;
      }
    }
    if (parentheses !== 0 || brackets !== 0) {
      throw new Error(`${file}: unclosed parenthesis or bracket in ${context.at(-1) || "<root>"}`);
    }
    if (expectsClose) throw new Error(`${file}: unclosed block: ${context.at(-1) || "<root>"}`);
    inspectDeclaration(statementStart, masked.length, context, touchMedia);
    return masked.length;
  }

  scanBlock(0, [], false, false);
  return violations;
}

function baselineKey(item) {
  return JSON.stringify([item.file, item.context, item.property, item.value]);
}

export function withoutBaseline(violations, baseline) {
  const remaining = new Map();
  for (const [file, entries] of Object.entries(baseline)) {
    if (!Array.isArray(entries)) throw new Error(`Invalid baseline entries for ${file}`);
    for (const entry of entries) {
      if (!Array.isArray(entry) || entry.length !== 4 || !Number.isInteger(entry[3]) || entry[3] < 1) {
        throw new Error(`Invalid baseline entry for ${file}`);
      }
      const [context, property, value, count] = entry;
      const key = baselineKey({ file, context, property, value });
      remaining.set(key, (remaining.get(key) || 0) + count);
    }
  }
  return violations.filter((item) => {
    const key = baselineKey(item);
    const count = remaining.get(key) || 0;
    if (count === 0) return true;
    if (count === 1) remaining.delete(key);
    else remaining.set(key, count - 1);
    return false;
  });
}

export function findClobberedSelectPadding(source, file = "fixture.css") {
  const masked = maskCss(source);
  const lineAt = lineIndex(source);
  const violations = [];

  function inspectDeclaration(start, end, context) {
    const joined = context.join(" > ");
    if (!/select\[data-native\]/i.test(joined)) return;
    const statement = masked.slice(start, end);
    const leading = statement.match(/^\s*/)[0].length;
    const match = statement.slice(leading).match(/^([a-zA-Z-]+)\s*:\s*([\s\S]*?)\s*$/);
    if (!match) return;
    const property = match[1].toLowerCase();
    if (!SELECT_RIGHT_PADDING_PROPERTIES.has(property)) return;
    const value = match[2].trim().replace(/\s+/g, " ");
    const tokens = value.split(/\s+/);
    const endToken = property === "padding-inline" && tokens.length >= 2 ? tokens[1] : tokens[0];
    const px = endToken.match(/^(\d+(?:\.\d+)?)px$/i);
    if (!px || Number(px[1]) >= SELECT_CHEVRON_MIN_PADDING_PX) return;
    violations.push({ file, line: lineAt(start + leading), context: joined, property, value });
  }

  function scanBlock(start, context, expectsClose) {
    let statementStart = start;
    let parentheses = 0;
    let brackets = 0;
    for (let i = start; i < masked.length; i++) {
      const char = masked[i];
      if (char === "\\") { i++; continue; }
      if (char === "(") parentheses++;
      else if (char === ")" && parentheses > 0) parentheses--;
      else if (char === "[") brackets++;
      else if (char === "]" && brackets > 0) brackets--;
      if (parentheses !== 0 || brackets !== 0) continue;
      if (char === "{") {
        const prelude = masked.slice(statementStart, i).trim().replace(/\s+/g, " ");
        const close = scanBlock(i + 1, [...context, prelude], true);
        i = close;
        statementStart = close + 1;
        parentheses = 0;
        brackets = 0;
      } else if (char === ";") {
        inspectDeclaration(statementStart, i, context);
        statementStart = i + 1;
      } else if (char === "}") {
        if (!expectsClose) throw new Error(`${file}:${lineAt(i)}: unexpected closing brace`);
        inspectDeclaration(statementStart, i, context);
        return i;
      }
    }
    inspectDeclaration(statementStart, masked.length, context);
    return masked.length;
  }

  scanBlock(0, [], false);
  return violations;
}

export function findBareViewportHeights(source, file = "fixture.css") {
  const masked = maskCss(source);
  const lineAt = lineIndex(source);
  const violations = [];

  function inspectDeclaration(start, end, context) {
    const statement = masked.slice(start, end);
    const leading = statement.match(/^\s*/)[0].length;
    const match = statement.slice(leading).match(/^([a-zA-Z-]+)\s*:\s*([\s\S]*?)\s*$/);
    if (!match) return;
    const property = match[1].toLowerCase();
    const isCustomHeightVar = property.startsWith("--") && property !== "--vh";
    if (!VIEWPORT_HEIGHT_PROPERTIES.has(property) && !isCustomHeightVar) return;
    const value = match[2].trim().replace(/\s+/g, " ");
    // Strip valid var(--vh, 100vh/100dvh) fallbacks and keyboard-lift delta math (100dvh - var(--vh)).
    const stripped = value
      .replace(/\bvar\(\s*--vh\s*,\s*100d?vh\s*\)/gi, "var(--vh)")
      .replace(/\b100d?vh\s*-\s*var\(\s*--vh(?:\s*,\s*100d?vh)?\s*\)/gi, "0px");
    if (!/\b100d?vh\b/i.test(stripped)) return;
    violations.push({
      file,
      line: lineAt(start + leading),
      context: context.join(" > ") || "<root>",
      property,
      value,
    });
  }

  function scanBlock(start, context, expectsClose) {
    let statementStart = start;
    let parentheses = 0;
    let brackets = 0;
    for (let i = start; i < masked.length; i++) {
      const char = masked[i];
      if (char === "\\") { i++; continue; }
      if (char === "(") parentheses++;
      else if (char === ")" && parentheses > 0) parentheses--;
      else if (char === "[") brackets++;
      else if (char === "]" && brackets > 0) brackets--;
      if (parentheses !== 0 || brackets !== 0) continue;
      if (char === "{") {
        const prelude = masked.slice(statementStart, i).trim().replace(/\s+/g, " ");
        const close = scanBlock(i + 1, [...context, prelude], true);
        i = close;
        statementStart = close + 1;
        parentheses = 0;
        brackets = 0;
      } else if (char === ";") {
        inspectDeclaration(statementStart, i, context);
        statementStart = i + 1;
      } else if (char === "}") {
        if (!expectsClose) throw new Error(`${file}:${lineAt(i)}: unexpected closing brace`);
        inspectDeclaration(statementStart, i, context);
        return i;
      }
    }
    inspectDeclaration(statementStart, masked.length, context);
    return masked.length;
  }

  scanBlock(0, [], false);
  return violations;
}

export function findDisallowedNativeSelects(source, file = "fixture.js") {
  if (NATIVE_SELECT_ALLOWLIST.has(file) || file === "web/app-pickers.js") return [];
  const violations = [];
  const lines = source.split("\n");
  for (let i = 0; i < lines.length; i++) {
    if (/<select\b[^>]*\bdata-native\b/i.test(lines[i])) {
      violations.push({ file, line: i + 1, snippet: lines[i].trim().slice(0, 100) });
    }
  }
  return violations;
}

export async function scanWebSelectGuards(root) {
  const directory = path.join(root, "web");
  const entries = await readdir(directory, { withFileTypes: true });
  const paddingViolations = [];
  const nativeSelectViolations = [];
  const bareViewportViolations = [];
  for (const entry of entries.sort((a, b) => a.name.localeCompare(b.name))) {
    if (!entry.isFile()) continue;
    const file = `web/${entry.name}`;
    if (entry.name.endsWith(".css")) {
      const source = await readFile(path.join(directory, entry.name), "utf8");
      paddingViolations.push(...findClobberedSelectPadding(source, file));
      bareViewportViolations.push(...findBareViewportHeights(source, file));
    } else if (entry.name.endsWith(".js") || entry.name.endsWith(".html")) {
      const source = await readFile(path.join(directory, entry.name), "utf8");
      nativeSelectViolations.push(...findDisallowedNativeSelects(source, file));
    }
  }
  return { paddingViolations, nativeSelectViolations, bareViewportViolations };
}

export async function scanWebCss(root) {
  const directory = path.join(root, "web");
  const entries = await readdir(directory, { withFileTypes: true });
  const violations = [];
  for (const entry of entries.sort((a, b) => a.name.localeCompare(b.name))) {
    if (!entry.isFile() || !entry.name.endsWith(".css")) continue;
    const file = `web/${entry.name}`;
    const source = await readFile(path.join(directory, entry.name), "utf8");
    violations.push(...findDesktopTouchSizes(source, file));
  }
  return violations;
}

async function main() {
  const { values } = parseArgs({
    args: process.argv.slice(2),
    options: { help: { type: "boolean", short: "h" } },
    allowPositionals: false,
  });
  if (values.help) {
    process.stdout.write("Usage: node scripts/check-design-system.mjs\n\nReject new desktop 44px control sizes in web/*.css.\n");
    return;
  }
  const root = fileURLToPath(new URL("../", import.meta.url));
  const violations = await scanWebCss(root);
  const baseline = JSON.parse(await readFile(path.join(root, "scripts/design-system-44px-baseline.json"), "utf8"));
  const additions = withoutBaseline(violations, baseline);
  const { paddingViolations, nativeSelectViolations, bareViewportViolations } = await scanWebSelectGuards(root);
  const { cssViolations, segViolations, inlineViolations } = await scanWebControlSizes(root);
  const exemptions = JSON.parse(await readFile(path.join(root, "scripts/design-system-control-size-exemptions.json"), "utf8"));
  const controlSizeAdditions = applyControlExemptions(cssViolations, exemptions);
  const errors = [];
  if (additions.length > 0) {
    for (const item of additions) {
      process.stderr.write(`${item.file}:${item.line}: ${item.property}: ${item.value} must be inside a mobile/coarse @media block (${item.context})\n`);
    }
    errors.push(`${additions.length} new desktop 44px size declaration(s)`);
  }
  if (controlSizeAdditions.length > 0) {
    for (const item of controlSizeAdditions) {
      process.stderr.write(`${item.message}\n`);
    }
    errors.push(`${controlSizeAdditions.length} control size violation(s)`);
  }
  if (segViolations.length > 0) {
    for (const item of segViolations) {
      process.stderr.write(`${item.message}\n`);
    }
    errors.push(`${segViolations.length} unsafe .seg horizontal hit-inset violation(s)`);
  }
  if (inlineViolations.length > 0) {
    for (const item of inlineViolations) {
      process.stderr.write(`${item.message}\n`);
    }
    errors.push(`${inlineViolations.length} inline control height violation(s) in JS/HTML`);
  }
  if (paddingViolations.length > 0) {
    for (const item of paddingViolations) {
      process.stderr.write(`${item.file}:${item.line}: ${item.property}: ${item.value} clips select[data-native] chevron (end padding must be >= ${SELECT_CHEVRON_MIN_PADDING_PX}px; ${item.context})\n`);
    }
    errors.push(`${paddingViolations.length} select[data-native] chevron padding violation(s)`);
  }
  if (bareViewportViolations.length > 0) {
    for (const item of bareViewportViolations) {
      process.stderr.write(
        `${item.file}:${item.line}: [no-bare-100vh] ${item.property}: ${item.value} (${item.context}) ignores iOS keyboard visualViewport shrink — replace bare 100vh/100dvh with var(--vh, 100dvh) (see docs/pitfall/mobile.md)\n`,
      );
    }
    errors.push(`${bareViewportViolations.length} bare 100vh/100dvh height declaration(s)`);
  }
  if (nativeSelectViolations.length > 0) {
    for (const item of nativeSelectViolations) {
      process.stderr.write(`${item.file}:${item.line}: <select data-native> outside compact toolbar allowlist — use .pick (${item.snippet})\n`);
    }
    errors.push(`${nativeSelectViolations.length} disallowed <select data-native> usage(s)`);
  }
  if (errors.length > 0) {
    throw new Error(`design-system: ${errors.join("; ")}`);
  }
  process.stdout.write(`design-system: ok (${violations.length} desktop 44px baseline, ${exemptions.length} itemized control-size exemptions, 0 violations across CSS/JS/HTML)\n`);
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  try {
    await main();
  } catch (error) {
    process.stderr.write(`${error.message}\n`);
    process.exitCode = 1;
  }
}
