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

const SHARED_SIZE_TOKENS = new Set([
  "--ctl-h",
  "--btn-h",
  "--icon-btn-h",
  "--qbar-btn-h",
  "--chip-h",
  "--chip-compact-h",
  "--seg-h",
  "--seg-item-h",
  "--input-h",
  "--switch-w",
  "--switch-h",
  "--pill-h",
  "--pill-sm-h",
  "--hit-min",
  "--mob-nav-h",
]);

// Interactive control selectors (supports tag-qualified classes like a.btn, div.seg,
// compound classes like .card.btn, ARIA roles, and action/config/button class suffixes).
const CONTROL_SELECTOR_RE =
  /(?:(?<![a-z0-9_-])\.(?:btn|icon-btn|chip|chip-btn|pick|pick-input|seg|switch|pill)(?![a-z0-9_-])|(?:^|[\s>+~,(])(?:button|select|input)(?![a-z0-9_-])|\[role\s*=\s*["']?(?:button|tab|switch|combobox|listbox|menuitem|option)["']?\]|\.[a-z0-9_-]*(?:btn|button|chip|pill|switch|seg|pick|select|input|search-field|search-clear|tab|copy|share|back|cfg|action)(?![a-z0-9_-]))/i;

// Non-control or non-single-line-control leaf patterns excluded from single-line height enforcement.
const NON_CONTROL_LEAF_RE =
  /::(?:before|after|backdrop|slider|webkit)|textarea(?![a-z0-9_-])|\bsvg\b|\bpath\b|\bcircle\b|input\[type=|\[type=["']?(?:checkbox|radio|range)|\.(?:ico|icon|dot|ava|avatar|thumb|logo|spinner|spark|knob|handle|sep|line|divider|fill|track|ring|glyph|mark|badge-tip|mob-tab-ico|mob-tab-badge|tab-pane|tab-panel|tab-body|tab-content|tabs-bar|tabbar)(?![a-z0-9_-])|\bsummary\b|\.(?:menu|ctx-menu|pick-pop|foot-menu|wb-messages-menu)(?![a-z0-9_-])|#wb-more-menu(?![a-z0-9_-])|\.menu-item(?![a-z0-9_-])|\.po(?![a-z0-9_-])|\.kbm-sources(?![a-z0-9_-])|\.lk-toc(?![a-z0-9_-])|\.tp-group-head(?![a-z0-9_-])|\.lark-menu-(?:quick|grid)(?![a-z0-9_-])|\.tu-row-btn(?![a-z0-9_-])|\.handover-turns\s+input(?![a-z0-9_-])/i;

// Structural containers & list rows allowed to have >= 36px height in touch @media blocks.
// Any OTHER selector (including unknown class names like .pt-row-cfg, .foo-action, #id, etc.)
// setting >= 36px..56px or var(--hit-min) in a touch @media block is flagged as touch visual bloat.
const TOUCH_CONTAINER_OR_ROW_RE =
  /::(?:before|after|backdrop|slider|webkit)|(?:^|[\s>+~,(])(?:html|body|:root|dialog|header|footer|nav|main|section|aside|article|ul|ol|li|tr|td|th|table|form|textarea|svg|img|canvas|video|iframe|summary)(?![a-z0-9_-])|(?:[.#][a-z0-9_-]*(?:row|item|list|head|header|foot|footer|bar|wrap|panel|sheet|dialog|modal|drawer|card|viewer|stage|body|grid|cell|slot|group|sec|section|line|banner|toast|scrim|backdrop|overlay|pop|menu|po|opt|option|entry|note|box|area|frame|shell|layout|col|side|main|rail|scrub|track|chart|tap|toggle|slider|check|label|title|meta|desc|sub|empty|loading|skel|marker|dot|badge|ava|avatar|logo|icon|ico|thumb|img|pic|qr|preview|diff|code|pre|msg|bubble|thread|crumb|ancestor|workbench|step|progress|status|alert|notice|hint|tip|sep|divider|handle|grip|spacer|gap|pad|inner|outer|host|root|view|page|app|content|container|scroll|tabs|chips|acts|actions|controls|tools|filters|picks|modes|fields|clocks|hours|days|weeks|months|years|dirs|files|pastes|quotes|results|hits|logs|events|threads|devices|machines|bots|topics|tasks|inbox|ext|wb|mon|dg|mx|sc|tu|att|ts|tr|fv|rv|lb|ie|kb|kbm|bm|ha|mt|ptx|pt|tp|ssb|vc|qd|re|sh|gh|im|lk|pref|mark|art|module|file|field|reading|pr|disk-link|disk|jump|choice|use|template|state|branch|hit))(?![a-z0-9_-])/i;

const LITERAL_PX_RE = /^(\d+(?:\.\d+)?)px(?:\s*!important)?$/i;
const REM_EM_RE = /^(\d+(?:\.\d+)?)(rem|em)(?:\s*!important)?$/i;
const CALC_FUNC_RE = /^(?:calc|max|min|clamp)\(/i;
const HIT_MIN_VAR_RE = /\bvar\(\s*--hit-min\b/i;

// Known safe token-based calc/clamp height expressions.
const ALLOWED_TOKEN_EXPR_RE =
  /^(?:calc\(\s*var\(--seg-h\)\s*-\s*[46]px\s*\)|calc\(\s*max\(\s*32px\s*,\s*var\(--seg-h\)\s*\)\s*-\s*4px\s*\)|clamp\(\s*32px\s*,\s*var\(--btn-h\)\s*,\s*34px\s*\)|max\(\s*32px\s*,\s*var\(--seg-h\)\s*\)|calc\(\s*var\(--[a-z0-9-]+\)\s*-\s*var\(--bw\)\s*\))$/i;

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
  // Check icon-btn before pill so `.icon-btn.has-update-pill` recommends `--icon-btn-h`.
  if (/\.icon-btn(?![a-z0-9_-])|(?:[._-])(?:close|clear|copy|ref|rm|x)(?![a-z0-9_-])/.test(sel)) return "var(--icon-btn-h)";
  if (/\.pill(?![a-z0-9_-])|-pill(?![a-z0-9_-])|\.badge(?![a-z0-9_-])|-badge(?![a-z0-9_-])/.test(sel)) return "var(--pill-h) / var(--pill-sm-h)";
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

function terminalSelectorSegment(part) {
  // Find the rightmost selector segment outside (...) and [...].
  let depthP = 0;
  let depthB = 0;
  let lastSplit = -1;
  for (let i = 0; i < part.length; i++) {
    const ch = part[i];
    if (ch === "(") depthP++;
    else if (ch === ")" && depthP > 0) depthP--;
    else if (ch === "[") depthB++;
    else if (ch === "]" && depthB > 0) depthB--;
    else if (depthP === 0 && depthB === 0 && /[\s>+~]/.test(ch)) {
      lastSplit = i;
    }
  }
  return part.slice(lastSplit + 1).trim() || part;
}

function isInteractiveControlSelector(leafSelector) {
  const parts = splitSelectorList(leafSelector);
  return parts.some((part) => {
    if (NON_CONTROL_LEAF_RE.test(part)) return false;
    const terminal = terminalSelectorSegment(part);
    return CONTROL_SELECTOR_RE.test(terminal);
  });
}

function isPseudoElementSelector(leafSelector) {
  const parts = splitSelectorList(leafSelector);
  return parts.length > 0 && parts.every((part) => /::(?:before|after)\b/i.test(part));
}

function isTouchMedia(media) {
  return /(?:pointer\s*:\s*coarse|max-width|max-height)/i.test(media);
}

function isTouchBloatCandidate(leafSelector) {
  const parts = splitSelectorList(leafSelector);
  return parts.some((part) => {
    if (NON_CONTROL_LEAF_RE.test(part)) return false;
    const terminal = terminalSelectorSegment(part);
    if (CONTROL_SELECTOR_RE.test(terminal)) return true;
    // Catch any custom class/id/attribute selector (e.g. .pt-row-cfg, .foo-action, #go)
    // unless every terminal segment is an explicit container or list row.
    return !TOUCH_CONTAINER_OR_ROW_RE.test(terminal);
  });
}

function walkCssDeclarations(source, file, onDecl) {
  const masked = maskCss(source);
  const lineAt = lineIndex(source);

  function effectiveLeafFrom(context) {
    for (let i = context.length - 1; i >= 0; i--) {
      if (!context[i].startsWith("@")) {
        // Resolve nested CSS `&` against parent selector if present.
        const cur = context[i];
        if (cur.includes("&")) {
          for (let j = i - 1; j >= 0; j--) {
            if (!context[j].startsWith("@")) return cur.replace(/&/g, context[j]);
          }
        }
        return cur;
      }
    }
    return "<root>";
  }

  function inspect(start, end, context, mediaList) {
    const stmt = masked.slice(start, end);
    const leading = stmt.match(/^\s*/)[0].length;
    const match = stmt.slice(leading).match(/^([a-zA-Z-]+)\s*:\s*([\s\S]*?)\s*$/);
    if (!match) return;
    const property = match[1].toLowerCase();
    const value = match[2].trim().replace(/\s+/g, " ");
    if (!value) return;
    const leaf = effectiveLeafFrom(context);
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
 * Rules 1 & 2:
 * - Blocks overriding shared size tokens outside web/app.css and desktop :root[data-skin] in web/skins.css.
 * - Blocks visible >= 36px (or var(--hit-min) / rem / calc) control heights inside any touch/mobile @media block,
 *   including unknown class names like .pt-row-cfg, .foo-action, #id, and nested @media inside rules.
 * - Blocks hardcoded literal px / rem / em / calc control heights bypassing shared CSS tokens anywhere.
 */
export function findControlSizeViolations(source, file = "fixture.css") {
  const base = path.basename(file);
  const violations = [];

  walkCssDeclarations(source, file, (decl) => {
    const { line, context, leaf, media, property, value } = decl;

    // Guard shared size tokens against component/touch overrides.
    if (SHARED_SIZE_TOKENS.has(property)) {
      const allowedRoot = base === "app.css" && !media && /^:root\b/i.test(leaf);
      const allowedSkin = base === "skins.css" && !media && /^:root\[data-skin=/i.test(leaf);
      if (!allowedRoot && !allowedSkin) {
        violations.push({
          rule: "no-token-override",
          file,
          line,
          context,
          property,
          value,
          suggested: "define size tokens only in web/app.css :root or desktop :root[data-skin] in web/skins.css",
          message: `${file}:${line}: [no-token-override] overriding ${property}: ${value} in "${context}" is forbidden — size tokens may only be defined on :root in web/app.css or desktop :root[data-skin] in web/skins.css`,
        });
      }
      return;
    }

    if (property.startsWith("--")) return;
    if (isPseudoElementSelector(leaf)) return;

    const isHeight = HEIGHT_PROPERTIES.has(property);
    const isSwitchWidth = SWITCH_WIDTH_PROPERTIES.has(property) && /\.switch\b/i.test(leaf);
    if (!isHeight && !isSwitchWidth) return;

    const cleanVal = value.replace(/\s*!important$/i, "").trim();
    const isControl = isInteractiveControlSelector(leaf);
    const touch = Boolean(media && isTouchMedia(media));
    const suggested = suggestControlToken(leaf, property);

    // 1. Direct var(--hit-min) on any visible element's height is always forbidden (belongs on ::after/::before).
    if (isHeight && HIT_MIN_VAR_RE.test(cleanVal)) {
      violations.push({
        rule: "no-touch-visual-bloat",
        file,
        line,
        context,
        property,
        value,
        suggested,
        message: `${file}:${line}: [no-touch-visual-bloat] ${property}: ${value} applies --hit-min directly to visible box (${context}) — keep visible height with ${suggested} and use var(--hit-min) only inside transparent ::after/::before`,
      });
      return;
    }

    // 2. Literal px values.
    const pxMatch = cleanVal.match(LITERAL_PX_RE);
    if (pxMatch) {
      const px = Number(pxMatch[1]);
      if (px === 0) return;
      if (touch && isHeight && px >= 36 && px <= 56 && isTouchBloatCandidate(leaf)) {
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
      if (isControl && px >= 18 && px <= 56) {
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
      return;
    }

    // 3. rem / em heights bypassing px tokens.
    const remMatch = cleanVal.match(REM_EM_RE);
    if (remMatch) {
      const num = Number(remMatch[1]);
      const approxPx = num * 16;
      if (touch && isHeight && approxPx >= 36 && isTouchBloatCandidate(leaf)) {
        violations.push({
          rule: "no-touch-visual-bloat",
          file,
          line,
          context,
          property,
          value,
          suggested,
          message: `${file}:${line}: [no-touch-visual-bloat] ${property}: ${value} enlarges visible control box in ${media} (${leaf}) — use ${suggested} instead of rem/em`,
        });
        return;
      }
      if (isControl && isHeight && num > 0) {
        violations.push({
          rule: "no-hardcoded-control-height",
          file,
          line,
          context,
          property,
          value,
          suggested,
          message: `${file}:${line}: [no-hardcoded-control-height] ${property}: ${value} uses non-token unit on control (${context}) — use ${suggested}`,
        });
      }
      return;
    }

    // 4. calc() / max() / min() / clamp() heights on interactive controls (or touch bloat candidates).
    if (isHeight && CALC_FUNC_RE.test(cleanVal) && !ALLOWED_TOKEN_EXPR_RE.test(cleanVal)) {
      if (touch && isTouchBloatCandidate(leaf) && /(?:\b(?:3[6-9]|4[0-9]|5[0-6])px|\bvar\(--(?:ctl|btn|icon-btn|seg|chip|input)-h\)\s*\+|\b\d+(?:\.\d+)?rem|\b\d+(?:\.\d+)?em|\*\s*2)/i.test(cleanVal)) {
        violations.push({
          rule: "no-touch-visual-bloat",
          file,
          line,
          context,
          property,
          value,
          suggested,
          message: `${file}:${line}: [no-touch-visual-bloat] ${property}: ${value} computes enlarged control height in ${media} (${leaf}) — use ${suggested} and expand tap target via ::after`,
        });
        return;
      }
      if (isControl && /\d+(?:\.\d+)?(?:px|rem|em)/i.test(cleanVal)) {
        violations.push({
          rule: "no-hardcoded-control-height",
          file,
          line,
          context,
          property,
          value,
          suggested,
          message: `${file}:${line}: [no-hardcoded-control-height] ${property}: ${value} computes hardcoded control height (${context}) — use ${suggested}`,
        });
      }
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

const HEIGHT_VAL_PATTERN = `(?:\\d+(?:\\.\\d+)?(?:px|rem|em)|calc\\([^;)"'\`]+\\)|var\\(--hit-min\\))`;
const INLINE_HTML_CONTROL_STYLE_RE = new RegExp(
  `<(button|input|select)\\b[^>]*\\bstyle\\s*=\\s*(["'\`])([^"'\`]*\\b(?:min-)?(?:height|block-size)\\s*:\\s*${HEIGHT_VAL_PATTERN}[^"'\`]*)\\2`,
  "gi",
);
const INLINE_HTML_CLASS_CONTROL_STYLE_RE = new RegExp(
  `<[a-z0-9-]+\\b[^>]*\\bclass\\s*=\\s*["'\`][^"'\`]*\\b(?:btn|icon-btn|chip|chip-btn|pick|seg|switch|pill)\\b[^"'\`]*["'\`][^>]*\\bstyle\\s*=\\s*(["'\`])([^"'\`]*\\b(?:min-)?(?:height|block-size)\\s*:\\s*${HEIGHT_VAL_PATTERN}[^"'\`]*)\\1`,
  "gi",
);
const JS_CONTROL_STYLE_ASSIGN_RE = new RegExp(
  `(?:\\b(?:btn|button|iconBtn|chip|pick|select|seg|switchEl|pill|toggle|tab|input|ctrl|control)[A-Za-z0-9_$]*|\\.querySelector(?:All)?\\([^)]*(?:btn|button|chip|pick|select|input|seg|switch|pill)[^)]*\\))\\.style\\.(minHeight|height|minBlockSize|blockSize)\\s*=\\s*(["'\`])${HEIGHT_VAL_PATTERN}\\2`,
  "gi",
);
const JS_ANY_44PX_STYLE_RE =
  /\.style\.(minHeight|height|minBlockSize|blockSize)\s*=\s*(["'`])(?:44px|2\.75rem|var\(--hit-min\))\2/gi;
const JS_SET_PROPERTY_PX_RE = new RegExp(
  `(?:\\b(?:btn|button|iconBtn|chip|pick|select|seg|switchEl|pill|toggle|tab|input|ctrl|control)[A-Za-z0-9_$]*|\\.querySelector\\([^)]*(?:btn|button|chip|pick|select|input|seg|switch|pill)[^)]*\\))\\.style\\.setProperty\\(\\s*(["'])(min-height|height|min-block-size|block-size)\\1\\s*,\\s*(["'\`])${HEIGHT_VAL_PATTERN}\\3`,
  "gi",
);
const JS_CSSTEXT_OR_ATTR_RE = new RegExp(
  `(?:\\.style\\.cssText\\s*[+]?=|\\.setAttribute\\(\\s*["']style["']\\s*,)\\s*["'\`][^"'\`]*\\b(?:min-)?(?:height|block-size)\\s*:\\s*(?:(?:3[6-9]|4[0-9]|5[0-6])px|\\d+(?:\\.\\d+)?rem|var\\(--hit-min\\))`,
  "gi",
);
const JS_OBJECT_ASSIGN_STYLE_RE =
  /Object\.assign\(\s*[^,)]+\.style\s*,\s*\{[^}]*\b(?:minHeight|height|minBlockSize|blockSize)\s*:\s*["'`](?:(?:2[0-9]|3[0-9]|4[0-9]|5[0-6])px|\d+(?:\.\d+)?rem|var\(--hit-min\))["'`]/gi;
const JS_INJECTED_STYLE_44_RE =
  /<style\b[^>]*>[^<]*\b(?:min-)?(?:height|block-size)\s*:\s*(?:44px|2\.75rem|var\(--hit-min\))/gi;

/**
 * Rule 3: Block inline pixel/rem/calc heights on interactive controls in JS and HTML
 * (including cssText, setAttribute("style", ...), Object.assign(el.style, ...), and <style> injection).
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
      [JS_CSSTEXT_OR_ATTR_RE, "js-cssText-or-setAttribute"],
      [JS_OBJECT_ASSIGN_STYLE_RE, "js-Object.assign"],
      [JS_INJECTED_STYLE_44_RE, "js-injected-style"],
    ]) {
      regex.lastIndex = 0;
      const match = regex.exec(lineText);
      if (!match) continue;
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

export function applyControlExemptions(violations, exemptions, { failOnStale = true } = {}) {
  validateExemptions(exemptions);
  const remaining = new Map();
  const entryByKey = new Map();
  for (const entry of exemptions) {
    const key = exemptionKey(entry);
    remaining.set(key, (remaining.get(key) || 0) + 1);
    entryByKey.set(key, entry);
  }
  const active = violations.filter((item) => {
    const key = exemptionKey(item);
    const count = remaining.get(key) || 0;
    if (count === 0) return true;
    if (count === 1) remaining.delete(key);
    else remaining.set(key, count - 1);
    return false;
  });
  if (failOnStale && remaining.size > 0) {
    for (const [key, count] of remaining.entries()) {
      const e = entryByKey.get(key);
      active.push({
        rule: "stale-exemption",
        file: e.file,
        line: 0,
        context: e.context,
        property: e.property,
        value: e.value,
        suggested: "remove unused entry from scripts/design-system-control-size-exemptions.json",
        message: `${e.file}: [stale-exemption] unused exemption (${count}×) for "${e.context}" (${e.property}: ${e.value}) — remove dead exemptions to prevent list rot`,
      });
    }
  }
  return active;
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
