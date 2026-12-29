import { readdir, readFile } from "node:fs/promises";
import path from "node:path";
import { maskCss } from "./check-design-system.mjs";

const HEIGHT_PROPERTIES = new Set([
  "height",
  "min-height",
  "block-size",
  "min-block-size",
]);

const SWITCH_WIDTH_PROPERTIES = new Set(["width", "min-width", "inline-size", "min-inline-size"]);

// Interactive control selectors that must follow the shared size tokens.
// Note: CSS identifiers allow "-", so use (?![a-z0-9_-]) instead of \b after class names.
const CONTROL_SELECTOR_RE =
  /(?:^|[\s>+~,(])(?:\.btn(?![a-z0-9_-])|\.icon-btn(?![a-z0-9_-])|\.chip(?![a-z0-9_-])|\.chip-btn(?![a-z0-9_-])|\.pick(?![a-z0-9_-])|\.pick-input(?![a-z0-9_-])|\.seg(?![a-z0-9_-])|\.switch(?![a-z0-9_-])|\.pill(?![a-z0-9_-])|button(?![a-z0-9_-])|select(?![a-z0-9_-])|input(?![a-z0-9_-])|\.[a-z0-9_-]*(?:btn|chip|pill|switch|seg|pick|select|input|search-field|search-clear|tab|copy|share|back)(?![a-z0-9_-]))/i;

// Non-control or non-single-line-control leaf patterns excluded from single-line height enforcement.
const NON_CONTROL_LEAF_RE =
  /::(?:before|after|backdrop|slider|webkit)|textarea(?![a-z0-9_-])|\bsvg\b|\bpath\b|\bcircle\b|input\[type=|\[type=["']?(?:checkbox|radio|range)|\.(?:ico|icon|dot|ava|avatar|thumb|logo|spinner|spark|knob|handle|sep|line|divider|fill|track|ring|glyph|mark|badge-tip|mob-tab-ico|mob-tab-badge)(?![a-z0-9_-])|\bsummary\b|\.(?:menu|ctx-menu|pick-pop|foot-menu|wb-messages-menu)(?![a-z0-9_-])|#wb-more-menu(?![a-z0-9_-])|\.menu-item(?![a-z0-9_-])|\.po(?![a-z0-9_-])|\.kbm-sources(?![a-z0-9_-])|\.lk-toc(?![a-z0-9_-])|\.tp-group-head(?![a-z0-9_-])|\.lark-menu-(?:quick|grid)(?![a-z0-9_-])|\.tu-row-btn(?![a-z0-9_-])|\.handover-turns\s+input(?![a-z0-9_-])/i;

const LITERAL_PX_RE = /^(\d+(?:\.\d+)?)px(?:\s*!important)?$/i;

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

export function suggestControlToken(selector, property = "height") {
  const sel = selector.toLowerCase();
  if (/\.switch(?![a-z0-9_-])|-switch(?![a-z0-9_-])|\bswitch\b/.test(sel)) {
    return SWITCH_WIDTH_PROPERTIES.has(property) ? "var(--switch-w)" : "var(--switch-h)";
  }
  if (/\.seg(?![a-z0-9_-])/.test(sel) && /\bbutton\b/.test(sel)) return "var(--seg-item-h)";
  if (/\.seg(?![a-z0-9_-])/.test(sel)) return "var(--seg-h)";
  if (/\.pill(?![a-z0-9_-])|-pill(?![a-z0-9_-])|\.badge(?![a-z0-9_-])|-badge(?![a-z0-9_-])/.test(sel)) return "var(--pill-h) / var(--pill-sm-h)";
  if (/\.icon-btn(?![a-z0-9_-])|(?:[._-])(?:close|clear|copy|ref|rm|x)(?![a-z0-9_-])/.test(sel)) return "var(--icon-btn-h)";
  if (/\.chip(?![a-z0-9_-])|\.chip-btn(?![a-z0-9_-])|-chip(?![a-z0-9_-])|\bclass\s*=\s*["'][^"']*\bchip\b/.test(sel)) return "var(--chip-h) / var(--chip-compact-h)";
  if (/\.pick(?![a-z0-9_-])|\.pick-input(?![a-z0-9_-])|\bselect\b|\binput\b/.test(sel)) return "var(--input-h)";
  if (/\.sheet-foot(?![a-z0-9_-])/.test(sel) && /\.btn(?![a-z0-9_-])/.test(sel)) return "var(--btn-h)";
  return "var(--ctl-h)";
}

function splitSelectorList(selector) {
  const out = [];
  let start = 0;
  let parens = 0;
  let brackets = 0;
  for (let i = 0; i < selector.length; i++) {
    const ch = selector[i];
    if (ch === "(") parens++;
    else if (ch === ")" && parens > 0) parens--;
    else if (ch === "[") brackets++;
    else if (ch === "]" && brackets > 0) brackets--;
    else if (ch === "," && parens === 0 && brackets === 0) {
      out.push(selector.slice(start, i).trim());
      start = i + 1;
    }
  }
  out.push(selector.slice(start).trim());
  return out.filter(Boolean);
}

function isInteractiveControlSelector(leafSelector) {
  const parts = splitSelectorList(leafSelector);
  return parts.some((part) => CONTROL_SELECTOR_RE.test(part) && !NON_CONTROL_LEAF_RE.test(part));
}

function isPseudoElementSelector(leafSelector) {
  const parts = splitSelectorList(leafSelector);
  return parts.length > 0 && parts.every((part) => /::(?:before|after)\b/i.test(part));
}

function walkCssDeclarations(source, file, onDecl) {
  const masked = maskCss(source);
  const lineAt = lineIndex(source);

  function inspect(start, end, context, mediaList) {
    const stmt = masked.slice(start, end);
    const leading = stmt.match(/^\s*/)[0].length;
    const match = stmt.slice(leading).match(/^([a-zA-Z-]+)\s*:\s*([\s\S]*?)\s*$/);
    if (!match) return;
    const property = match[1].toLowerCase();
    const value = match[2].trim().replace(/\s+/g, " ");
    if (!value) return;
    const leaf = context.at(-1) || "<root>";
    onDecl({
      file,
      line: lineAt(start + leading),
      context: context.join(" > ") || "<root>",
      leaf,
      media: mediaList.join(" > "),
      property,
      value,
    });
  }

  function scan(start, context, mediaList, expectsClose) {
    let stmtStart = start;
    let parens = 0;
    let brackets = 0;
    for (let i = start; i < masked.length; i++) {
      const ch = masked[i];
      if (ch === "\\") {
        i++;
        continue;
      }
      if (ch === "(") parens++;
      else if (ch === ")" && parens > 0) parens--;
      else if (ch === "[") brackets++;
      else if (ch === "]" && brackets > 0) brackets--;
      if (parens !== 0 || brackets !== 0) continue;

      if (ch === "{") {
        const prelude = masked.slice(stmtStart, i).trim().replace(/\s+/g, " ");
        const isMedia = /^@media(?=\s|\()/i.test(prelude);
        const nextMedia = isMedia ? [...mediaList, prelude] : mediaList;
        const close = scan(i + 1, [...context, prelude], nextMedia, true);
        i = close;
        stmtStart = close + 1;
        parens = 0;
        brackets = 0;
      } else if (ch === ";") {
        inspect(stmtStart, i, context, mediaList);
        stmtStart = i + 1;
      } else if (ch === "}") {
        if (!expectsClose) throw new Error(`${file}:${lineAt(i)}: unexpected closing brace`);
        inspect(stmtStart, i, context, mediaList);
        return i;
      }
    }
    if (expectsClose) throw new Error(`${file}: unclosed block: ${context.at(-1) || "<root>"}`);
    inspect(stmtStart, masked.length, context, mediaList);
    return masked.length;
  }

  scan(0, [], [], false);
}

/**
 * Rule 1 & 2:
 * - Blocks visible 44px (or >= 36px) control heights inside any @media block.
 * - Blocks hardcoded literal px control heights bypassing shared CSS tokens anywhere.
 */
export function findControlSizeViolations(source, file = "fixture.css") {
  if (path.basename(file) === "skins.css") return [];
  const violations = [];

  walkCssDeclarations(source, file, (decl) => {
    const { line, context, leaf, media, property, value } = decl;
    if (property.startsWith("--")) return;
    if (isPseudoElementSelector(leaf)) return;

    const isHeight = HEIGHT_PROPERTIES.has(property);
    const isSwitchWidth = SWITCH_WIDTH_PROPERTIES.has(property) && /\.switch\b/i.test(leaf);
    if (!isHeight && !isSwitchWidth) return;

    const pxMatch = value.match(LITERAL_PX_RE);
    if (!pxMatch) return;
    const px = Number(pxMatch[1]);
    if (px === 0) return;

    const isControl = isInteractiveControlSelector(leaf);
    if (!isControl) return;

    const suggested = suggestControlToken(leaf, property);
    if (media && isHeight && px >= 36) {
      violations.push({
        rule: "no-touch-visual-bloat",
        file,
        line,
        context,
        property,
        value,
        suggested,
        message: `${file}:${line}: [no-touch-visual-bloat] ${property}: ${value} enlarges visible control box in ${media} (${leaf}) — keep desktop height with ${suggested} and expand tap target via transparent ::after (var(--hit-min))`,
      });
      return;
    }

    if (px >= 18 && px <= 56) {
      violations.push({
        rule: "no-hardcoded-control-height",
        file,
        line,
        context,
        property,
        value,
        suggested,
        message: `${file}:${line}: [no-hardcoded-control-height] ${property}: ${value} bypasses shared size tokens (${context}) — use ${suggested}`,
      });
    }
  });

  return violations;
}

function hasNegativeHorizontalInset(property, value) {
  const clean = value.replace(/!important/gi, "").trim();
  if (property === "left" || property === "right" || property === "inset-inline" || property === "inset-inline-start" || property === "inset-inline-end") {
    return /^-\d|^calc\(\s*-/.test(clean);
  }
  if (property !== "inset") return false;
  // Tokenize top-level whitespace-separated values (keeping calc(...) intact).
  const tokens = [];
  let cur = "";
  let depth = 0;
  for (const ch of clean) {
    if (ch === "(") depth++;
    else if (ch === ")" && depth > 0) depth--;
    if (/\s/.test(ch) && depth === 0) {
      if (cur) {
        tokens.push(cur);
        cur = "";
      }
    } else {
      cur += ch;
    }
  }
  if (cur) tokens.push(cur);
  if (tokens.length === 0) return false;
  const horiz =
    tokens.length === 1
      ? [tokens[0]]
      : tokens.length === 2 || tokens.length === 3
        ? [tokens[1]]
        : [tokens[1], tokens[3]];
  return horiz.some((t) => /^-\d|^calc\(\s*-/.test(t));
}

/**
 * Rule 4: Prevent negative horizontal ::after/::before hit expansion on .seg buttons
 * (adjacent segment buttons have 0px gap, so negative horizontal inset steals sibling taps).
 */
export function findUnsafeSegHitInsets(source, file = "fixture.css") {
  const violations = [];
  walkCssDeclarations(source, file, (decl) => {
    const { line, context, leaf, property, value } = decl;
    if (!/\.seg\b/i.test(leaf) || !/::(?:before|after)\b/i.test(leaf)) return;
    if (!["inset", "inset-inline", "inset-inline-start", "inset-inline-end", "left", "right"].includes(property)) return;
    if (!hasNegativeHorizontalInset(property, value)) return;
    violations.push({
      rule: "safe-seg-hit-inset",
      file,
      line,
      context,
      property,
      value,
      suggested: "inset: calc((var(--seg-item-h) - var(--hit-min)) / 2) 0",
      message: `${file}:${line}: [safe-seg-hit-inset] ${property}: ${value} on "${leaf}" expands horizontally into sibling segment buttons — horizontal inset must be 0 (use inset: calc((var(--seg-item-h) - var(--hit-min)) / 2) 0)`,
    });
  });
  return violations;
}

const INLINE_HTML_CONTROL_STYLE_RE =
  /<(button|input|select)\b[^>]*\bstyle\s*=\s*(["'])([^"']*\b(?:min-)?(?:height|block-size)\s*:\s*(\d+(?:\.\d+)?)px[^"']*)\2/gi;
const INLINE_HTML_CLASS_CONTROL_STYLE_RE =
  /<[a-z0-9-]+\b[^>]*\bclass\s*=\s*["'][^"']*\b(?:btn|icon-btn|chip|chip-btn|pick|seg|switch|pill)\b[^"']*["'][^>]*\bstyle\s*=\s*(["'])([^"']*\b(?:min-)?(?:height|block-size)\s*:\s*(\d+(?:\.\d+)?)px[^"']*)\1/gi;
const JS_CONTROL_STYLE_ASSIGN_RE =
  /(?:\b(?:btn|button|iconBtn|chip|pick|select|seg|switchEl|pill|toggle|tab|input|ctrl|control)[A-Za-z0-9_$]*|\.querySelector(?:All)?\([^)]*(?:btn|button|chip|pick|select|input|seg|switch|pill)[^)]*\))\.style\.(minHeight|height|minBlockSize|blockSize)\s*=\s*(["'`])(\d+(?:\.\d+)?)px\2/gi;
const JS_ANY_44PX_STYLE_RE =
  /\.style\.(minHeight|height|minBlockSize|blockSize)\s*=\s*(["'`])44px\2/gi;
const JS_SET_PROPERTY_PX_RE =
  /(?:\b(?:btn|button|iconBtn|chip|pick|select|seg|switchEl|pill|toggle|tab|input|ctrl|control)[A-Za-z0-9_$]*|\.querySelector\([^)]*(?:btn|button|chip|pick|select|input|seg|switch|pill)[^)]*\))\.style\.setProperty\(\s*(["'])(min-height|height|min-block-size|block-size)\1\s*,\s*(["'`])(\d+(?:\.\d+)?)px\3/gi;

/**
 * Rule 3: Block inline pixel heights on interactive controls in JS and HTML.
 */
export function findInlineControlHeights(source, file = "fixture.js") {
  const violations = [];
  const lines = source.split("\n");
  for (let i = 0; i < lines.length; i++) {
    const lineText = lines[i];
    const trimmed = lineText.trim();
    if (trimmed.startsWith("//") || trimmed.startsWith("*")) continue;

    for (const [regex, tagKind] of [
      [INLINE_HTML_CONTROL_STYLE_RE, "html-tag"],
      [INLINE_HTML_CLASS_CONTROL_STYLE_RE, "html-class"],
      [JS_CONTROL_STYLE_ASSIGN_RE, "js-assign"],
      [JS_ANY_44PX_STYLE_RE, "js-44px"],
      [JS_SET_PROPERTY_PX_RE, "js-setProperty"],
    ]) {
      regex.lastIndex = 0;
      const match = regex.exec(lineText);
      if (!match) continue;
      // Ignore checkboxes/radios/hidden inputs in HTML inline style check.
      if (tagKind === "html-tag" && /\btype\s*=\s*["']?(?:checkbox|radio|hidden|range)\b/i.test(match[0])) {
        continue;
      }
      const suggested = suggestControlToken(match[0]);
      violations.push({
        rule: "no-inline-control-height-js",
        file,
        line: i + 1,
        context: tagKind,
        property: "inline-height",
        value: match[0].slice(0, 80),
        suggested,
        message: `${file}:${i + 1}: [no-inline-control-height-js] inline control height "${match[0].slice(0, 80)}" — move height to CSS using ${suggested}`,
      });
      break;
    }
  }
  return violations;
}

function exemptionKey(item) {
  return JSON.stringify([item.file, item.context, item.property, item.value]);
}

export function validateExemptions(exemptions) {
  if (!Array.isArray(exemptions)) {
    throw new Error("Control size exemptions must be a JSON array of itemized entries (whole-file exemptions are forbidden)");
  }
  for (let i = 0; i < exemptions.length; i++) {
    const e = exemptions[i];
    if (!e || typeof e !== "object") throw new Error(`Invalid exemption at index ${i}`);
    for (const field of ["file", "context", "property", "value", "reason"]) {
      if (typeof e[field] !== "string" || !e[field].trim()) {
        throw new Error(`Exemption #${i} missing required non-empty "${field}" (whole-file exemptions are forbidden)`);
      }
    }
    if (e.context === "*" || e.context === "<all>") {
      throw new Error(`Exemption #${i} (${e.file}) uses wildcard context "${e.context}" — whole-file exemptions are forbidden`);
    }
  }
}

export function applyControlExemptions(violations, exemptions) {
  validateExemptions(exemptions);
  const remaining = new Map();
  for (const entry of exemptions) {
    const key = exemptionKey(entry);
    remaining.set(key, (remaining.get(key) || 0) + 1);
  }
  return violations.filter((item) => {
    const key = exemptionKey(item);
    const count = remaining.get(key) || 0;
    if (count === 0) return true;
    if (count === 1) remaining.delete(key);
    else remaining.set(key, count - 1);
    return false;
  });
}

export async function scanWebControlSizes(root) {
  const directory = path.join(root, "web");
  const entries = await readdir(directory, { withFileTypes: true });
  const cssViolations = [];
  const segViolations = [];
  const inlineViolations = [];

  for (const entry of entries.sort((a, b) => a.name.localeCompare(b.name))) {
    if (!entry.isFile()) continue;
    const file = `web/${entry.name}`;
    const full = path.join(directory, entry.name);
    if (entry.name.endsWith(".css")) {
      const source = await readFile(full, "utf8");
      cssViolations.push(...findControlSizeViolations(source, file));
      segViolations.push(...findUnsafeSegHitInsets(source, file));
    } else if (entry.name.endsWith(".js") || entry.name.endsWith(".html")) {
      const source = await readFile(full, "utf8");
      inlineViolations.push(...findInlineControlHeights(source, file));
    }
  }
  return { cssViolations, segViolations, inlineViolations };
}
