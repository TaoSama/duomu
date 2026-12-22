/* Duomu — Pure-Local Reply Share Card Studio (zero external dependencies)
   Renders Duomu replies into 2x Retina PNGs entirely in the browser via Canvas 2D,
   with auto-sanitization, click-to-redact pixel masking, two export layouts with independent light/dark appearance,
   Duomu rich-block rendering (kpi, timeline, callout, tables, code, math, details,
   mermaid/svg/image capture with clean fallback), and Safari-safe clipboard copy. */
(() => {
  "use strict";

  const CARD_W = 600;
  const STAGE_PAD = 24;
  const CARD_PAD_X = 26;
  const CARD_PAD_TOP = 24;
  const CARD_PAD_BOT = 20;
  const MAX_MULTI_SELECT = 8;
  const MAX_MULTI_CANDIDATES = 12;
  const MAX_CODE_LINES = 44;
  const MAX_BLOCK_CODE_LINES = 120;
  const MIN_CARD_WIDTH = 380;
  const MAX_CARD_WIDTH = 960;
  const MAX_CANVAS_AREA = 16000000;
  const MAX_CANVAS_SIDE = 16384;
  const MIN_TABLE_COL_W = 50;
  const MAX_INLINE_NESTING = 32;
  const syntaxClasses = ["c", "k", "fn", "ty", "s", "n", "pr", "m", "add", "del"];
  const LEAF_BLOCK_KEYS = ["items", "rows", "lines"];

  const $ = (sel, root = document) => (root && typeof root.querySelector === "function" ? root.querySelector(sel) : null);
  const $$ = (sel, root = document) => (root && typeof root.querySelectorAll === "function" ? Array.from(root.querySelectorAll(sel)) : []);
  const esc = (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({
    "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;",
  }[c]));
  const interp = (tpl, vars) => (!vars
    ? String(tpl ?? "")
    : String(tpl ?? "").replace(/\{([a-zA-Z0-9_]+)\}/g, (m, k) => (
      Object.prototype.hasOwnProperty.call(vars, k) && vars[k] !== undefined && vars[k] !== null
        ? String(vars[k])
        : m
    )));
  const tx = (key, zh, vars) => (
    globalThis.DuomuI18n
      ? globalThis.DuomuI18n.t(key, vars, zh)
      : interp(zh, vars)
  );

  // Duomu paw brand geometry (matches web/icon.svg and web/icon-dark.svg, viewBox 0 0 64 64)
  const PAW_INK_PATHS = [
    "M 11.28 21.24 C 13.78 20.23 16.89 22.08 18.23 25.38 C 19.56 28.69 18.61 32.18 16.11 33.19 C 13.61 34.21 10.50 32.35 9.16 29.05 C 7.83 25.75 8.78 22.25 11.28 21.24 Z",
    "M 24.40 10.54 C 27.19 10.15 29.87 12.83 30.39 16.52 C 30.91 20.22 29.07 23.53 26.28 23.93 C 23.50 24.32 20.82 21.64 20.30 17.94 C 19.78 14.24 21.62 10.93 24.40 10.54 Z",
    "M 52.72 21.24 C 55.22 22.25 56.17 25.75 54.84 29.05 C 53.50 32.35 50.39 34.21 47.89 33.19 C 45.39 32.18 44.44 28.69 45.77 25.38 C 47.11 22.08 50.22 20.23 52.72 21.24 Z",
    "M 32.00 30.75 C 39.70 30.75 46.98 36.99 46.98 44.27 C 46.98 49.26 43.23 52.38 38.66 52.38 C 35.95 52.38 34.08 50.93 32.00 50.93 C 29.92 50.93 28.05 52.38 25.34 52.38 C 20.77 52.38 17.02 49.26 17.02 44.27 C 17.02 36.99 24.30 30.75 32.00 30.75 Z",
  ];
  const PAW_ACCENT_PATH = "M 39.60 10.54 C 42.38 10.93 44.22 14.24 43.70 17.94 C 43.18 21.64 40.50 24.32 37.72 23.93 C 34.93 23.53 33.09 20.22 33.61 16.52 C 34.13 12.83 36.81 10.15 39.60 10.54 Z";
  const PAW_ACCENT_COLOR = "#E35D42";

  function duomuMarkSvg(inkColor) {
    const ink = esc(inkColor || "currentColor");
    return `<svg viewBox="0 0 64 64" aria-hidden="true">${PAW_INK_PATHS.map((d) => `<path d="${d}" fill="${ink}"/>`).join("")}<path d="${PAW_ACCENT_PATH}" fill="${PAW_ACCENT_COLOR}"/></svg>`;
  }

  /* ──────────────────────────────────────────────────────────────────────────
     1. Duomu 4-Skin x Light/Dark Palette & Token Resolution
     ────────────────────────────────────────────────────────────────────────── */
  const VALID_SKINS = new Set(["default", "codex", "linear", "kami"]);
  const SKIN_PRESETS = {
    default: {
      round: 1,
      sans: '-apple-system, BlinkMacSystemFont, "Inter", "PingFang SC", "Hiragino Sans GB", "Segoe UI", sans-serif',
      mono: '"JetBrains Mono", "SF Mono", ui-monospace, Menlo, Consolas, monospace',
      light: {
        bg: "#ffffff", bg2: "#f7f7f6", bg3: "#efefed", line: "#e9e9e6", line2: "#dcdcd8",
        fg: "#111111", fg2: "#474a52", fg3: "#5c6069", accent: "#111111", onAccent: "#ffffff",
        userBg: "#111111", userFg: "#ffffff", ok: "#13773a", attn: "#a1490a", attnSoft: "#fbf3e8",
        danger: "#b42318", info: "#1d4ed8", pin: "#475569", hlFn: "#6639ba",
        codeBg: "#fafaf9", codeFg: "#1f2328", codeLn: "#9b9b94",
      },
      dark: {
        bg: "#0b0b0c", bg2: "#131315", bg3: "#1c1c1f", line: "#232326", line2: "#313135",
        fg: "#ececee", fg2: "#b8bac0", fg3: "#8e9299", accent: "#f2f2f0", onAccent: "#0b0b0c",
        userBg: "#f2f2f0", userFg: "#0b0b0c", ok: "#4ade80", attn: "#f0a24a", attnSoft: "#21190f",
        danger: "#f26d6d", info: "#6ea8fe", pin: "#94a3b8", hlFn: "#d2a8ff",
        codeBg: "#101012", codeFg: "#e6e6e3", codeLn: "#5e5e58",
      },
    },
    codex: {
      round: 1.25,
      sans: '"OpenAI Sans", -apple-system, BlinkMacSystemFont, "Segoe UI", "PingFang SC", "Hiragino Sans GB", sans-serif',
      mono: 'ui-monospace, "SFMono-Regular", "SF Mono", Menlo, Consolas, monospace',
      light: {
        bg: "#ffffff", bg2: "#f6f6f6", bg3: "#eaeaea", line: "#ededee", line2: "#dcdcdd",
        fg: "#1a1c1f", fg2: "#4d4e51", fg3: "#606164", accent: "#1a1c1f", onAccent: "#ffffff",
        userBg: "#f2f2f3", userFg: "#1a1c1f", ok: "#007a30", attn: "#a3400b", attnSoft: "#fff5f0",
        danger: "#ba2623", info: "#0b62c4", pin: "#0169cc", hlFn: "#1f4e94",
        codeBg: "#f4f4f4", codeFg: "#1a1c1f", codeLn: "#8e8f90",
      },
      dark: {
        bg: "#181818", bg2: "#141414", bg3: "#262626", line: "#2b2b2b", line2: "#3c3c3c",
        fg: "#dfdfdf", fg2: "#b0b0b0", fg3: "#969696", accent: "#dfdfdf", onAccent: "#1d1d1d",
        userBg: "#252525", userFg: "#dfdfdf", ok: "#40c977", attn: "#ff8549", attnSoft: "#38271f",
        danger: "#ff6662", info: "#83c3ff", pin: "#83c3ff", hlFn: "#63a8f8",
        codeBg: "#242424", codeFg: "#dfdfdf", codeLn: "#8b8b8b",
      },
    },
    linear: {
      round: 0.75,
      sans: '"Inter Variable", "SF Pro Display", -apple-system, BlinkMacSystemFont, system-ui, "PingFang SC", "Hiragino Sans GB", "Segoe UI", sans-serif',
      mono: '"Berkeley Mono", "JetBrains Mono", ui-monospace, "SF Mono", Menlo, monospace',
      light: {
        bg: "#fdfdfe", bg2: "#f2f3f8", bg3: "#e6e8f0", line: "#e2e5ec", line2: "#ccd2de",
        fg: "#16171a", fg2: "#4a515d", fg3: "#5c6270", accent: "#5561cc", onAccent: "#ffffff",
        userBg: "#e6e8f0", userFg: "#16171a", ok: "#16733a", attn: "#ad3a0b", attnSoft: "#fdf1e7",
        danger: "#bf2a2a", info: "#4b56c0", pin: "#5a6270", hlFn: "#4338ca",
        codeBg: "#f8f9fb", codeFg: "#1d1f23", codeLn: "#8f949c",
      },
      dark: {
        bg: "#0f1014", bg2: "#090a0d", bg3: "#1c1d24", line: "#22242c", line2: "#343743",
        fg: "#f7f8f8", fg2: "#b4bcc8", fg3: "#8f949e", accent: "#5e6ad2", onAccent: "#ffffff",
        userBg: "#1c1d24", userFg: "#f7f8f8", ok: "#4cb782", attn: "#f2994a", attnSoft: "#22180e",
        danger: "#eb5757", info: "#8f98ff", pin: "#8a93a3", hlFn: "#82aaff",
        codeBg: "#13141a", codeFg: "#e2e4e7", codeLn: "#565a61",
      },
    },
    kami: {
      round: 0.85,
      sans: '"TsangerJinKai02", "Source Han Serif SC", "Noto Serif CJK SC", "Noto Serif SC", "Songti SC", Georgia, serif',
      mono: '"JetBrains Mono", "SF Mono", Consolas, Monaco, monospace',
      light: {
        bg: "#faf9f5", bg2: "#f5f4ed", bg3: "#e8e6dc", line: "#e5e3d8", line2: "#d1cfc5",
        fg: "#141413", fg2: "#504e49", fg3: "#64625b", accent: "#1b365d", onAccent: "#faf9f5",
        userBg: "#1b365d", userFg: "#faf9f5", ok: "#276a42", attn: "#964406", attnSoft: "#f8eedf",
        danger: "#b53333", info: "#1b365d", pin: "#5e5d59", hlFn: "#1f4e8c",
        codeBg: "#f3f1e9", codeFg: "#1f1e1c", codeLn: "#959288",
      },
      dark: {
        bg: "#1b1a17", bg2: "#22201c", bg3: "#36332d", line: "#312e28", line2: "#45413a",
        fg: "#ede9df", fg2: "#cdc8bc", fg3: "#b0ab9f", accent: "#3a6ea5", onAccent: "#faf9f5",
        userBg: "#2c3e57", userFg: "#ede9df", ok: "#7fb77e", attn: "#e39b4b", attnSoft: "#2a2114",
        danger: "#f08a7c", info: "#93b8de", pin: "#a8a69d", hlFn: "#9fbbe0",
        codeBg: "#22201c", codeFg: "#e8e6dc", codeLn: "#6b675f",
      },
    },
  };

  function getActiveAppearance() {
    const root = typeof document !== "undefined" ? document.documentElement : null;
    const rawSkin = String(root?.dataset?.skin || "default").trim().toLowerCase();
    const skin = VALID_SKINS.has(rawSkin) ? rawSkin : "default";
    const theme = root?.dataset?.theme === "dark" ? "dark" : "light";
    return { skin, theme, isDark: theme === "dark" };
  }

  let colorProbeEl = null;
  function resolveCssColor(expr, fallback) {
    if (typeof document === "undefined" || !document.body || typeof getComputedStyle !== "function") {
      return fallback;
    }
    try {
      if (!colorProbeEl || !colorProbeEl.isConnected) {
        colorProbeEl = document.createElement("span");
        colorProbeEl.setAttribute("aria-hidden", "true");
        colorProbeEl.style.cssText = "position:fixed;left:-9999px;top:-9999px;pointer-events:none;visibility:hidden";
        document.body.appendChild(colorProbeEl);
      }
      colorProbeEl.style.color = "";
      colorProbeEl.style.color = expr;
      if (!colorProbeEl.style.color) return fallback;
      const resolved = getComputedStyle(colorProbeEl).color;
      return resolved && resolved !== "rgba(0, 0, 0, 0)" ? resolved : fallback;
    } catch {
      return fallback;
    }
  }

  const PAGE_SURFACES = {
    white: ["#f8f7f3", "#1e1e1d"],
    cream: ["#f8efdf", "#241f1b"],
    charcoal: ["#ecedec", "#151617"],
  };
  const FRAME_SURFACES = {
    mist: [["#e9edf1", "#dbe4ea"], ["#262b33", "#1a2027"]],
    paper: [["#f3ede1", "#ece1d0"], ["#302820", "#241e1a"]],
    aurora: [["#e9e8f5", "#dcebea"], ["#262539", "#1a2b2d"]],
  };

  function resolvePalette(active = getActiveAppearance(), options = {}) {
    const theme = options.tone === "light" || options.tone === "dark" ? options.tone : active.theme;
    const app = { ...active, theme, isDark: theme === "dark" };
    const followsTheme = theme === getActiveAppearance().theme;
    const preset = SKIN_PRESETS[app.skin] || SKIN_PRESETS.default;
    const base = { ...preset[app.theme] };

    if (followsTheme && typeof getComputedStyle === "function") {
      try {
        const rootStyle = getComputedStyle(document.documentElement);
        const map = [
          ["--bg", "bg"], ["--bg-2", "bg2"], ["--bg-3", "bg3"],
          ["--line", "line"], ["--line-2", "line2"],
          ["--fg", "fg"], ["--fg-2", "fg2"], ["--fg-3", "fg3"], ["--marker", "marker"],
          ["--accent", "accent"], ["--on-accent", "onAccent"],
          ["--user-bg", "userBg"], ["--user-fg", "userFg"],
          ["--ok", "ok"], ["--attn", "attn"], ["--attn-soft", "attnSoft"],
          ["--danger", "danger"], ["--info", "info"], ["--pin", "pin"], ["--hl-fn", "hlFn"],
          ["--code-bg", "codeBg"], ["--code-fg", "codeFg"], ["--code-ln", "codeLn"],
        ];
        for (const [cssVar, key] of map) {
          const raw = rootStyle.getPropertyValue(cssVar)?.trim();
          if (!raw) continue;
          base[key] = resolveCssColor(`var(${cssVar})`, base[key]);
        }
        const sans = rootStyle.getPropertyValue("--sans")?.trim();
        const mono = rootStyle.getPropertyValue("--mono")?.trim();
        const round = parseFloat(rootStyle.getPropertyValue("--round"));
        base.sans = sans || preset.sans;
        base.mono = mono || preset.mono;
        base.round = Number.isFinite(round) ? Math.max(0.25, Math.min(2, round)) : preset.round;
      } catch {
        base.sans = preset.sans;
        base.mono = preset.mono;
        base.round = preset.round;
      }
    } else {
      base.sans = preset.sans;
      base.mono = preset.mono;
      base.round = preset.round;
    }

    const codeColors = {
      c: base.fg3, k: base.danger, fn: base.hlFn, ty: base.info, s: base.ok,
      n: base.attn, pr: base.info, m: base.attn, add: base.ok, del: base.danger,
    };
    base.syntax = Object.fromEntries(syntaxClasses.map((cls) => [
      cls, followsTheme ? resolveCssColor("var(--hl-" + cls + ")", codeColors[cls]) : codeColors[cls],
    ]));
    const page = options.layout === "page";
    const index = app.isDark ? 1 : 0;
    const paper = PAGE_SURFACES[options.pageSurface] || PAGE_SURFACES.white;
    const frame = options.frameSurface === "plain" ? null : FRAME_SURFACES[options.frameSurface] || FRAME_SURFACES.mist;
    const mix = (ink, ratio, fallback) => resolveCssColor(
      `color-mix(in oklab, ${ink} ${ratio}%, ${base.bg})`, fallback,
    );

    base.page = page;
    base.stagePad = page || !frame ? 0 : STAGE_PAD;
    base.stageStops = base.stagePad ? frame[index] : null;
    if (page) {
      base.bg = paper[index];
      base.bg2 = mix(base.fg, 5, app.isDark ? "#292826" : "#eeebe5");
      base.bg3 = mix(base.fg, 10, app.isDark ? "#32312f" : "#e7e3dc");
      base.line = mix(base.fg, 16, app.isDark ? "#494742" : "#d0cbc2");
      base.line2 = mix(base.fg, 24, app.isDark ? "#5e5b55" : "#bbb5ab");
      base.codeBg = base.bg2;
      base.stamp = app.isDark ? "#ed9b86" : "#9b4031";
      base.round = 0.35;
      base.sans = options.pageFont === "serif"
        ? '"Songti SC", "Source Han Serif SC", "Noto Serif CJK SC", "Noto Serif SC", SimSun, Georgia, serif'
        : SKIN_PRESETS.default.sans;
    }
    base.marker ||= base.fg3;
    base.stageBg = base.stageStops?.[0] || base.bg;
    base.cardBg = base.bg;
    base.userBg = page ? base.bg : mix(base.fg, 8, app.isDark ? "#232327" : "#eeeff1");
    base.userFg = page ? base.fg2 : base.fg;
    base.redactBg = mix(base.fg, 10, app.isDark ? "#242429" : "#e5e5e1");
    base.redactStripe = mix(base.fg, 16, app.isDark ? "#2e2e35" : "#d8d8d3");
    base.redactFg = base.fg2;
    base.skin = app.skin;
    base.theme = app.theme;
    base.isDark = app.isDark;
    return base;
  }

  /* ──────────────────────────────────────────────────────────────────────────
     2. Auto-Sanitization (Sensitive Token / Secret / IP / Email / Path)
     ────────────────────────────────────────────────────────────────────────── */
  const SENSITIVE_PATTERNS = [
    // Authorization headers (with or without Bearer/Basic/Token prefix, quoted or unquoted)
    /(?:["']?)\bAuthorization\b(?:["']?)\s*[:=：＝]\s*(?:"(?:\\.|[^"\\\r\n])+"|'(?:\\.|[^'\\\r\n])+'|`[^`\r\n]+`|(?:(?:Bearer|Basic|Token|Digest|ApiKey|HMAC|AWS4-HMAC-SHA256)\s+)?[^\s,;'"`}\]，。；、）)】]+)/gi,
    // Standalone Bearer / Basic auth headers
    /\b(?:Bearer|Basic)\s+[A-Za-z0-9._~+/=-]{8,}/g,
    // Known provider API keys & tokens
    /\b(?:sk-(?:proj-|ant-)?[A-Za-z0-9_-]{8,}|gh[pousr]_[A-Za-z0-9]{10,}|github_pat_[A-Za-z0-9_]{16,}|xox[baprs]-[A-Za-z0-9-]{8,}|AKIA[0-9A-Z]{12,}|AIza[0-9A-Za-z_-]{20,}|glpat-[A-Za-z0-9_-]{12,}|npm_[A-Za-z0-9]{16,})\b/g,
    // JWT tokens
    /\beyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\b/g,
    // URL userinfo credentials (https://user:pass@host)
    /(?<=:\/\/)[^\s/@:]+:[^\s/@]+@/g,
    // Sensitive URL query parameters (?token=..., &api_key=..., &sig=...)
    /(?<=[?&])(?:api[_-]?key|access[_-]?token|access[_-]?key|auth[_-]?token|refresh[_-]?token|id[_-]?token|session[_-]?token|client[_-]?secret|token|secret|password|passwd|pwd|pw|key|sig|signature|auth|session|credential|cookie)=[^&\s'"`<>#]+/gi,
    // Key-value secret assignments (unquoted, single/double/backtick-quoted, JSON keys, spaced keys, full-width colon/equals)
    /(?:["']?)\b(?:api[\s_-]?key|access[\s_-]?token|access[\s_-]?key|auth[\s_-]?token|refresh[\s_-]?token|id[\s_-]?token|session[\s_-]?token|client[\s_-]?secret|app[\s_-]?secret|secret[\s_-]?key|private[\s_-]?key|signing[\s_-]?key|webhook[\s_-]?secret|signing[\s_-]?secret|x[\s_-]?api[\s_-]?key|x[\s_-]?auth[\s_-]?token|passphrase|password|passwd|pwd|pw|token|secret)\b(?:["']?)\s*[:=：＝]\s*(?:"(?:\\.|[^"\\\r\n])+"|'(?:\\.|[^'\\\r\n])+'|`[^`\r\n]+`|[^\s,;'"`}\]，。；、）)】]+)/gi,
    // Chinese key-value secret assignments (quoted or any non-whitespace bare value, ASCII or CJK)
    /(?:密码|口令|密钥|秘钥|令牌)\s*[:=：＝]\s*(?:"(?:\\.|[^"\\\r\n])+"|'(?:\\.|[^'\\\r\n])+'|`[^`\r\n]+`|[^\s,;'"`}\]，。；、）)】]+)/g,
    // Private, loopback & link-local IPv4 (with optional port)
    /\b(?:10\.\d{1,3}\.\d{1,3}\.\d{1,3}|172\.(?:1[6-9]|2\d|3[01])\.\d{1,3}\.\d{1,3}|192\.168\.\d{1,3}\.\d{1,3}|127\.0\.0\.1|0\.0\.0\.0|169\.254\.\d{1,3}\.\d{1,3})(?::\d{1,5})?\b/g,
    // Email addresses (including single-char & TLD-less local/internal hostnames like root@a, root@localhost, user@ip-10-0-0-1)
    /\b[A-Za-z0-9._%+-]+@(?:(?:[A-Za-z0-9-]+\.)+[A-Za-z]{2,}|localhost|(?!(?:latest|next|beta|alpha|canary|stable|nightly|rc\d*|v?\d[\w.-]*)\b)[A-Za-z][A-Za-z0-9-]*)\b/gi,
    // MAC addresses (colon, hyphen, or Cisco dotted quad)
    /\b(?:(?:[0-9a-fA-F]{2}[:-]){5}[0-9a-fA-F]{2}|(?:[0-9a-fA-F]{4}\.){2}[0-9a-fA-F]{4})\b/g,
    // Private Unix & repo-relative paths
    /(?:~\/|\/(?:Users|home|data\d*|var|etc|opt|srv|tmp|mnt|root)\/|\.\.?\/|(?:src|pkg|internal|cmd|web|app|lib|config|migration|scripts)\/)[\w@./:+~-]+/g,
    // Windows drive paths
    /[A-Za-z]:\\(?:[^\s\\'"`<>|]+\\)+[^\s\\'"`<>|]*/g,
    // DB schema.table, git branch prefixes, uppercase env assignments (quoted or unquoted, ASCII or full-width equals)
    /\bpublic\.[a-zA-Z_][\w]*/g,
    /\b(?:feat|fix|chore|hotfix|release)\/[A-Za-z0-9._/-]+/g,
    /\b[A-Z][A-Z0-9_]{3,}\s*[=＝]\s*(?:"(?:\\.|[^"\\\r\n])+"|'(?:\\.|[^'\\\r\n])+'|`[^`\r\n]+`|[^\s,;'"`}\]，。；、）)】]+)/g,
  ];

  const TRAILING_SECRET_KEY_RE = /(?:(?:["']?)\b(?:api[\s_-]?key|access[\s_-]?token|access[\s_-]?key|auth[\s_-]?token|refresh[\s_-]?token|id[\s_-]?token|session[\s_-]?token|client[\s_-]?secret|app[\s_-]?secret|secret[\s_-]?key|private[\s_-]?key|signing[\s_-]?key|webhook[\s_-]?secret|signing[\s_-]?secret|authorization|x[\s_-]?api[\s_-]?key|x[\s_-]?auth[\s_-]?token|passphrase|password|passwd|pwd|pw|token|secret)\b(?:["']?)\s*[:=：＝]\s*|(?:密码|口令|密钥|秘钥|令牌)\s*[:=：＝]\s*)$/i;
  const TRAILING_ENV_ASSIGN_RE = /\b[A-Z][A-Z0-9_]{3,}\s*[=＝]\s*$/;
  const SECRET_KEY_LABEL_RE = /^(?:api[\s_-]?key|access[\s_-]?token|access[\s_-]?key|auth[\s_-]?token|refresh[\s_-]?token|id[\s_-]?token|session[\s_-]?token|client[\s_-]?secret|app[\s_-]?secret|secret[\s_-]?key|private[\s_-]?key|signing[\s_-]?key|webhook[\s_-]?secret|signing[\s_-]?secret|authorization|x[\s_-]?api[\s_-]?key|x[\s_-]?auth[\s_-]?token|passphrase|password|passwd|pwd|pw|token|secret|credential|credentials|密码|口令|密钥|秘钥|令牌)$/i;

  function isSensitiveKeyLabel(raw) {
    const clean = String(raw || "")
      .trim()
      .replace(/^(?:\*\*|__|~~|==|[*_`"'《「【(]+)+/, "")
      .replace(/(?:\*\*|__|~~|==|[*_`"'》」】):：=＝]+)+$/, "")
      .trim();
    return !!clean && SECRET_KEY_LABEL_RE.test(clean);
  }

  function shouldMaskTableCell(blk, row, ci, sanitize) {
    if (!sanitize) return false;
    const val = String(row?.cells?.[ci] ?? "").trim();
    if (!val) return false;
    if (isSensitiveKeyLabel(blk?.headers?.[ci])) return true;
    if (ci > 0 && isSensitiveKeyLabel(row?.cells?.[ci - 1])) return true;
    return false;
  }

  function sanitizePlainText(raw, sanitize = false) {
    const s = String(raw ?? "");
    if (!sanitize || !s) return s;
    return splitSensitiveSegments(s, true).map((seg) => seg.text).join("");
  }

  function splitSensitiveSegments(text, sanitize) {
    const s = String(text ?? "");
    if (!sanitize || !s) return [{ kind: "text", text: s }];
    const ranges = [];
    for (const re of SENSITIVE_PATTERNS) {
      re.lastIndex = 0;
      let m;
      while ((m = re.exec(s)) !== null) {
        if (!m[0]) break;
        ranges.push([m.index, m.index + m[0].length]);
      }
    }
    if (!ranges.length) return [{ kind: "text", text: s }];
    ranges.sort((a, b) => a[0] - b[0] || b[1] - a[1]);
    const merged = [];
    for (const [start, end] of ranges) {
      if (!merged.length || start > merged[merged.length - 1][1]) {
        merged.push([start, end]);
      } else if (end > merged[merged.length - 1][1]) {
        merged[merged.length - 1][1] = end;
      }
    }
    const out = [];
    let pos = 0;
    for (const [start, end] of merged) {
      if (start > pos) out.push({ kind: "text", text: s.slice(pos, start) });
      out.push({ kind: "masked", text: "•••" });
      pos = end;
    }
    if (pos < s.length) out.push({ kind: "text", text: s.slice(pos) });
    return out;
  }

  function isSensitiveInlineCode(code) {
    const c = String(code || "");
    if (!c) return false;
    for (const re of SENSITIVE_PATTERNS) {
      re.lastIndex = 0;
      if (re.test(c)) return true;
    }
    return /(?:^|\/)[A-Za-z0-9._-]+\.[a-z0-9]{1,6}:\d+$/i.test(c)
      || /^(?:GET|POST|PUT|PATCH|DELETE)\s+\/\S+/.test(c);
  }

  function isValidInlineDollar(str, startIdx, endIdx, inner) {
    if (!inner || /\s/.test(inner[0]) || /\s/.test(inner[inner.length - 1])) return false;
    if (startIdx > 0 && /[A-Za-z0-9_$\\]/.test(str[startIdx - 1])) return false;
    if (endIdx < str.length && /[A-Za-z0-9_${]/.test(str[endIdx])) return false;
    return window.duomuMarkdownMath.isInlineDollarMath(inner);
  }

  const inlineTags = { bold: "strong", italic: "em", strike: "del", mark: "mark", link: "span" };
  const delimiterStyle = { "*": "italic", "_": "italic", "**": "bold", "__": "bold", "~~": "strike", "==": "mark" };

  function parseShareInline(source, sanitize) {
    // Code, link destinations and escapes are atomic. Asterisks and underscores
    // inside them never take part in emphasis delimiter matching.
    const syntax = /(?<!\x60)(?<ticks>\x60+)(?!\x60)(?<code>[^\n]+?)(?<!\x60)\k<ticks>(?!\x60)|\[image:(?<image>[^\]\n]+)\]|<kbd>(?<kbd>[^<\n]+)<\/kbd>|!?\[(?<label>[^\]\n]*)\]\((?:[^()\s]|\([^()\s]*\))+\)|\[\[(?<wiki>[^|\]\n]+)\|[^\]\n]+\]\]|(?<br><br[ \t]*\/?>|\n)|\\(?<escaped>[!-/:-@[-\x60{-~])|\$(?<math>[^$\n]+)\$|(?<delimiter>\*+|_+|~~|==)/gi;
    const root = [];
    const frames = [{ parts: root }];
    const current = () => frames.at(-1).parts;
    const appendText = (parts, text) => {
      if (!text) return;
      if (parts.at(-1)?.kind === "text") parts.at(-1).text += text;
      else parts.push({ kind: "text", text });
    };
    const appendValue = (parts, value) => {
      const prev = parts.at(-1);
      const tail = sanitize && prev?.kind === "text" &&
        (prev.text.match(TRAILING_SECRET_KEY_RE) || prev.text.match(TRAILING_ENV_ASSIGN_RE));
      if (tail) {
        prev.text = prev.text.slice(0, tail.index);
        parts.push({ kind: "masked", text: "•••" });
      } else {
        parts.push(value);
      }
    };
    const codeToken = (kind, text) => sanitize && isSensitiveInlineCode(text)
      ? { kind: "masked", text: "•••" }
      : { kind, text };
    const unwind = () => {
      const frame = frames.pop();
      appendText(current(), frame.marker);
      const parts = current();
      for (const part of frame.parts) {
        if (part.kind === "text") appendText(parts, part.text);
        else parts.push(part);
      }
    };
    let pos = 0;
    for (let match; (match = syntax.exec(source)); ) {
      const { ticks, code, image, kbd, label, wiki, br, escaped, math, delimiter } = match.groups;
      if (math !== undefined && !isValidInlineDollar(source, match.index, syntax.lastIndex, math)) {
        syntax.lastIndex = match.index + 1;
        continue;
      }
      appendText(current(), source.slice(pos, match.index));
      pos = syntax.lastIndex;

      if (delimiter) {
        const before = source[match.index - 1] ?? "";
        const after = source[pos] ?? "";
        const intraword = delimiter[0] === "_" && /[\p{L}\p{N}]/u.test(before) && /[\p{L}\p{N}]/u.test(after);
        const canClose = !intraword && /\S/.test(before);
        const canOpen = !intraword && /\S/.test(after);
        let remaining = delimiter;
        while (remaining && canClose) {
          const exact = frames.findLastIndex((frame) => frame.marker === remaining);
          const open = exact >= 0 ? exact : frames.findLastIndex((frame) => frame.marker && remaining.startsWith(frame.marker));
          if (open < 0) break;
          while (frames.length - 1 > open) unwind();
          const frame = frames.pop();
          remaining = remaining.slice(frame.marker.length);
          appendValue(current(), { style: delimiterStyle[frame.marker], parts: frame.parts });
        }
        if (canOpen && remaining.length <= 3 && frames.length < MAX_INLINE_NESTING) {
          for (const marker of remaining.length === 3 ? [remaining.slice(0, 2), remaining[0]] : [remaining]) {
            if (Object.hasOwn(delimiterStyle, marker)) frames.push({ marker, parts: [] });
          }
        } else {
          appendText(current(), remaining);
        }
      } else if (br) {
        while (frames.length > 1) unwind();
        root.push({ kind: "break", text: "\n" });
      } else if (escaped !== undefined) {
        appendText(current(), escaped);
      } else if (code !== undefined) {
        const text = ticks.length > 1 && code.trim() && code.startsWith(" ") && code.endsWith(" ") ? code.slice(1, -1) : code;
        appendValue(current(), codeToken("code", text));
      } else if (image !== undefined) {
        const name = sanitize ? "•••" : image.split("/").pop() || tx("shareCard.imageLabel", "图片");
        current().push({ kind: "code", text: tx("shareCard.imageChip", "图片 · {name}", { name }) });
      } else if (label !== undefined || wiki !== undefined) {
        const text = label || wiki || tx("shareCard.imageLabel", "图片");
        // Link labels have their own inline scope. The destination never reaches
        // the PNG or becomes an active link in the editable preview.
        appendValue(current(), { style: "link", parts: parseShareInline(text, sanitize) });
      } else if (kbd !== undefined) {
        appendValue(current(), codeToken("kbd", kbd));
      } else if (math !== undefined) {
        appendValue(current(), codeToken("code", math.trim()));
      }
    }
    appendText(current(), source.slice(pos));
    while (frames.length > 1) unwind();

    return root;
  }

  function tokenizeInline(raw, sanitize = false) {
    const tokens = [];
    const frames = [{ parts: parseShareInline(String(raw ?? ""), sanitize).values(), styles: [] }];
    while (frames.length) {
      const { parts, styles } = frames.at(-1);
      const next = parts.next();
      if (next.done) { frames.pop(); continue; }
      const part = next.value;
      if (part.parts) {
        frames.push({ parts: part.parts.values(), styles: styles.includes(part.style) ? styles : [...styles, part.style] });
        continue;
      }
      if (part.kind === "masked" || part.kind === "break") {
        tokens.push(part);
        continue;
      }
      const segments = part.kind === "text" ? splitSensitiveSegments(part.text, sanitize) : [part];
      for (const seg of segments) {
        if (!seg.text) continue;
        if (seg.kind === "masked" || !styles.length) tokens.push(seg);
        else if (seg.kind === "text" && styles.length === 1) tokens.push({ kind: styles[0], text: seg.text });
        else tokens.push({ ...seg, styles });
      }
    }
    return tokens;
  }

  function hasInlineStyle(token, style) {
    return token.kind === style || token.styles?.includes(style);
  }

  function renderInlineHtml(raw, sanitize = false) {
    return tokenizeInline(raw, sanitize).map((tok) => {
      if (tok.kind === "masked") return '<span class="sc-sens-mask" aria-label="masked">•••</span>';
      if (tok.kind === "break") return "<br>";
      let html = esc(tok.text);
      if (tok.kind === "code") html = '<code class="sc-inline-code">' + html + '</code>';
      if (tok.kind === "kbd") html = '<kbd class="sc-kbd">' + html + '</kbd>';
      const styles = tok.styles || (Object.hasOwn(inlineTags, tok.kind) ? [tok.kind] : []);
      for (const style of styles.slice().reverse()) {
        const tag = inlineTags[style];
        const attr = style === "link" ? ' class="sc-inline-link"' : style === "mark" ? ' class="sc-mark"' : "";
        html = '<' + tag + attr + '>' + html + '</' + tag + '>';
      }
      return html;
    }).join("");
  }

  function renderCodeLineHtml(raw, sanitize = false) {
    if (!sanitize) return esc(raw);
    return splitSensitiveSegments(raw, true).map((seg) => (
      seg.kind === "masked"
        ? `<span class="sc-sens-mask" aria-label="masked">•••</span>`
        : esc(seg.text)
    )).join("");
  }

  /* ──────────────────────────────────────────────────────────────────────────
     3. Duomu Markdown & Rich Block Parser
     ────────────────────────────────────────────────────────────────────────── */
  const CALLOUT_LABELS = {
    NOTE: ["rich.callout.NOTE", "备注"],
    TIP: ["rich.callout.TIP", "提示"],
    IMPORTANT: ["rich.callout.IMPORTANT", "重要"],
    WARNING: ["rich.callout.WARNING", "警告"],
    CAUTION: ["rich.callout.CAUTION", "谨慎"],
  };
  const TIMELINE_STATES = {
    done: ["rich.step.done", "已完成"],
    failed: ["rich.step.failed", "失败"],
    running: ["rich.step.running", "进行中"],
    pending: ["rich.step.pending", "待开始"],
  };

  function parseKpiBlock(raw) {
    const items = [];
    for (const rawLine of String(raw || "").split("\n")) {
      const line = rawLine.trim().replace(/^[-*•]\s+/, "");
      if (!line) continue;
      if (/^\|?\s*:?-{2,}:?\s*(\|\s*:?-{2,}:?\s*)*\|?$/.test(line)) continue;
      let label = "", value = "", note = "";
      if (line.includes("|")) {
        const parts = line.replace(/^\|/, "").replace(/\|$/, "").split(/(?<!\\)\|/).map((s) => s.trim().replace(/\\\|/g, "|"));
        if (parts.length < 2) continue;
        label = parts[0];
        value = parts[1];
        note = parts.slice(2).filter(Boolean).join(" · ");
      } else {
        const cm = line.match(/^([^:：]+?)\s*[:：]\s*(.+)$/);
        if (!cm) continue;
        label = cm[1].trim();
        value = cm[2].trim();
      }
      if (!label || !value) continue;
      const n = note.trim();
      const tone = /^(?:[+↑▲↗])/.test(n) ? "pos" : (/^(?:[-−↓▼↘])/.test(n) ? "neg" : "");
      items.push({ label, value, note: n, tone });
    }
    return items.length ? items : null;
  }

  function parseTimelineBlock(raw) {
    const items = [];
    for (const rawLine of String(raw || "").split("\n")) {
      const line = rawLine.trim();
      if (!line) continue;
      // Duomu syntax: done|failed|running|pending | text
      if (line.includes("|")) {
        const parts = line.split(/(?<!\\)\|/).map((s) => s.trim().replace(/\\\|/g, "|"));
        const st = parts[0]?.toLowerCase();
        if (Object.hasOwn(TIMELINE_STATES, st) && parts[1]) {
          items.push({ state: st, text: parts.slice(1).join(" · ") });
          continue;
        }
      }
      // Also support checklist step format: [x] Title | Note
      const m = line.match(/^(?:(?:[-*•]|\d+[.)])\s+)?\[([xX~*! ])\]\s+(.+)$/);
      if (m) {
        const sig = m[1];
        const state = (sig === "x" || sig === "X") ? "done"
          : (sig === "~" || sig === "*") ? "running"
          : sig === "!" ? "failed"
          : "pending";
        const parts = m[2].trim().split(/(?<!\\)\|/).map((s) => s.trim().replace(/\\\|/g, "|"));
        items.push({ state, text: parts.filter(Boolean).join(" · ") });
      }
    }
    return items.length ? items : null;
  }

  function computeDiffCounts(lines) {
    let added = 0, removed = 0;
    for (const line of lines) {
      if (line.startsWith("+++ ") || line.startsWith("--- ")) continue;
      if (line.startsWith("+")) added++;
      else if (line.startsWith("-")) removed++;
    }
    return { added, removed };
  }

  function stripUserAttachHeader(rawText) {
    const s = String(rawText ?? "").replace(/\r\n?/g, "\n");
    const m = s.match(/^(?:Attached files?|附件):\s*\n((?:[ \t]*[-•]\s+.+\n?)+)(?:\n([\s\S]*))?$/i);
    if (!m) return { body: s, attachCount: 0 };
    const paths = m[1].trim().split("\n").filter(Boolean);
    return { body: (m[2] || "").trim(), attachCount: paths.length };
  }

  const tableSeparator = /^\s*\|?\s*:?-+:?\s*(?:\|\s*:?-+:?\s*)*\|?\s*$/;
  const horizontalRule = /^ {0,3}([-*_])(?:[ \t]*\1){2,}[ \t]*$/;

  function isTableSepLine(line) {
    return line.includes("|") && tableSeparator.test(line);
  }

  function tableDirections(separators, rows, count) {
    return Array.from({ length: count }, (_, index) => {
      const sep = separators[index] || "";
      if (sep.endsWith(":")) return sep.startsWith(":") ? "center" : "right";
      if (sep.startsWith(":")) return "left";
      const values = rows.map((row) => row.cells[index]).filter(Boolean);
      return values.length && values.every((value) => window.duomuMarkdown.isTableNumber(value)) ? "right" : "left";
    });
  }

  function matchFenceOpen(line) {
    const m = line.match(/^( {0,3})(`{3,}|~{3,})(.*)$/);
    if (!m || (m[2][0] === "`" && m[3].includes("`"))) return null;
    return m;
  }

  function stripFencedCodeBlocks(text, replacement) {
    const openFence = /^( {0,3})(`{3,}|~{3,})([^\n]*)$/gm;
    let result = "", cursor = 0, open;
    while ((open = openFence.exec(text))) {
      const [line, , fence, info] = open;
      if (fence[0] === "`" && info.includes("`")) continue;
      const contentStart = open.index + line.length + 1;
      const closeFence = new RegExp("^ {0,3}" + fence[0] + "{" + fence.length + ",}[ \\t]*$", "gm");
      closeFence.lastIndex = contentStart;
      const close = closeFence.exec(text);
      result += text.slice(cursor, open.index) + replacement;
      if (!close) return result;
      cursor = openFence.lastIndex = close.index + close[0].length;
    }
    return result + text.slice(cursor);
  }

  function parseUserMessage(entry, prefix, files, hideUser) {
    const { body, attachCount } = stripUserAttachHeader(entry?.text || "");
    const { quotes, text } = window.duomuFileQuotes?.parseSent(body.trimStart()) ?? { quotes: [], text: body };
    const blocks = quotes.map((q, index) => ({
      type: "quote", rid: prefix + "-q" + index,
      title: hideUser && q.kind === "chat" ? "" : q.label + " · " + q.location,
      text: q.snippet, note: q.note,
    }));
    const chunks = text.trim().match(/(?:^[ \t]*>[^\n]*(?:\n|$))+|(?:(?!^[ \t]*>)[^\n]+(?:\n|$))+/gm) || [];
    for (const [index, chunk] of chunks.entries()) {
      const quoted = /^[ \t]*>/.test(chunk);
      blocks.push({
        type: quoted ? "quote" : "paragraph",
        rid: prefix + "-p" + index,
        text: (quoted ? chunk.replace(/^[ \t]*>[ \t]?/gm, "") : chunk).trimEnd(),
      });
    }
    if (attachCount || files.length) {
      blocks.push({ type: "attach", rid: prefix + "-att", count: Math.max(attachCount, files.length),
        names: files.map((f) => f?.name).filter(Boolean) });
    }
    return blocks.length ? blocks : [{ type: "paragraph", rid: prefix + "-p0", text: "…" }];
  }

  const listMarker = /^([ \t]*)([-*+•]|\d{1,9}[.)])[ \t]+(.+)$/;
  const listTask = /^\[([ xX])\](?:\s+|$)(.*)$/;
  const listIndentStep = 16;

  function parseList(lines, start, rid) {
    const items = [];
    const indents = [];
    const numbers = [];
    let end = start;
    for (; end < lines.length; end++) {
      const marker = listMarker.exec(lines[end]);
      if (horizontalRule.test(lines[end])) break;
      if (!marker) {
        const previous = items.at(-1);
        const line = lines[end].replace(/\t/g, "    ");
        const continuation = /^ +/.exec(line)?.[0].length ?? 0;
        if (line.trim() && continuation > indents.at(-1) && !matchFenceOpen(line) && !/^ +(?:#{1,4} |>|[~\x60]{3,})/.test(line)) {
          previous.text += "\n" + line.trim();
          continue;
        }
        let next = end;
        while (next < lines.length && !lines[next].trim()) next++;
        if (next > end && listMarker.test(lines[next] || "") && !horizontalRule.test(lines[next])) {
          end = next - 1;
          continue;
        }
        break;
      }
      const [, whitespace, label, raw] = marker;
      const indent = whitespace.replace(/\t/g, "    ").length;
      while (indents.at(-1) > indent) indents.pop();
      if (indents.at(-1) !== indent) indents.push(indent);
      const depth = indents.length - 1;
      numbers.length = depth + 1;
      const firstNumber = /^\d/.test(label) ? parseInt(label, 10) : null;
      const number = firstNumber === null ? null : numbers[depth] === undefined ? firstNumber : numbers[depth] + 1;
      numbers[depth] = number ?? undefined;
      const task = listTask.exec(raw);
      items.push({
        rid: rid + "-i" + items.length,
        text: (task ? task[2] : raw).trimEnd(),
        depth,
        marker: number === null ? "" : number + label.at(-1),
        task: task ? task[1] === " " ? "todo" : "done" : "",
      });
    }
    return { items, end };
  }

  const CALLOUT_BLOCK_HINT = /(?:^|\n)[ \t]*(?:[-*+•][ \t]+|\d{1,9}[.)][ \t]+|#{1,4}[ \t]+|(?:`{3,}|~{3,})|\$\$|\\\[|<details\b)|(?:\n[ \t]*\n)/i;

  function hasCalloutBlockContent(text) {
    if (!text) return false;
    if (CALLOUT_BLOCK_HINT.test(text)) return true;
    const ls = text.split("\n");
    for (let k = 0; k + 1 < ls.length; k++) {
      if (ls[k].includes("|") && isTableSepLine(ls[k + 1])) return true;
    }
    return false;
  }

  const ASCII_PUNCT = /[!"#$%&'()*+,\-./:;<=>?@[\\\]^_`{|}~]/;

  function isParagraphInterruptLine(lines, li) {
    const s = lines[li];
    if (!s || !s.trim()) return true;
    if (matchFenceOpen(s)) return true;
    if (horizontalRule.test(s)) return true;
    if (listMarker.test(s)) return true;
    if (/^ {0,3}#{1,6}(?:[ \t]+|$)/.test(s)) return true;
    if (/^\s*>/.test(s)) return true;
    if (/^\s*(?:\$\$|\\\[)/.test(s)) return true;
    if (/^\s*(?:\[image:[^\]]+\]\s*)+$/.test(s)) return true;
    if (/^ {0,3}<(?:details|summary)(?:\s+[^>]*)?>/i.test(s) || /^ {0,3}<\/summary>/i.test(s)) return true;
    if (s.includes("|") && li + 1 < lines.length && isTableSepLine(lines[li + 1])) return true;
    return false;
  }

  function maskSameLineDetailsCode(str, startCol = 0) {
    let masked = startCol > 0 ? " ".repeat(startCol) : "";
    let i = startCol;
    while (i < str.length) {
      if (str[i] === "\\" && i + 1 < str.length && ASCII_PUNCT.test(str[i + 1])) {
        masked += "  ";
        i += 2;
        continue;
      }
      if (str[i] === "`") {
        let endTicks = i;
        while (endTicks < str.length && str[endTicks] === "`") endTicks++;
        const tickLen = endTicks - i;
        let k = endTicks;
        let found = -1;
        while (k < str.length) {
          if (str[k] === "`") {
            let m = k;
            while (m < str.length && str[m] === "`") m++;
            if (m - k === tickLen) { found = m; break; }
            k = m;
          } else {
            k++;
          }
        }
        if (found !== -1) {
          masked += " ".repeat(found - i);
          i = found;
          continue;
        }
        masked += str.slice(i, endTicks);
        i = endTicks;
        continue;
      }
      masked += str[i++];
    }
    return masked;
  }

  function hasRemainingCloseForDepth(lines, fromLine, fromCol, neededDepth) {
    let depth = neededDepth;
    let fenceClose = null;
    const tagRe = /<details(?:\s+[^>]*)?>|<\/details>/gi;
    const closeTagRe = /<\/details>/gi;
    for (let li = fromLine; li < lines.length; li++) {
      const s = lines[li];
      if (fenceClose) {
        if (fenceClose.test(s)) fenceClose = null;
        continue;
      }
      const startCol = li === fromLine ? fromCol : 0;
      if (startCol === 0) {
        const fmInner = matchFenceOpen(s);
        if (fmInner) {
          fenceClose = new RegExp(`^ {0,3}${fmInner[2][0]}{${fmInner[2].length},}[ \\t]*$`);
          continue;
        }
        if (/^\s*>/.test(s)) continue;
      }
      const masked = maskSameLineDetailsCode(s, startCol);
      if (startCol === 0 && /^ {0,3}<details(?:\s+[^>]*)?>/i.test(masked)) {
        tagRe.lastIndex = 0;
        let m;
        while ((m = tagRe.exec(masked)) !== null) {
          if (m[0][1] === "/") {
            depth = Math.max(0, depth - 1);
            if (depth === 0) return true;
          } else {
            depth++;
          }
        }
        continue;
      }
      let leadEnd = 0;
      const leadClose = masked.match(/^\s*(?:<\/details>\s*)+/i);
      if (leadClose) {
        leadEnd = leadClose[0].length;
        closeTagRe.lastIndex = 0;
        while (closeTagRe.exec(leadClose[0]) !== null) {
          depth = Math.max(0, depth - 1);
          if (depth === 0) return true;
        }
      }
      const trailClose = masked.slice(leadEnd).match(/(?:<\/details>\s*)+$/i);
      if (trailClose) {
        closeTagRe.lastIndex = 0;
        while (closeTagRe.exec(trailClose[0]) !== null) {
          depth = Math.max(0, depth - 1);
          if (depth === 0) return true;
        }
      }
    }
    return false;
  }

  function findMatchingTicksInParagraph(lines, startLine, startCol, tickLen, currentDepth = 1) {
    let crossedClose = false;
    for (let li = startLine; li < lines.length; li++) {
      const s = lines[li];
      if (li > startLine) {
        if (isParagraphInterruptLine(lines, li)) return null;
        const lineMasked = maskSameLineDetailsCode(s, 0);
        if (/^\s*<\/details>/i.test(lineMasked) || /<\/details>\s*$/i.test(lineMasked)) {
          crossedClose = true;
        }
      }
      let k = li === startLine ? startCol : 0;
      while (k < s.length) {
        if (s[k] === "`") {
          let m = k;
          while (m < s.length && s[m] === "`") m++;
          if (m - k === tickLen) {
            if (crossedClose && !hasRemainingCloseForDepth(lines, li, m, Math.max(1, currentDepth))) {
              return null;
            }
            return { line: li, endCol: m };
          }
          k = m;
        } else {
          k++;
        }
      }
    }
    return null;
  }

  function scanDetailsBlock(lines, startIdx) {
    let tagDepth = 0;
    let fenceClose = null;
    let openCodeUntil = null;
    const tagRe = /<details(?:\s+[^>]*)?>|<\/details>/gi;
    const closeTagRe = /<\/details>/gi;

    for (let j = startIdx; j < lines.length; j++) {
      const str = lines[j];
      if (fenceClose) {
        if (fenceClose.test(str)) fenceClose = null;
        continue;
      }
      let scanStart = 0;
      if (openCodeUntil) {
        if (j < openCodeUntil.line) continue;
        scanStart = openCodeUntil.endCol;
        openCodeUntil = null;
      } else if (j > startIdx) {
        const fmInner = matchFenceOpen(str);
        if (fmInner) {
          fenceClose = new RegExp(`^ {0,3}${fmInner[2][0]}{${fmInner[2].length},}[ \\t]*$`);
          continue;
        }
        if (/^\s*>/.test(str)) continue;
      }

      // Build an equal-length masked string with backslash-escaped punctuation
      // and single/multi-line backtick code spans replaced by spaces.
      let masked = scanStart > 0 ? " ".repeat(scanStart) : "";
      let i = scanStart;
      while (i < str.length) {
        if (str[i] === "\\" && i + 1 < str.length && ASCII_PUNCT.test(str[i + 1])) {
          masked += "  ";
          i += 2;
          continue;
        }
        if (str[i] === "`") {
          let endTicks = i;
          while (endTicks < str.length && str[endTicks] === "`") endTicks++;
          const tickLen = endTicks - i;
          const match = findMatchingTicksInParagraph(lines, j, endTicks, tickLen, Math.max(1, tagDepth));
          if (match) {
            if (match.line === j) {
              masked += " ".repeat(match.endCol - i);
              i = match.endCol;
              continue;
            }
            masked += " ".repeat(str.length - i);
            openCodeUntil = match;
            break;
          }
          masked += str.slice(i, endTicks);
          i = endTicks;
          continue;
        }
        masked += str[i++];
      }

      if (scanStart === 0 && /^ {0,3}<details(?:\s+[^>]*)?>/i.test(masked)) {
        tagRe.lastIndex = 0;
        let m;
        while ((m = tagRe.exec(masked)) !== null) {
          if (m[0][1] === "/") {
            tagDepth = Math.max(0, tagDepth - 1);
            if (tagDepth === 0) {
              return { endLine: j, closed: true, closeStart: m.index, closeEnd: m.index + m[0].length };
            }
          } else {
            tagDepth++;
          }
        }
        continue;
      }

      let leadEnd = 0;
      const leadClose = masked.match(/^\s*(?:<\/details>\s*)+/i);
      if (leadClose) {
        leadEnd = leadClose[0].length;
        closeTagRe.lastIndex = 0;
        let cm;
        while ((cm = closeTagRe.exec(leadClose[0])) !== null) {
          tagDepth = Math.max(0, tagDepth - 1);
          if (tagDepth === 0) {
            return { endLine: j, closed: true, closeStart: cm.index, closeEnd: cm.index + cm[0].length };
          }
        }
      }

      const rest = masked.slice(leadEnd);
      const trailClose = rest.match(/(?:<\/details>\s*)+$/i);
      if (trailClose) {
        const base = leadEnd + trailClose.index;
        closeTagRe.lastIndex = 0;
        let cm;
        while ((cm = closeTagRe.exec(trailClose[0])) !== null) {
          tagDepth = Math.max(0, tagDepth - 1);
          if (tagDepth === 0) {
            return { endLine: j, closed: true, closeStart: base + cm.index, closeEnd: base + cm.index + cm[0].length };
          }
        }
      }
    }
    return { endLine: lines.length - 1, closed: false, closeStart: -1, closeEnd: -1 };
  }

  function parseBlockLines(lines, msgPrefix, opts = {}) {
    const maxCodeLines = opts.maxCodeLines || MAX_CODE_LINES;
    const entry = opts.entry || null;
    const depth = opts._depth || 0;
    const isNested = depth > 0;
    const mediaSeq = opts._mediaSeq || { mermaid: 0, svg: 0, html: 0 };
    const nestedMediaSeq = opts._nestedMediaSeq || { mermaid: 0, svg: 0, html: 0 };
    const blocks = [];
    let workLines = lines;
    let bi = 0;
    let i = 0;

    while (i < workLines.length) {
      const line = workLines[i];
      if (!line.trim()) { i++; continue; }

      // Fenced blocks: kpi, timeline, mermaid, svg, html card/preview, code
      const fm = matchFenceOpen(line);
      if (fm) {
        const indent = fm[1];
        const fenceChar = fm[2][0];
        const fenceLen = fm[2].length;
        const info = (fm[3] || "").trim();
        const closeRe = new RegExp(`^ {0,3}${fenceChar}{${fenceLen},}[ \\t]*$`);
        const indentRe = indent ? new RegExp(`^ {1,${indent.length}}`) : null;
        const codeLines = [];
        i++;
        while (i < workLines.length && !closeRe.test(workLines[i])) {
          codeLines.push(indentRe ? workLines[i].replace(indentRe, "") : workLines[i]);
          i++;
        }
        if (i < workLines.length) i++;
        const rawCode = codeLines.join("\n");
        const tokens = info ? info.split(/\s+/) : [];
        let tag = (tokens[0] || "").toLowerCase().replace(/^language-/, "");
        let labelTokens = tokens.slice(1);
        if (tag === "html" && /^(?:card|preview)$/i.test(labelTokens[0] || "")) {
          tag = "html-card";
          labelTokens = labelTokens.slice(1);
        }
        const title = labelTokens.join(" ").trim();
        const rid = `${msgPrefix}-b${bi++}`;

        if ((tag === "kpi" || tag === "metrics") && rawCode.trim()) {
          const items = parseKpiBlock(rawCode);
          if (items) {
            blocks.push({
              type: "kpi",
              rid,
              items: items.map((it, ki) => ({ ...it, rid: `${rid}-k${ki}` })),
            });
            continue;
          }
        }
        if ((tag === "timeline" || tag === "steps") && rawCode.trim()) {
          const items = parseTimelineBlock(rawCode);
          if (items) {
            blocks.push({
              type: "timeline",
              rid,
              items: items.map((st, si) => ({ ...st, rid: `${rid}-st${si}` })),
            });
            continue;
          }
        }
        if ((tag === "mermaid" || tag === "svg" || tag === "html-card") && rawCode.trim()) {
          const mediaKind = tag === "html-card" ? "html" : tag;
          const seqMap = isNested ? nestedMediaSeq : mediaSeq;
          const idx = seqMap[mediaKind]++;
          blocks.push({
            type: "media",
            rid,
            mediaKind,
            mediaKey: `${entryIdOf(entry)}:${mediaKind}:${isNested ? `n${idx}` : idx}`,
            mediaIndex: isNested ? -1 : idx,
            nested: isNested,
            title,
            source: rawCode,
          });
          continue;
        }
        const capped = codeLines.slice(0, maxCodeLines);
        blocks.push({
          type: "code",
          rid,
          lang: tag || info || "code",
          diff: tag === "diff" ? computeDiffCounts(codeLines) : null,
          lines: capped.map((ln, li) => ({ rid: `${rid}-ln${li}`, text: ln })),
          omittedLines: Math.max(0, codeLines.length - capped.length),
        });
        continue;
      }

      // Display math block ($$...$$ or \[...\])
      const trimmed = line.trim();
      if (trimmed.startsWith("$$") || trimmed.startsWith("\\[")) {
        const isDollar = trimmed.startsWith("$$");
        const closeTok = isDollar ? "$$" : "\\]";
        if (trimmed.length > 4 && trimmed.endsWith(closeTok)) {
          const expr = trimmed.slice(2, -2).trim();
          if (expr) {
            blocks.push({ type: "math", rid: `${msgPrefix}-b${bi++}`, text: expr });
            i++;
            continue;
          }
        }
        let j = i + 1;
        const inner = [trimmed.slice(2)];
        let found = false;
        while (j < workLines.length) {
          const rt = workLines[j].trimEnd();
          if (rt.endsWith(closeTok)) {
            inner.push(rt.slice(0, -2));
            found = true;
            break;
          }
          inner.push(workLines[j]);
          j++;
        }
        if (found) {
          const expr = inner.join("\n").trim();
          if (expr) {
            blocks.push({ type: "math", rid: `${msgPrefix}-b${bi++}`, text: expr });
            i = j + 1;
            continue;
          }
        }
      }

      // <details> block (supports nested <details>, escaped tags, multi-line inline code, and full block-level Markdown body)
      if (/^ {0,3}<details(?:\s+[^>]*)?>/i.test(line)) {
        const scanned = scanDetailsBlock(workLines, i);
        const j = scanned.endLine;
        const rawLines = workLines.slice(i, j + 1);
        let trailing = "";
        if (scanned.closed && scanned.closeStart >= 0) {
          const lastRaw = rawLines[rawLines.length - 1];
          rawLines[rawLines.length - 1] = lastRaw.slice(0, scanned.closeStart);
          trailing = lastRaw.slice(scanned.closeEnd).trim();
        }
        const joined = rawLines.join("\n");
        const inner = joined.replace(/^ {0,3}<details(?:\s+[^>]*)?>/i, "");
        // Only consume a leading direct <summary> for this <details>, preserving any nested <details><summary>.
        const sumM = inner.match(/^\s*<summary(?:\s+[^>]*)?>([\s\S]*?)<\/summary>/i);
        const title = sumM ? sumM[1].trim() : tx("rich.details", "详情");
        const body = (sumM ? inner.slice(sumM[0].length) : inner).trim();
        const rid = `${msgPrefix}-b${bi++}`;
        const children = body && depth < 8
          ? parseBlockLines(body.split("\n"), `${rid}-d`, {
            ...opts, _depth: depth + 1, entry, _mediaSeq: mediaSeq, _nestedMediaSeq: nestedMediaSeq,
          })
          : [];
        blocks.push({ type: "details", rid, title, body, blocks: children });
        if (trailing) {
          if (workLines === lines) workLines = lines.slice();
          workLines[j] = trailing;
          i = j;
        } else {
          i = j + 1;
        }
        continue;
      }

      // Horizontal rule
      if (horizontalRule.test(line)) {
        blocks.push({ type: "hr" });
        i++;
        continue;
      }

      // Heading
      const hm = line.match(/^\s*(#{1,4})[ \t]+(.+?)(?:[ \t]+#+)?[ \t]*$/);
      if (hm) {
        blocks.push({ type: "heading", rid: `${msgPrefix}-b${bi++}`, level: hm[1].length, text: hm[2].trim() });
        i++;
        continue;
      }

      // Standalone [image:...] run
      if (/^\s*(?:\[image:[^\]]+\]\s*)+$/.test(line)) {
        const paths = [];
        const names = [];
        const imgRe = /\[image:([^\]]+)\]/g;
        let im;
        while ((im = imgRe.exec(line)) !== null) {
          paths.push(im[1]);
          names.push(im[1].split("/").pop() || tx("shareCard.imageLabel", "图片"));
        }
        blocks.push({
          type: "image",
          rid: `${msgPrefix}-b${bi++}`,
          paths,
          names,
        });
        i++;
        continue;
      }

      // GFM Pipe Table
      if (line.includes("|") && i + 1 < workLines.length && isTableSepLine(workLines[i + 1])) {
        const rid = `${msgPrefix}-b${bi++}`;
        const headers = window.duomuMarkdown.tableCells(line);
        const separators = window.duomuMarkdown.tableCells(workLines[i + 1]);
        i += 2;
        const rows = [];
        let ri = 0;
        while (i < workLines.length && workLines[i].trim() && workLines[i].includes("|")) {
          const cells = window.duomuMarkdown.tableCells(workLines[i]);
          if (cells.length) rows.push({ rid: `${rid}-r${ri++}`, cells });
          i++;
        }
        const columns = Math.max(headers.length, ...rows.map((row) => row.cells.length), 1);
        const align = tableDirections(separators, rows, columns);
        blocks.push({ type: "table", rid, headers, rows, align });
        continue;
      }

      // Callout & Blockquote
      if (/^\s*>/.test(line)) {
        const qLines = [];
        while (i < workLines.length && /^\s*>/.test(workLines[i])) {
          qLines.push(workLines[i].replace(/^\s*>\s?/, ""));
          i++;
        }
        const first = qLines[0] || "";
        const cm = first.match(/^\[!([A-Z]+)\]\s*(.*)$/i);
        const tone = cm ? cm[1].toUpperCase() : "";
        if (cm && Object.hasOwn(CALLOUT_LABELS, tone)) {
          const rid = `${msgPrefix}-b${bi++}`;
          const calloutText = qLines.slice(1).join("\n").trim();
          const hasBlocks = calloutText && depth < 8 && hasCalloutBlockContent(calloutText);
          const calloutBlocks = hasBlocks
            ? parseBlockLines(calloutText.split("\n"), `${rid}-c`, {
              ...opts, _depth: depth + 1, entry, _mediaSeq: mediaSeq, _nestedMediaSeq: nestedMediaSeq,
            })
            : null;
          blocks.push({
            type: "callout",
            rid,
            tone: tone.toLowerCase(),
            toneKey: tone,
            title: cm[2].trim(),
            text: calloutText,
            ...(calloutBlocks?.length ? { blocks: calloutBlocks } : {}),
          });
        } else {
          blocks.push({
            type: "quote",
            rid: `${msgPrefix}-b${bi++}`,
            text: qLines.join("\n").trim(),
          });
        }
        continue;
      }

      if (listMarker.test(line)) {
        const rid = msgPrefix + "-b" + bi++;
        const { items, end } = parseList(workLines, i, rid);
        blocks.push({ type: "list", rid, items });
        i = end;
        continue;
      }

      // Paragraph
      const pLines = [line.trimStart()];
      i++;
      while (i < workLines.length) {
        const nxt = workLines[i];
        if (!nxt.trim()) break;
        if (matchFenceOpen(nxt)) break;
        if (listMarker.test(nxt) || horizontalRule.test(nxt) || /^\s*(?:#{1,4}\s+|>|\$\$|\\\[|<details\b)/i.test(nxt)) break;
        if (nxt.includes("|") && i + 1 < workLines.length && isTableSepLine(workLines[i + 1])) break;
        if (/^\s*(?:\[image:[^\]]+\]\s*)+$/.test(nxt)) break;
        pLines.push(nxt.trimStart());
        i++;
      }
      blocks.push({ type: "paragraph", rid: `${msgPrefix}-b${bi++}`, text: pLines.map((line, index) => {
        if (index === pLines.length - 1) return line.trimEnd();
        return /(?: {2,}|(?<!\\)\\)$/.test(line) ? line.replace(/(?: {2,}|\\)$/, "") + "\n" : line.trimEnd() + " ";
      }).join("") });
    }

    return blocks;
  }

  function parseMessageBlocks(entry, msgPrefix, opts = {}) {
    const fileList = Array.isArray(entry?.files) ? entry.files : [];
    if (entry?.role === "user") return parseUserMessage(entry, msgPrefix, fileList, opts.hideUser);

    const src = String(entry?.text || "").replace(/\r\n?/g, "\n");
    const blocks = parseBlockLines(src.split("\n"), msgPrefix, { ...opts, entry });

    if (fileList.length > 0) {
      blocks.push({
        type: "attach",
        rid: `${msgPrefix}-att`,
        count: fileList.length,
        names: fileList.map((f) => f?.name).filter(Boolean),
      });
    }
    if (!blocks.length) {
      blocks.push({ type: "paragraph", rid: `${msgPrefix}-b0`, text: "…" });
    }
    return blocks;
  }

  /* ──────────────────────────────────────────────────────────────────────────
     4. Context Bundle & Render Model
     ────────────────────────────────────────────────────────────────────────── */
  const entryIdOf = (e) => String(e?.id || e?.client_id || "").trim();

  function snippetOf(entry, sanitize = false) {
    let raw = String(entry?.text || "").replace(/\r\n?/g, "\n");
    if (entry?.role === "user") {
      const { body } = stripUserAttachHeader(raw);
      const sent = window.duomuFileQuotes?.parseSent(body.trimStart());
      if (sent?.quotes.length) raw = sent.text.trim() || sent.quotes[0].snippet;
    }
    raw = stripFencedCodeBlocks(raw, " [code] ");
    if (sanitize) raw = plainSummary(raw);
    const clean = raw
      .replace(/\[([^\]]+)\]\([^)]+\)/g, "$1")
      .replace(/[#>*`*_~]/g, "")
      .replace(/\s+/g, " ")
      .trim();
    if (!clean) {
      return entry?.files?.length
        ? tx("shareCard.attachChip", "附件 · {n} 个文件", { n: entry.files.length })
        : "…";
    }
    return clean.length > 48 ? clean.slice(0, 48) + "…" : clean;
  }

  function formatTimestamp(at) {
    const ts = +new Date(at);
    if (!Number.isFinite(ts) || ts <= 0) return "";
    const d = new Date(ts);
    const pad = (n) => String(n).padStart(2, "0");
    return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
  }

  function resolveContextBundle(ctx) {
    const target = ctx?.target || null;
    if (!target) return null;
    const targetId = entryIdOf(target);
    const allEntries = Array.isArray(ctx?.entries)
      ? ctx.entries.filter((e) => e && (e.role === "user" || e.role === "collie") && entryIdOf(e))
      : [];
    const byId = new Map();
    for (const e of allEntries) byId.set(entryIdOf(e), e);
    if (targetId && !byId.has(targetId)) byId.set(targetId, target);

    const threadList = Array.isArray(ctx?.thread?.list)
      ? ctx.thread.list.filter((e) => e && (e.role === "user" || e.role === "collie") && entryIdOf(e))
      : [];
    const pool = threadList.length >= 2 && threadList.some((e) => entryIdOf(e) === targetId)
      ? threadList
      : (allEntries.some((e) => entryIdOf(e) === targetId) ? allEntries : [target]);

    const tIdx = Math.max(0, pool.findIndex((e) => entryIdOf(e) === targetId));

    let withQIds = [targetId];
    if (target.role !== "user") {
      let qEntry = null;
      const reId = String(target.re?.entry || "").trim();
      if (reId && byId.get(reId)?.role === "user") {
        qEntry = byId.get(reId);
      } else {
        for (let i = tIdx - 1; i >= 0; i--) {
          if (pool[i].role === "user") { qEntry = pool[i]; break; }
        }
      }
      if (qEntry && entryIdOf(qEntry) !== targetId) {
        withQIds = [entryIdOf(qEntry), targetId];
      }
    }

    let winStart = Math.max(0, tIdx - 4);
    let winEnd = Math.min(pool.length, winStart + MAX_MULTI_CANDIDATES);
    if (winEnd - winStart < MAX_MULTI_CANDIDATES) {
      winStart = Math.max(0, winEnd - MAX_MULTI_CANDIDATES);
    }
    const candidates = pool.slice(winStart, winEnd);
    for (const wid of withQIds) {
      if (!candidates.some((e) => entryIdOf(e) === wid) && byId.has(wid)) {
        candidates.unshift(byId.get(wid));
      }
    }

    const defaultMultiSet = new Set(withQIds);
    const candIdx = candidates.findIndex((e) => entryIdOf(e) === targetId);
    for (let i = candIdx + 1; i < candidates.length && defaultMultiSet.size < 4; i++) {
      defaultMultiSet.add(entryIdOf(candidates[i]));
    }
    for (let i = candIdx - 1; i >= 0 && defaultMultiSet.size < 4; i--) {
      defaultMultiSet.add(entryIdOf(candidates[i]));
    }
    const defaultMultiIds = candidates.map(entryIdOf).filter((id) => defaultMultiSet.has(id));

    const topicRaw = String(ctx?.topic || ctx?.thread?.title || target.topic || "").trim();
    const topicEntry = byId.get(withQIds[0]) || target;
    const fallbackTopic = snippetOf(topicEntry);
    const topic = topicRaw || (fallbackTopic && fallbackTopic !== "…" ? fallbackTopic : tx("shareCard.defaultTopic", "对话摘录"));

    return {
      target,
      targetId,
      byId,
      candidates,
      withQIds,
      replyOnlyIds: [targetId],
      defaultMultiIds,
      topic,
      topicEntry: topicRaw ? null : topicEntry,
      assistantName: String(ctx?.assistantName || "Duomu").trim() || "Duomu",
      userLabel: String(ctx?.userLabel || tx("shareCard.userSelf", "我")).trim() || tx("shareCard.userSelf", "我"),
      msgEl: ctx?.msgEl || null,
    };
  }

  function normalizeCardWidth(value) {
    const n = Number(value);
    if (!Number.isFinite(n)) return CARD_W;
    return Math.max(MIN_CARD_WIDTH, Math.min(MAX_CARD_WIDTH, Math.round(n / 20) * 20));
  }

  function selectBlockFromParsed(blocks, block) {
    if (!block) return null;
    const candidates = blocks.filter((blk) => block.kind === "mermaid"
      ? blk.type === "media" && blk.mediaKind === "mermaid"
      : blk.type === block.kind);
    return candidates[Number(block.index) || 0] || null;
  }

  function findSingleBlock(bundle, block) {
    if (!bundle?.target || !block) return null;
    return selectBlockFromParsed(parseMessageBlocks(bundle.target, bundle.targetId, { maxCodeLines: MAX_BLOCK_CODE_LINES }), block);
  }

  function defaultBlockWidth(blk, block) {
    if (!blk) return CARD_W;
    if (blk.type === "table") {
      if (blk.headers.length >= 6) return 920;
      if (blk.headers.length >= 4) return 760;
      return CARD_W;
    }
    if (blk.type === "code") {
      return blk.lines.some((line) => Array.from(line.text).length > 62) ? 760 : CARD_W;
    }
    if (blk.type === "media" && blk.mediaKind === "mermaid") {
      const w = Number(block?.width) || 0, h = Number(block?.height) || 0;
      return w > 560 || (w > 0 && h > 0 && w / h >= 1.35) ? 760 : CARD_W;
    }
    return CARD_W;
  }

  function filterDeletedBlocks(blocks, deletedIds) {
    const out = [];
    for (const blk of blocks) {
      if (blk.rid && deletedIds.has(blk.rid)) continue;
      let next = blk;
      let empty = false;
      for (const key of LEAF_BLOCK_KEYS) {
        if (!Array.isArray(next[key])) continue;
        const filtered = next[key].filter((item) => !item.rid || !deletedIds.has(item.rid));
        if (next[key].length > 0 && filtered.length === 0) { empty = true; break; }
        if (filtered.length !== next[key].length) next = { ...next, [key]: filtered };
      }
      if (!empty) out.push(next);
    }
    return out;
  }

  function editableLeafRids(model) {
    const ids = [];
    for (const msg of model?.messages || []) {
      for (const blk of msg.blocks) {
        const key = LEAF_BLOCK_KEYS.find((name) => Array.isArray(blk[name]));
        if (key) {
          for (const item of blk[key]) if (item.rid) ids.push(item.rid);
        } else if (blk.rid) ids.push(blk.rid);
      }
    }
    return ids;
  }

  function visibleContentCount(bundle, opts) {
    const full = buildRenderModel(bundle, { ...opts, includeDeleted: true });
    const deleted = opts.deletedIds || new Set();
    return editableLeafRids(full).filter((rid) => !deleted.has(rid)).length;
  }

  function buildRenderModel(bundle, opts) {
    if (!bundle) return null;
    const scopeMode = opts.scopeMode === "block" && opts.block ? "block" : "reply";
    const mode = scopeMode === "block" ? "reply-only" : (opts.contextMode || "with-q");
    let ids;
    if (mode === "reply-only") {
      ids = bundle.replyOnlyIds;
    } else if (mode === "multi") {
      const picked = bundle.candidates
        .map(entryIdOf)
        .filter((id) => opts.multiSelectedIds && opts.multiSelectedIds.has(id));
      ids = picked.length ? picked : bundle.defaultMultiIds;
    } else {
      ids = bundle.withQIds;
    }

    const deletedIds = opts.deletedIds && typeof opts.deletedIds.has === "function" ? opts.deletedIds : new Set();
    const messages = [];
    let selectedBlock = null;
    for (let idx = 0; idx < ids.length; idx++) {
      const e = bundle.byId.get(ids[idx]);
      if (!e) continue;
      const role = e.role === "user" ? "user" : "collie";
      const parsed = parseMessageBlocks(e, entryIdOf(e) || `m${idx}`, {
        maxCodeLines: scopeMode === "block" ? MAX_BLOCK_CODE_LINES : MAX_CODE_LINES,
        hideUser: opts.hideUser,
      });
      let blocks = parsed;
      if (scopeMode === "block") {
        selectedBlock = selectBlockFromParsed(parsed, opts.block);
        blocks = selectedBlock ? [selectedBlock] : [];
      }
      if (!opts.includeDeleted) blocks = filterDeletedBlocks(blocks, deletedIds);
      const hadContent = parsed.some((blk) => blk.type !== "hr");
      if (!opts.includeDeleted && hadContent && !blocks.some((blk) => blk.type !== "hr")) continue;
      messages.push({
        id: entryIdOf(e),
        role,
        author: role === "user"
          ? (opts.hideUser ? tx("shareCard.anonUser", "提问者") : bundle.userLabel)
          : bundle.assistantName,
        time: opts.hideUser ? "" : formatTimestamp(e.at),
        // Stable entry-derived ids keep edits attached across context switches.
        blocks,
      });
    }
    const latest = bundle.byId.get(ids[ids.length - 1]) || bundle.target;
    return {
      topic: opts.sanitize && bundle.topicEntry ? snippetOf(bundle.topicEntry, true) : bundle.topic,
      dateText: opts.hideUser ? "" : formatTimestamp(latest?.at),
      showEyebrow: opts.showEyebrow !== false && (opts.includeDeleted || !deletedIds.has("eyebrow")),
      hideUser: !!opts.hideUser,
      sanitize: !!opts.sanitize,
      showStamp: opts.showStamp !== false,
      redactedIds: opts.redactedIds && typeof opts.redactedIds.has === "function" ? opts.redactedIds : new Set(),
      deletedIds,
      editMode: opts.editMode || "preview",
      scopeMode,
      cardWidth: normalizeCardWidth(opts.cardWidth),
      messages,
    };
  }

  /* ──────────────────────────────────────────────────────────────────────────
     5. Safe Media Capture (Mermaid / SVG / Image -> Taint-Free Canvas Bitmap)
     ────────────────────────────────────────────────────────────────────────── */
  function isSafeSvgMarkup(svgText) {
    const s = String(svgText || "");
    if (!/<svg\b/i.test(s)) return false;
    if (/<script\b|<foreignObject\b|javascript:/i.test(s)) return false;
    // Match event-handler attributes only inside tags so prose like "online=1" inside <text> passes.
    if (/<[^>]+[\s/]on[a-z]+\s*=/i.test(s)) return false;
    // Disallow external http(s) references inside SVG to avoid canvas tainting
    if (/(?:xlink:)?href\s*=\s*["']\s*https?:/i.test(s)) return false;
    return true;
  }

  function decodeXmlEntities(str) {
    return String(str ?? "")
      .replace(/&#x([0-9a-fA-F]+);/g, (_, hex) => {
        const cp = parseInt(hex, 16);
        return Number.isFinite(cp) ? String.fromCodePoint(cp) : _;
      })
      .replace(/&#(\d+);/g, (_, dec) => {
        const cp = parseInt(dec, 10);
        return Number.isFinite(cp) ? String.fromCodePoint(cp) : _;
      })
      .replace(/&quot;/g, '"')
      .replace(/&apos;/g, "'")
      .replace(/&lt;/g, "<")
      .replace(/&gt;/g, ">")
      .replace(/&amp;/g, "&");
  }

  function escapeXmlAttr(str) {
    return String(str ?? "")
      .replace(/&/g, "&amp;")
      .replace(/</g, "&lt;")
      .replace(/>/g, "&gt;")
      .replace(/"/g, "&quot;")
      .replace(/'/g, "&apos;");
  }

  function sanitizeSvgMarkup(svgText, sanitize = true) {
    const raw = String(svgText || "").trim();
    if (!isSafeSvgMarkup(raw)) return "";
    // Embedded raster <image> inside SVG cannot be text-sanitized safely; fall back to clean placeholder
    if (/<image\b/i.test(raw)) return "";
    const noComments = raw.replace(/<!--[\s\S]*?-->/g, "");

    if (typeof DOMParser === "function" && typeof XMLSerializer === "function") {
      try {
        const doc = new DOMParser().parseFromString(noComments, "image/svg+xml");
        if (!doc || !doc.documentElement || doc.querySelector("parsererror")) return "";
        const root = doc.documentElement;
        if (root.querySelector("script, foreignObject, image")) return "";

        const sanitizeAttrs = ["aria-label", "title", "xlink:title", "alt", "data-label", "data-title"];
        for (const el of [root, ...root.querySelectorAll("*")]) {
          for (const attr of sanitizeAttrs) {
            if (el.hasAttribute(attr)) {
              const v = el.getAttribute(attr);
              const next = sanitizePlainText(v, sanitize);
              if (next !== v) el.setAttribute(attr, next);
            }
          }
        }

        // Sanitize all text-bearing containers; collapse cross-<tspan> split secrets safely
        for (const container of root.querySelectorAll("text, title, desc")) {
          const fullBefore = container.textContent || "";
          const fullSanitized = sanitizePlainText(fullBefore, sanitize);
          if (fullSanitized === fullBefore) continue;

          // First try per-text-node sanitization to preserve <tspan> styling when intact
          const walker = doc.createTreeWalker(container, 4); // NodeFilter.SHOW_TEXT
          let tn;
          while ((tn = walker.nextNode())) {
            const v = tn.nodeValue || "";
            const next = sanitizePlainText(v, sanitize);
            if (next !== v) tn.nodeValue = next;
          }
          // If secret spanned across sibling <tspan> nodes, sanitize combined text directly
          const afterNodes = container.textContent || "";
          if (afterNodes !== sanitizePlainText(afterNodes, sanitize) || afterNodes === fullBefore) {
            container.textContent = fullSanitized;
          }
        }

        const out = new XMLSerializer().serializeToString(root);
        return isSafeSvgMarkup(out) ? out : "";
      } catch {
        return "";
      }
    }

    // Fallback XML text/attribute sanitizer for lightweight runtimes without DOMParser
    let out = noComments.replace(
      /\b(aria-label|title|xlink:title|alt|data-label|data-title)\s*=\s*("([^"]*)"|'([^']*)')/gi,
      (_, name, _q, dq, sq) => {
        const val = decodeXmlEntities(dq ?? sq ?? "");
        return `${name}="${escapeXmlAttr(sanitizePlainText(val, sanitize))}"`;
      },
    );
    out = out.replace(/(<(?:text|title|desc)\b[^>]*>)([\s\S]*?)(<\/(?:text|title|desc)>)/gi, (_, open, inner, close) => {
      const plain = decodeXmlEntities(inner.replace(/<[^>]+>/g, ""));
      const sanPlain = sanitizePlainText(plain, sanitize);
      if (sanPlain === plain) return `${open}${inner}${close}`;
      const nodeSan = inner.replace(/(^|>)([^<]+)(?=<|$)/g, (__, lead, chunk) => (
        `${lead}${escapeXmlAttr(sanitizePlainText(decodeXmlEntities(chunk), sanitize))}`
      ));
      const afterPlain = decodeXmlEntities(nodeSan.replace(/<[^>]+>/g, ""));
      if (afterPlain !== sanitizePlainText(afterPlain, sanitize) || afterPlain === plain) {
        return `${open}${escapeXmlAttr(sanPlain)}${close}`;
      }
      return `${open}${nodeSan}${close}`;
    });
    return isSafeSvgMarkup(out) ? out : "";
  }

  function svgSourceToDataUrl(source, sanitize = false) {
    const raw = String(source || "").trim();
    if (!isSafeSvgMarkup(raw)) return "";
    let out = /\bxmlns=/.test(raw) ? raw : raw.replace(/<svg\b/i, '<svg xmlns="http://www.w3.org/2000/svg"');
    const openTag = out.match(/<svg\b[^>]*>/i)?.[0] || "";
    if (openTag && (!/\bwidth\s*=/.test(openTag) || !/\bheight\s*=/.test(openTag))) {
      const vb = openTag.match(/\bviewBox\s*=\s*["']([^"']+)["']/i)?.[1];
      if (vb) {
        const parts = vb.trim().split(/[\s,]+/).map(Number);
        if (parts.length === 4 && parts[2] > 0 && parts[3] > 0) {
          let w = Math.round(parts[2]);
          let h = Math.round(parts[3]);
          if (w < 480) {
            const k = Math.min(2, 480 / w);
            w = Math.round(w * k);
            h = Math.round(h * k);
          }
          const injected = openTag.replace(/<svg\b/i, `<svg width="${w}" height="${h}"`);
          out = injected + out.slice(openTag.length);
        }
      }
    }
    if (sanitize) out = sanitizeSvgMarkup(out);
    if (!out || !isSafeSvgMarkup(out)) return "";
    return `data:image/svg+xml;charset=utf-8,${encodeURIComponent(out)}`;
  }

  function mediaCacheKey(mediaKey, sanitize) {
    return `${mediaKey}:san=${sanitize ? 1 : 0}`;
  }

  function lookupCapturedMedia(mediaMap, mediaKey, sanitize) {
    if (!mediaMap || !mediaKey) return null;
    const keyed = mediaMap.get(mediaCacheKey(mediaKey, sanitize));
    if (keyed) return keyed;
    // Never allow unsanitized legacy cache keys when sanitize=true
    return sanitize ? null : (mediaMap.get(mediaKey) || null);
  }

  function parseSvgDimensions(svgText) {
    const openTag = String(svgText || "").match(/<svg\b[^>]*>/i)?.[0] || "";
    const vb = openTag.match(/\bviewBox\s*=\s*["']([^"']+)["']/i)?.[1];
    if (vb) {
      const parts = vb.trim().split(/[\s,]+/).map(Number);
      if (parts.length === 4 && parts[2] > 0 && parts[3] > 0) {
        return { width: parts[2], height: parts[3] };
      }
    }
    const w = parseFloat(openTag.match(/\bwidth\s*=\s*["']([^"']+)["']/i)?.[1] || "");
    const h = parseFloat(openTag.match(/\bheight\s*=\s*["']([^"']+)["']/i)?.[1] || "");
    return w > 0 && h > 0 ? { width: w, height: h } : { width: 0, height: 0 };
  }

  function prepareMermaidSvgDataUrl(svgText, sanitize = false) {
    const clean = sanitizeSvgMarkup(svgText, sanitize);
    if (!clean) return null;
    const { width: logicalW, height: logicalH } = parseSvgDimensions(clean);
    let out = /\bxmlns=/.test(clean) ? clean : clean.replace(/<svg\b/i, '<svg xmlns="http://www.w3.org/2000/svg"');
    // Rasterize narrower Mermaid SVGs at 2x resolution while keeping viewBox and logical size intact.
    if (logicalW > 0 && logicalH > 0 && logicalW < 1048 && /\bviewBox\s*=/i.test(out)) {
      const boost = Math.min(2, 2400 / Math.max(logicalW, logicalH));
      if (boost > 1.05) {
        const rw = Math.round(logicalW * boost);
        const rh = Math.round(logicalH * boost);
        out = out.replace(/<svg\b[^>]*>/i, (openTag) => {
          let next = /\bwidth\s*=/i.test(openTag)
            ? openTag.replace(/\bwidth\s*=\s*["'][^"']*["']/i, `width="${rw}"`)
            : openTag.replace(/<svg\b/i, `<svg width="${rw}"`);
          next = /\bheight\s*=/i.test(next)
            ? next.replace(/\bheight\s*=\s*["'][^"']*["']/i, `height="${rh}"`)
            : next.replace(/<svg\b/i, `<svg height="${rh}"`);
          return next;
        });
      }
    }
    if (!isSafeSvgMarkup(out)) return null;
    return {
      src: `data:image/svg+xml;charset=utf-8,${encodeURIComponent(out)}`,
      logicalW: logicalW > 0 ? Math.round(logicalW) : 0,
      logicalH: logicalH > 0 ? Math.round(logicalH) : 0,
    };
  }

  function loadSafeImage(src, dims = null, signal = null) {
    if (!src || signal?.aborted || typeof Image === "undefined" || typeof document === "undefined") {
      return Promise.resolve(null);
    }
    return new Promise((resolve) => {
      const img = new Image();
      let done = false;
      const onAbort = () => finish(null);
      const finish = (val) => {
        if (done) return;
        done = true;
        clearTimeout(timer);
        signal?.removeEventListener?.("abort", onAbort);
        img.onload = null;
        img.onerror = null;
        resolve(val);
      };
      const timer = setTimeout(() => finish(null), 5000);
      signal?.addEventListener?.("abort", onAbort, { once: true });
      img.onload = () => {
        if (signal?.aborted || !img.naturalWidth || !img.naturalHeight) { finish(null); return; }
        // Probe taint safety on a 2x2 offscreen canvas before using in main Canvas 2D
        try {
          const probe = document.createElement("canvas");
          probe.width = 2;
          probe.height = 2;
          const pctx = probe.getContext("2d");
          pctx.drawImage(img, 0, 0, 2, 2);
          probe.toDataURL("image/png");
          finish({
            img,
            src,
            width: dims?.width > 0 ? dims.width : img.naturalWidth,
            height: dims?.height > 0 ? dims.height : img.naturalHeight,
          });
        } catch {
          finish(null);
        }
      };
      img.onerror = () => finish(null);
      img.src = src;
    });
  }

  /* ──────────────────────────────────────────────────────────────────────────
     6. Interactive DOM Card Renderer (Click-to-Redact Mode)
     ────────────────────────────────────────────────────────────────────────── */
  function redactLabel() {
    return tx("shareCard.redactedStamp", "REDACTED · 已隐私打码");
  }

  function mediaTypeTitle(kind, customTitle) {
    if (customTitle) return customTitle;
    if (kind === "mermaid") return tx("rich.diagram", "图表");
    if (kind === "svg") return tx("rich.svg", "矢量图");
    return tx("rich.htmlCard", "HTML 卡片");
  }

  function mediaFallbackText(kind) {
    if (kind === "mermaid") return tx("shareCard.mediaFallbackMermaid", "Mermaid 图表（已稳定占位，避免裁断或白屏）");
    if (kind === "svg") return tx("shareCard.mediaFallbackSvg", "SVG 矢量图（已稳定占位）");
    return tx("shareCard.mediaFallbackHtml", "交互 HTML 卡片（静态分享图以摘要占位）");
  }

  function blockSummary(blk) {
    if (blk.text) return blk.text;
    if (blk.title) return blk.title;
    if (blk.lang) return blk.lang;
    if (blk.cells) return blk.cells.join(" · ");
    if (blk.label) return blk.label;
    if (blk.value) return blk.value;
    if (blk.names) return blk.names.join(" · ");
    return mediaTypeTitle(blk.mediaKind || blk.type, "");
  }

  function plainSummary(raw) {
    const plain = sanitizePlainText(raw, true);
    return sanitizePlainText(tokenizeInline(plain, true).map((token) => token.text ?? " ").join(""), true);
  }

  function removedStubHtml(rid, summary, san) {
    const plain = (san ? plainSummary(summary) : String(summary || "")).replace(/\s+/g, " ").trim();
    const chars = Array.from(plain);
    const short = chars.length > 18 ? chars.slice(0, 18).join("") + "…" : plain;
    return `<div class="sc-removed-stub" data-restore-id="${esc(rid)}" tabindex="0" role="button">
      <span class="sc-removed-stub-txt">${esc(tx("shareCard.removedPrefix", "已移除："))}${esc(short)}</span>
      <span class="sc-removed-stub-act">${esc(tx("shareCard.restoreOne", "恢复"))}</span>
    </div>`;
  }

  function buildDomBlockHtml(blk, model, mediaMap, opts = {}) {
    const san = model.sanitize;
    const red = model.redactedIds;
    const del = model.deletedIds || new Set();
    const trim = model.editMode === "trim";
    const nested = !!opts.nested;
    const curW = Number.isFinite(opts.width) && opts.width > 0
      ? opts.width
      : Math.max(100, normalizeCardWidth(model.cardWidth) - CARD_PAD_X * 2);
    if (!nested && blk.rid && del.has(blk.rid)) {
      const summary = san && blk.type === "image" ? tx("shareCard.imageLabel", "图片") : blockSummary(blk);
      return trim ? removedStubHtml(blk.rid, summary, san) : "";
    }
    const rAttr = (rid) => {
      if (nested) return "";
      const isR = red.has(rid);
      return `data-rid="${esc(rid)}" tabindex="0" role="button" aria-pressed="${isR}" data-trim-tip="${esc(tx("shareCard.trimHoverTip", "点击移除"))}"${isR ? ` data-redact-label="${esc(redactLabel())}"` : ""}`;
    };
    const rCls = (rid, extra = "") => `sc-blk${extra ? " " + extra : ""}${!nested && red.has(rid) ? " is-redacted" : ""}`;

    if (blk.type === "hr") return `<hr class="sc-hr">`;
    if (blk.type === "heading") {
      const lvl = Math.min(4, Math.max(1, blk.level || 2));
      return `<div class="${rCls(blk.rid, `sc-h sc-h${lvl}`)}" ${rAttr(blk.rid)}>${renderInlineHtml(blk.text, san)}</div>`;
    }
    if (blk.type === "paragraph") {
      return `<p class="${rCls(blk.rid, "sc-p")}" ${rAttr(blk.rid)}>${renderInlineHtml(blk.text, san)}</p>`;
    }
    if (blk.type === "kpi") {
      return `<div class="sc-kpi-grid">${blk.items.map((it) => {
        if (!nested && del.has(it.rid)) return trim ? `<div class="sc-removed-cell">${removedStubHtml(it.rid, blockSummary(it), san)}</div>` : "";
        const maskVal = san && isSensitiveKeyLabel(it.label);
        return `
        <div class="${rCls(it.rid, "sc-kpi-card")}" ${rAttr(it.rid)}>
          <span class="sc-kpi-name">${renderInlineHtml(it.label, san)}</span>
          <span class="sc-kpi-val">${maskVal ? `<span class="sc-sens-mask" aria-label="masked">•••</span>` : renderInlineHtml(it.value, san)}</span>
          ${it.note ? `<span class="sc-kpi-note${it.tone ? " " + it.tone : ""}">${renderInlineHtml(it.note, san)}</span>` : ""}
        </div>`;
      }).join("")}</div>`;
    }
    if (blk.type === "timeline") {
      return `<ol class="sc-timeline">${blk.items.map((st) => {
        if (!nested && del.has(st.rid)) return trim ? `<li class="sc-removed-cell">${removedStubHtml(st.rid, blockSummary(st), san)}</li>` : "";
        const [k, zh] = TIMELINE_STATES[st.state] || TIMELINE_STATES.pending;
        const glyph = st.state === "done" ? "✓" : st.state === "failed" ? "!" : st.state === "running" ? "●" : "○";
        return `<li class="${rCls(st.rid, "sc-step-row")}" data-step="${esc(st.state)}" ${rAttr(st.rid)}>
          <span class="sc-step-dot" aria-hidden="true">${glyph}</span>
          <span class="sc-step-label">${esc(tx(k, zh))}</span>
          <span class="sc-step-text">${renderInlineHtml(st.text, san)}</span>
        </li>`;
      }).join("")}</ol>`;
    }
    if (blk.type === "callout") {
      const [k, zh] = CALLOUT_LABELS[blk.toneKey] || CALLOUT_LABELS.NOTE;
      const heading = blk.title ? renderInlineHtml(blk.title, san) : esc(tx(k, zh));
      const childW = Math.max(100, curW - 28);
      const bodyHtml = Array.isArray(blk.blocks) && blk.blocks.length
        ? blk.blocks.map((child) => buildDomBlockHtml(child, model, mediaMap, { nested: true, width: childW })).join("")
        : (blk.text ? renderInlineHtml(blk.text, san) : "");
      return `<aside class="${rCls(blk.rid, "sc-callout")}" data-tone="${esc(blk.tone)}" ${rAttr(blk.rid)}>
        <div class="sc-callout-title">${heading}</div>
        ${bodyHtml ? `<div class="sc-callout-body">${bodyHtml}</div>` : ""}
      </aside>`;
    }
    if (blk.type === "quote") {
      const title = blk.title ? '<div class="sc-quote-source">' + esc(sanitizePlainText(blk.title, san)) + '</div>' : "";
      const note = blk.note ? '<div class="sc-quote-note">' + renderInlineHtml(quoteNote(blk), san) + '</div>' : "";
      return '<blockquote class="' + rCls(blk.rid, "sc-quote") + '" ' + rAttr(blk.rid) + '>' + title
        + '<div>' + renderInlineHtml(blk.text, san) + '</div>' + note + '</blockquote>';
    }
    if (blk.type === "list") {
      return '<ul class="sc-list">' + blk.items.map((it) => {
        if (!nested && del.has(it.rid)) return trim ? '<li class="sc-removed-cell">' + removedStubHtml(it.rid, blockSummary(it), san) + '</li>' : "";
        const marker = it.task
          ? '<span class="sc-task-box' + (it.task === "done" ? " is-done" : "") + '" aria-hidden="true">' + (it.task === "done" ? "✓" : "") + '</span>'
          : '<span class="sc-list-marker' + (it.marker ? "" : " is-bullet") + '" aria-hidden="true">' + esc(it.marker) + '</span>';
        return '<li class="' + rCls(it.rid, "sc-list-row") + '" ' + rAttr(it.rid)
          + ' style="--sc-list-indent:' + Math.min(8, it.depth) * listIndentStep + 'px">'
          + marker + '<span>' + renderInlineHtml(it.text, san) + '</span></li>';
      }).join("") + '</ul>';
    }
    if (blk.type === "table") {
      const slices = tableColumnSlices(blk.align.length, curW);
      const renderSlice = ({ start, end }, sliceIndex) => {
        const sliceCount = end - start;
        const cell = (tag, text, ci) => '<' + tag + (tag === "th" ? ' scope="col"' : "")
          + ' style="text-align:' + blk.align[ci] + '">' + text + '</' + tag + '>';
        const head = Array.from({ length: sliceCount }, (_, offset) => {
          const ci = start + offset;
          return cell("th", renderInlineHtml(blk.headers[ci], san), ci);
        }).join("");
        const rows = blk.rows.map((r) => {
          if (!nested && del.has(r.rid)) {
            if (!trim || sliceIndex > 0) return "";
            const summary = r.cells.map((value, ci) => shouldMaskTableCell(blk, r, ci, san) ? "•••" : value).join(" · ");
            return '<tr class="sc-removed-cell"><td colspan="' + sliceCount
              + '">' + removedStubHtml(r.rid, summary, san) + '</td></tr>';
          }
          const cells = Array.from({ length: sliceCount }, (_, offset) => {
            const ci = start + offset;
            return cell("td", shouldMaskTableCell(blk, r, ci, san)
              ? '<span class="sc-sens-mask" aria-label="masked">•••</span>' : renderInlineHtml(r.cells[ci], san), ci);
          }).join("");
          return '<tr class="' + rCls(r.rid) + '" ' + rAttr(r.rid) + '>' + cells + '</tr>';
        }).join("");
        return '<div class="sc-table-wrap"><table class="sc-table"><thead><tr>' + head
          + '</tr></thead><tbody>' + rows + '</tbody></table></div>';
      };
      if (slices.length <= 1) return renderSlice(slices[0], 0);
      return '<div class="sc-table-bands">' + slices.map((slice, si) => renderSlice(slice, si)).join("") + '</div>';
    }
    if (blk.type === "code") {
      const highlighted = highlightedFenceLines(blk, san);
      const diffHtml = blk.diff
        ? `<span class="sc-diff-stat"><span class="sc-diff-add">+${blk.diff.added}</span><span class="sc-diff-del">−${blk.diff.removed}</span></span>`
        : "";
      return `<div class="sc-code">
        <div class="sc-code-head"><span>${esc(sanitizePlainText(blk.lang, san))}</span>${diffHtml}</div>
        <div class="sc-code-body">${blk.lines.map((ln, idx) => {
          if (!nested && del.has(ln.rid)) return trim ? `<div class="sc-code-removed">${removedStubHtml(ln.rid, `L${idx + 1}: ${blockSummary(ln)}`, san)}</div>` : "";
          return `<div class="${rCls(ln.rid, "sc-code-line")}" ${rAttr(ln.rid)}>
            <span class="sc-code-ln">${idx + 1}</span>
            <span>${highlighted[idx] || " "}</span>
          </div>`;
        }).join("")}</div>
        ${blk.omittedLines > 0 ? `<div class="sc-code-more">${esc(tx("shareCard.codeOmitted", "其余 {n} 行已省略", { n: blk.omittedLines }))}</div>` : ""}
      </div>`;
    }
    if (blk.type === "math") {
      return `<div class="${rCls(blk.rid, "sc-math")}" ${rAttr(blk.rid)}>${renderCodeLineHtml(blk.text, san)}</div>`;
    }
    if (blk.type === "details") {
      const childW = Math.max(100, curW - 24);
      const bodyHtml = Array.isArray(blk.blocks) && blk.blocks.length
        ? blk.blocks.map((child) => buildDomBlockHtml(child, model, mediaMap, { nested: true, width: childW })).join("")
        : (blk.body ? renderInlineHtml(blk.body, san) : "");
      return `<div class="${rCls(blk.rid, "sc-details")}" ${rAttr(blk.rid)}>
        <div class="sc-details-title">▾ ${renderInlineHtml(blk.title, san)}</div>
        ${bodyHtml ? `<div class="sc-details-body">${bodyHtml}</div>` : ""}
      </div>`;
    }
    if (blk.type === "media") {
      const safeTitle = blk.title ? sanitizePlainText(blk.title, san) : "";
      const title = mediaTypeTitle(blk.mediaKind, safeTitle);
      const badge = blk.mediaKind.toUpperCase();
      const captured = !(!nested && red.has(blk.rid)) ? lookupCapturedMedia(mediaMap, blk.mediaKey, san) : null;
      if (blk.mediaKind === "svg" && captured?.src) {
        return `<div class="${rCls(blk.rid)}" ${rAttr(blk.rid)}>
          <img class="sc-media-preview sc-svg-preview" src="${esc(captured.src)}" alt="${esc(title)}">
        </div>`;
      }
      const previewCls = blk.mediaKind === "mermaid" ? "sc-media-preview sc-mermaid-preview" : "sc-media-preview";
      return `<div class="${rCls(blk.rid, "sc-media-card")}" ${rAttr(blk.rid)}>
        <div class="sc-media-head"><span>${esc(title)}</span><span class="sc-media-badge">${esc(badge)}</span></div>
        ${captured?.src
          ? `<img class="${previewCls}" src="${esc(captured.src)}" alt="${esc(title)}">`
          : `<div class="sc-media-fallback">${esc(mediaFallbackText(blk.mediaKind))}</div>`}
      </div>`;
    }
    if (blk.type === "image") {
      const label = blk.names.map((n) => (san ? "•••" : n)).join(" · ");
      const firstPath = blk.paths?.[0];
      const captured = !san && !(!nested && red.has(blk.rid)) && firstPath ? lookupCapturedMedia(mediaMap, `img:${firstPath}`, false) : null;
      return `<div class="${rCls(blk.rid, "sc-media-card")}" ${rAttr(blk.rid)}>
        <div class="sc-media-head"><span>${esc(tx("shareCard.imageChip", "图片 · {name}", { name: label }))}</span><span class="sc-media-badge">IMAGE</span></div>
        ${captured?.src
          ? `<img class="sc-media-preview" src="${esc(captured.src)}" alt="${esc(label)}">`
          : `<div class="sc-media-fallback">${esc(tx("shareCard.imagePlaceholder", "已附图片（本地安全占位）"))}</div>`}
      </div>`;
    }
    if (blk.type === "attach") {
      return `<div class="${rCls(blk.rid, "sc-attach")}" ${rAttr(blk.rid)}>${esc(tx("shareCard.attachChip", "附件 · {n} 个文件", { n: blk.count }))}</div>`;
    }
    return "";
  }

  function buildDomCardHtml(model, pal, mediaMap = null) {
    if (!model) return "";
    const red = model.redactedIds;
    const del = model.deletedIds || new Set();
    const trim = model.editMode === "trim";
    const headHtml = (model.showEyebrow || model.dateText) ? `<header class="sc-card-head">
      ${model.showEyebrow
        ? (del.has("eyebrow") && trim
          ? removedStubHtml("eyebrow", model.topic, model.sanitize)
          : `<div class="sc-blk sc-eyebrow${red.has("eyebrow") ? " is-redacted" : ""}" data-rid="eyebrow" tabindex="0" role="button" aria-pressed="${red.has("eyebrow")}" data-trim-tip="${esc(tx("shareCard.trimHoverTip", "点击移除"))}"${red.has("eyebrow") ? ` data-redact-label="${esc(redactLabel())}"` : ""}><span>${renderInlineHtml(model.topic, model.sanitize)}</span></div>`)
        : "<span></span>"}
      ${model.dateText ? `<span class="sc-card-date">${esc(model.dateText)}</span>` : ""}
    </header>` : "";

    const cardW = normalizeCardWidth(model.cardWidth);
    const padX = pal?.page ? Math.round(cardW * 0.05 + 10) : CARD_PAD_X;
    const innerW = Math.max(100, cardW - padX * 2);

    const bodyHtml = model.messages.map((msg) => {
      if (!msg.blocks.length && !trim) return "";
      if (msg.role === "user") {
        const meta = !model.hideUser ? `<div class="sc-msg-meta"><span class="sc-msg-meta-who">${esc(msg.author)}</span>${msg.time ? `<span>${esc(msg.time)}</span>` : ""}</div>` : "";
        const stamp = pal.page ? `<span class="sc-question-stamp">${esc(tx("shareCard.questionStamp", "问"))}</span>` : "";
        return `<section class="sc-msg-user">${meta}${stamp}<div class="sc-user-bubble">${msg.blocks.map((b) => buildDomBlockHtml(b, model, mediaMap, { width: innerW })).join("")}</div></section>`;
      }
      return `<section class="sc-msg-duomu">
        ${model.scopeMode === "block" ? "" : `<div class="sc-duomu-head">
          <span class="sc-avatar">${duomuMarkSvg(pal.fg)}</span>
          <span class="sc-msg-meta-who">${esc(msg.author)}</span>
          ${msg.time ? `<span class="sc-card-date">${esc(msg.time)}</span>` : ""}
        </div>`}
        <div class="sc-blocks">${msg.blocks.map((b) => buildDomBlockHtml(b, model, mediaMap, { width: innerW })).join("")}</div>
      </section>`;
    }).join("");

    const footHtml = model.showStamp ? `<footer class="sc-brand-foot">
      <span class="sc-brand-mark">${duomuMarkSvg(pal.fg2)}</span><span>Duomu</span>
    </footer>` : "";

    return `${headHtml}<div class="sc-msg-list">${bodyHtml}</div>${footHtml}`;
  }

  /* ──────────────────────────────────────────────────────────────────────────
     7. Pure Canvas 2D Layout & 2x Retina Renderer
     ────────────────────────────────────────────────────────────────────────── */
  function roundRectPath(ctx, x, y, w, h, r) {
    const rad = Math.max(0, Math.min(r, w / 2, h / 2));
    ctx.beginPath();
    ctx.moveTo(x + rad, y);
    ctx.arcTo(x + w, y, x + w, y + h, rad);
    ctx.arcTo(x + w, y + h, x, y + h, rad);
    ctx.arcTo(x, y + h, x, y, rad);
    ctx.arcTo(x, y, x + w, y, rad);
    ctx.closePath();
  }

  function drawDuomuMark(ctx, x, y, size, inkColor) {
    ctx.save();
    ctx.translate(x, y);
    const s = size / 64;
    ctx.scale(s, s);
    if (typeof Path2D === "function") {
      ctx.fillStyle = inkColor;
      for (const d of PAW_INK_PATHS) ctx.fill(new Path2D(d));
      ctx.fillStyle = PAW_ACCENT_COLOR;
      ctx.fill(new Path2D(PAW_ACCENT_PATH));
    } else {
      // Fallback circle badge when Path2D is absent in lightweight mock contexts
      ctx.fillStyle = inkColor;
      ctx.beginPath();
      ctx.arc(32, 34, 16, 0, Math.PI * 2);
      ctx.fill();
    }
    ctx.restore();
  }

  function drawRedactedBox(ctx, x, y, w, h, pal, radius = 6) {
    ctx.save();
    roundRectPath(ctx, x, y, w, h, radius);
    ctx.fillStyle = pal.redactBg;
    ctx.fill();
    ctx.clip();
    ctx.strokeStyle = pal.redactStripe;
    ctx.lineWidth = 5;
    const step = 12;
    for (let d = -h; d < w + h; d += step) {
      ctx.beginPath();
      ctx.moveTo(x + d, y + h);
      ctx.lineTo(x + d + h, y);
      ctx.stroke();
    }
    ctx.fillStyle = pal.redactFg;
    ctx.font = `500 10.5px ${pal.mono}`;
    ctx.textBaseline = "middle";
    ctx.textAlign = "center";
    const label = redactLabel();
    ctx.fillText(label, x + w / 2, y + h / 2, Math.max(40, w - 16));
    ctx.restore();
  }

  function measureTextW(ctx, str) {
    return ctx.measureText(String(str ?? "")).width;
  }

  function inlineWidth(line) {
    return line.reduce((width, seg) => width + seg.w + (["code", "kbd", "masked"].includes(seg.kind) ? 2 : 0), 0);
  }

  function tokenFont(tok, baseSize, baseWeight, pal) {
    if (tok.kind === "masked") return "500 11px " + pal.mono;
    const weight = hasInlineStyle(tok, "bold") ? Math.max(600, baseWeight) : baseWeight;
    const slant = hasInlineStyle(tok, "italic") ? "italic " : "";
    const mono = tok.kind === "code" || tok.kind === "kbd";
    const size = mono ? Math.max(11, baseSize - 1.5) : baseSize;
    return slant + weight + " " + size + "px " + (mono ? pal.mono : pal.sans);
  }

  function layoutInlineTokens(ctx, tokens, maxW, baseSize, baseWeight, pal) {
    const lines = [];
    let cur = [];
    let curW = 0;

    const pushLine = (nextWidth = Infinity) => {
      const last = cur.at(-1);
      const carry = cur.length > 1 && /^[（［｛《〈「『【〔]$/.test(last.text) && last.w + nextWidth <= maxW;
      if (carry) cur.pop();
      lines.push(cur);
      cur = carry ? [last] : [];
      curW = carry ? last.w : 0;
    };

    for (const tok of tokens) {
      if (tok.kind === "break") { pushLine(); continue; }
      if (tok.kind === "masked") {
        ctx.font = tokenFont(tok, baseSize, baseWeight, pal);
        const w = measureTextW(ctx, "•••") + 12;
        if (cur.length && curW + w + 2 > maxW) pushLine();
        cur.push({ ...tok, w });
        curW += w + 2;
        continue;
      }
      if (tok.kind === "code" || tok.kind === "kbd") {
        ctx.font = tokenFont(tok, baseSize, baseWeight, pal);
        const rawW = measureTextW(ctx, tok.text) + 10;
        if (rawW + 2 <= maxW) {
          if (cur.length && curW + rawW + 2 > maxW) pushLine(rawW + 2);
          cur.push({ ...tok, w: rawW });
          curW += rawW + 2;
          continue;
        }
        // Long inline code: split cleanly by character so it never overflows
        if (cur.length && curW + measureTextW(ctx, Array.from(tok.text)[0]) + 12 > maxW) pushLine();
        let seg = "";
        for (const ch of tok.text) {
          const next = seg + ch;
          if (seg && curW + measureTextW(ctx, next) + 12 > maxW) {
            cur.push({ ...tok, text: seg, w: measureTextW(ctx, seg) + 10 });
            pushLine();
            seg = ch;
          } else {
            seg = next;
          }
        }
        if (seg) {
          const w = measureTextW(ctx, seg) + 10;
          cur.push({ ...tok, text: seg, w });
          curW += w + 2;
        }
        continue;
      }

      // Split plain/styled text into CJK chars + Latin words + spaces
      ctx.font = tokenFont(tok, baseSize, baseWeight, pal);
      const pieces = String(tok.text || "").match(/[\u3000-\u9fff\uf900-\ufaff\uff00-\uffef]|\s+|[^\s\u3000-\u9fff\uf900-\ufaff\uff00-\uffef]+/g) || [];
      for (const piece of pieces) {
        const pw = measureTextW(ctx, piece);
        if (cur.length && curW + pw > maxW) {
          if (/^\s+$/.test(piece)) continue;
          const prev = cur.at(-1);
          const carry = /^[、。，；：！？％）］｝》〉」』】〕]/.test(piece) &&
            cur.length > 1 && prev.text.trim() && inlineWidth([prev]) + pw <= maxW;
          if (carry) cur.pop();
          pushLine(carry ? Infinity : pw);
          if (carry) {
            cur.push(prev);
            curW = inlineWidth(cur);
          }
        }
        if (pw <= maxW) {
          cur.push({ ...tok, text: piece, w: pw });
          curW += pw;
        } else {
          // Very long unbreakable word (URL / hash): break by char
          let buf = "";
          for (const ch of piece) {
            const next = buf + ch;
            if (buf && curW + measureTextW(ctx, next) > maxW) {
              cur.push({ ...tok, text: buf, w: measureTextW(ctx, buf) });
              pushLine();
              buf = ch;
            } else {
              buf = next;
            }
          }
          if (buf) {
            const bw = measureTextW(ctx, buf);
            cur.push({ ...tok, text: buf, w: bw });
            curW += bw;
          }
        }
      }
    }
    if (cur.length || !lines.length) lines.push(cur);
    return lines;
  }

  function paintInlineLines(ctx, lines, x, y, lineH, baseSize, baseWeight, fgColor, pal, opts = {}) {
    const isUser = !!opts.isUser;
    ctx.textBaseline = "alphabetic";
    ctx.textAlign = "left";
    for (let li = 0; li < lines.length; li++) {
      let cx = x;
      const baseY = y + li * lineH + baseSize * 0.88;
      for (const seg of lines[li]) {
        ctx.font = tokenFont(seg, baseSize, baseWeight, pal);
        if (seg.kind === "masked") {
          const pillH = Math.round(baseSize * 1.15);
          const pillY = baseY - baseSize * 0.88;
          roundRectPath(ctx, cx, pillY, seg.w, pillH, 4 * pal.round);
          ctx.fillStyle = pal.redactBg;
          ctx.fill();
          ctx.fillStyle = pal.redactFg;
          ctx.fillText("•••", cx + 6, baseY);
          cx += seg.w + 2;
        } else if (seg.kind === "code" || seg.kind === "kbd") {
          const pillH = Math.round(baseSize * 1.18);
          const pillY = baseY - baseSize * 0.88;
          roundRectPath(ctx, cx, pillY, seg.w, pillH, 4 * pal.round);
          ctx.fillStyle = isUser ? "rgba(128,128,128,0.22)" : pal.bg3;
          ctx.fill();
          if (seg.kind === "kbd") {
            ctx.strokeStyle = pal.line2;
            ctx.lineWidth = 1;
            ctx.stroke();
          }
          ctx.fillStyle = fgColor;
          ctx.fillText(seg.text, cx + 5, baseY);
          cx += seg.w + 2;
        } else {
          if (hasInlineStyle(seg, "mark")) {
            ctx.fillStyle = pal.attnSoft;
            ctx.fillRect(cx, baseY - baseSize * 0.88, seg.w, baseSize * 1.15);
          }
          ctx.fillStyle = fgColor;
          ctx.fillText(seg.text, cx, baseY);
          cx += seg.w;
        }
        const strike = hasInlineStyle(seg, "strike");
        const link = hasInlineStyle(seg, "link");
        if (strike || link) {
          const pill = seg.kind === "code" || seg.kind === "kbd";
          const end = cx - (pill ? 7 : 0);
          const start = end - seg.w + (pill ? 10 : 0);
          ctx.strokeStyle = fgColor;
          ctx.lineWidth = 1;
          for (const lineY of [strike ? baseY - baseSize * 0.3 : null, link ? baseY + 2 : null]) {
            if (lineY === null) continue;
            ctx.beginPath();
            ctx.moveTo(start, lineY);
            ctx.lineTo(end, lineY);
            ctx.stroke();
          }
        }
      }
    }
  }

  function wrapMonoLine(ctx, text, maxW, font) {
    ctx.font = font;
    const s = String(text ?? "");
    if (!s) return [""];
    const out = [];
    let buf = "";
    for (const ch of s) {
      const next = buf + ch;
      if (buf && measureTextW(ctx, next) > maxW) {
        out.push(buf);
        buf = ch;
      } else {
        buf = next;
      }
    }
    out.push(buf);
    return out;
  }

  const highlighter = window.duomuHighlight?.createHighlighter(esc);

  function highlightedFenceLines(block, sanitize) {
    if (!block.lines.length) return [];
    const safe = block.lines.map((line) => sanitizePlainText(line.text, sanitize));
    const lang = highlighter?.detectCodeLang(block.lang);
    if (!lang) return block.lines.map((line) => renderCodeLineHtml(line.text, sanitize));
    const markup = highlighter.highlightCode(safe.join("\n"), lang.id);
    return highlighter.splitHighlightedLines(markup).map((line, index) => (
      safe[index] === block.lines[index].text ? line : renderCodeLineHtml(block.lines[index].text, sanitize)
    ));
  }

  function wrapCodeRuns(ctx, markup, maxW) {
    // The local highlighter only emits balanced spans and escaped source text.
    const lines = [[]];
    const styles = [];
    let width = 0, column = 0;
    for (const token of markup.match(/<[^>]*>|[^<]+/g) || []) {
      if (token.startsWith("</")) {
        styles.pop();
      } else if (token.startsWith("<")) {
        styles.push(/^<span class="hl-([a-z-]+)">/.exec(token)?.[1]);
      } else {
        for (const char of window.duomuMarkdown.unesc(token)) {
          const text = char === "\t" ? " ".repeat(4 - column % 4) : char;
          const w = measureTextW(ctx, text);
          if (width && width + w > maxW) {
            lines.push([]);
            width = 0;
          }
          const runs = lines.at(-1), style = styles.at(-1);
          if (runs.length && runs.at(-1).style === style) runs.at(-1).text += text;
          else runs.push({ text, style });
          column += text.length;
          width += w;
        }
      }
    }
    return lines;
  }

  function calloutToneColor(tone, pal) {
    if (tone === "tip") return pal.ok;
    if (tone === "important") return pal.hlFn;
    if (tone === "warning") return pal.attn;
    if (tone === "caution") return pal.danger;
    return pal.pin;
  }

  const quoteInset = 12;
  const quotePad = 6;
  const quoteSourceLineH = 17;
  const quoteLineH = 21;

  function quoteNote(block) {
    return tx("cite.note", "意见：{note}", { note: block.note });
  }

  function layoutQuote(ctx, block, maxW, pal, san) {
    const width = maxW - quoteInset - quotePad;
    const title = block.title
      ? layoutInlineTokens(ctx, splitSensitiveSegments(block.title, san), width, 12, 600, pal)
      : [];
    const body = layoutInlineTokens(ctx, tokenizeInline(block.text, san), width, 13.5, 400, pal);
    const note = block.note ? layoutInlineTokens(ctx, tokenizeInline(quoteNote(block), san), width, 12, 400, pal) : [];
    const h = quotePad * 2 + title.length * quoteSourceLineH + body.length * quoteLineH + note.length * quoteSourceLineH;
    return { title, body, note, h };
  }

  function paintQuote(ctx, block, x, y, w, pal, isUser = false) {
    const fg = isUser ? pal.userFg : pal.fg2;
    if (block.title.length && !isUser) {
      roundRectPath(ctx, x, y, w, block.h, 5 * pal.round);
      ctx.fillStyle = pal.bg2;
      ctx.fill();
    }
    ctx.fillStyle = pal.line2;
    ctx.fillRect(x, y + quotePad, 2, block.h - quotePad * 2);
    const textX = x + quoteInset;
    let textY = y + quotePad;
    paintInlineLines(ctx, block.title, textX, textY, quoteSourceLineH, 12, 600, fg, pal, { isUser });
    textY += block.title.length * quoteSourceLineH;
    paintInlineLines(ctx, block.body, textX, textY, quoteLineH, 13.5, 400, fg, pal, { isUser });
    textY += block.body.length * quoteLineH;
    paintInlineLines(ctx, block.note, textX, textY, quoteSourceLineH, 12, 400, fg, pal, { isUser });
  }

  function layoutBlocks(ctx, blocks, { x, width, startY, gap = 10, model, pal, mediaMap = null, nested = false }) {
    const ops = [];
    let y = startY;
    const san = model.sanitize;
    const red = model.redactedIds;

    for (let bi = 0; bi < blocks.length; bi++) {
      const blk = blocks[bi];
      if (bi > 0) y += gap;

      if (blk.type === "hr") {
        ops.push({ kind: "divider", x, w: width, y: y + 4 });
        y += 10;
        continue;
      }
      if (blk.type === "heading") {
        const size = blk.level === 1 ? 18 : blk.level === 2 ? 16.5 : 15;
        const lh = Math.round(size * 1.42);
        const lines = layoutInlineTokens(ctx, tokenizeInline(blk.text, san), width, size, 600, pal);
        const h = Math.max(24, lines.length * lh);
        ops.push({ kind: "heading", x, w: width, y, h, size, lh, lines, redacted: !nested && red.has(blk.rid) });
        y += h;
        continue;
      }
      if (blk.type === "paragraph") {
        const fontSize = nested ? 13 : 14.5;
        const lineH = nested ? 20 : 24;
        const lines = layoutInlineTokens(ctx, tokenizeInline(blk.text, san), width, fontSize, 400, pal);
        const h = Math.max(lineH, lines.length * lineH);
        ops.push({ kind: "paragraph", x, w: width, y, h, fontSize, lineH, fg: nested ? pal.fg2 : pal.fg, lines, redacted: !nested && red.has(blk.rid) });
        y += h;
        continue;
      }
      if (blk.type === "kpi") {
        const cols = Math.min(4, Math.max(2, blk.items.length));
        const tileGap = 8;
        const tileW = (width - tileGap * (cols - 1)) / cols;
        const rows = [];
        for (let k = 0; k < blk.items.length; k += cols) {
          const slice = blk.items.slice(k, k + cols);
          let rowH = 62;
          const tiles = slice.map((it, ci) => {
            const maskVal = san && isSensitiveKeyLabel(it.label);
            const nameLines = layoutInlineTokens(ctx, tokenizeInline(it.label, san), tileW - 20, 11.5, 400, pal);
            const valTokens = maskVal ? [{ kind: "masked", text: "•••" }] : tokenizeInline(it.value, san);
            const valLines = layoutInlineTokens(ctx, valTokens, tileW - 20, 17, 600, pal);
            const noteLines = it.note ? layoutInlineTokens(ctx, tokenizeInline(it.note, san), tileW - 20, 11, 400, pal) : [];
            const th = 16 + nameLines.length * 16 + valLines.length * 22 + (noteLines.length ? noteLines.length * 15 + 3 : 0);
            if (th > rowH) rowH = th;
            return { x: x + ci * (tileW + tileGap), w: tileW, nameLines, valLines, noteLines, tone: it.tone, redacted: !nested && red.has(it.rid) };
          });
          rows.push({ y, h: rowH, tiles });
          y += rowH + (k + cols < blk.items.length ? tileGap : 0);
        }
        ops.push({ kind: "kpi", x, w: width, rows });
        continue;
      }
      if (blk.type === "timeline") {
        const stepOps = [];
        for (let si = 0; si < blk.items.length; si++) {
          const st = blk.items[si];
          const [k, zh] = TIMELINE_STATES[st.state] || TIMELINE_STATES.pending;
          const label = tx(k, zh);
          ctx.font = `600 12.5px ${pal.sans}`;
          const lblW = measureTextW(ctx, label) + 10;
          const textX = x + 26 + lblW;
          const textMaxW = Math.max(100, x + width - textX);
          const lines = layoutInlineTokens(ctx, tokenizeInline(st.text, san), textMaxW, 13.5, 400, pal);
          const sh = Math.max(24, lines.length * 21);
          stepOps.push({ y, h: sh, state: st.state, label, lblW, textX, lines, redacted: !nested && red.has(st.rid) });
          y += sh + (si < blk.items.length - 1 ? 6 : 0);
        }
        ops.push({ kind: "timeline", x, w: width, steps: stepOps });
        continue;
      }
      if (blk.type === "callout") {
        const [k, zh] = CALLOUT_LABELS[blk.toneKey] || CALLOUT_LABELS.NOTE;
        const title = blk.title || tx(k, zh);
        const pad = 12;
        const contentW = Math.max(100, width - pad * 2 - 4);
        const tLines = layoutInlineTokens(ctx, tokenizeInline(title, san), contentW, 13.5, 600, pal);
        let childOps = [];
        let bLines = [];
        let bodyH = 0;
        if (Array.isArray(blk.blocks) && blk.blocks.length) {
          const bodyY = y + pad + tLines.length * 20 + 6;
          const laid = layoutBlocks(ctx, blk.blocks, {
            x: x + pad + 4,
            width: contentW,
            startY: bodyY,
            gap: 7,
            model,
            pal,
            mediaMap,
            nested: true,
          });
          childOps = laid.ops;
          bodyH = Math.max(0, laid.endY - bodyY);
        } else if (blk.text) {
          bLines = layoutInlineTokens(ctx, tokenizeInline(blk.text, san), contentW, 13.5, 400, pal);
          bodyH = bLines.length * 21;
        }
        const h = pad * 2 + tLines.length * 20 + (bodyH > 0 ? bodyH + (childOps.length ? 6 : 4) : 0);
        ops.push({ kind: "callout", x, w: width, y, h, pad, tone: blk.tone, tLines, bLines, childOps, redacted: !nested && red.has(blk.rid) });
        y += h;
        continue;
      }
      if (blk.type === "quote") {
        const quote = layoutQuote(ctx, blk, width, pal, san);
        ops.push({ ...quote, kind: "quote", x, w: width, y, redacted: !nested && red.has(blk.rid) });
        y += quote.h;
        continue;
      }
      if (blk.type === "list") {
        const listOps = [];
        const fontSize = nested ? 13 : 14;
        const lineH = nested ? 20 : 22;
        for (const [li, it] of blk.items.entries()) {
          const offset = Math.min(8, it.depth) * listIndentStep;
          ctx.font = `500 ${nested ? 12.5 : 13.5}px ${pal.sans}`;
          const markerW = it.marker ? measureTextW(ctx, it.marker) : 0;
          const indent = offset + (it.task ? 22 : Math.max(18, markerW + 8));
          const lines = layoutInlineTokens(ctx, tokenizeInline(it.text, san), Math.max(80, width - indent), fontSize, 400, pal);
          const h = Math.max(lineH, lines.length * lineH);
          listOps.push({ y, h, offset, indent, marker: it.marker, task: it.task, lines, fontSize, lineH, redacted: !nested && red.has(it.rid) });
          y += h + (li < blk.items.length - 1 ? 4 : 0);
        }
        ops.push({ kind: "list", x, w: width, items: listOps });
        continue;
      }
      if (blk.type === "table") {
        const slices = tableColumnSlices(blk.align.length, width);
        for (let si = 0; si < slices.length; si++) {
          if (si > 0) y += 8;
          const { start, end } = slices[si];
          const colCount = end - start;
          const colW = width / colCount;
          const cellPadX = Math.min(9, colW / 6), cellPadY = 7;
          const cellInnerW = Math.max(1, colW - cellPadX * 2);
          const headCells = Array.from({ length: colCount }, (_, ci) => (
            layoutInlineTokens(ctx, tokenizeInline(blk.headers[start + ci] || "", san), cellInnerW, 12.5, 600, pal)
          ));
          const headH = Math.max(28, Math.max(...headCells.map((ls) => ls.length)) * 18 + cellPadY * 2);
          const startYTable = y;
          y += headH;
          const rowOps = [];
          for (const r of blk.rows) {
            const rCells = Array.from({ length: colCount }, (_, ci) => {
              const colIndex = start + ci;
              const tokens = shouldMaskTableCell(blk, r, colIndex, san)
                ? [{ kind: "masked", text: "•••" }]
                : tokenizeInline(r.cells[colIndex] || "", san);
              return layoutInlineTokens(ctx, tokens, cellInnerW, 12.5, 400, pal);
            });
            const rh = Math.max(28, Math.max(...rCells.map((ls) => ls.length)) * 18 + cellPadY * 2);
            rowOps.push({ y, h: rh, cells: rCells, redacted: !nested && red.has(r.rid) });
            y += rh;
          }
          ops.push({
            kind: "table",
            x,
            w: width,
            y: startYTable,
            h: y - startYTable,
            colCount,
            colW,
            cellPadX,
            cellPadY,
            headH,
            headCells,
            align: blk.align.slice(start, end),
            rows: rowOps,
          });
        }
        continue;
      }
      if (blk.type === "code") {
        const startYCode = y;
        const headH = 28;
        y += headH + 8;
        const codeFont = `400 12px ${pal.mono}`;
        const codeX = x + 42;
        const codeMaxW = Math.max(80, width - 52);
        const lineOps = [];
        const highlighted = highlightedFenceLines(blk, san);
        for (const [li, ln] of blk.lines.entries()) {
          ctx.font = codeFont;
          const wrapped = wrapCodeRuns(ctx, highlighted[li], codeMaxW);
          const lh = wrapped.length * 18;
          lineOps.push({ y, h: lh, num: li + 1, wrapped, redacted: !nested && red.has(ln.rid) });
          y += lh;
        }
        y += 8;
        const moreH = blk.omittedLines > 0 ? 24 : 0;
        y += moreH;
        ops.push({
          kind: "code",
          x,
          w: width,
          y: startYCode,
          h: y - startYCode,
          headH,
          lang: sanitizePlainText(blk.lang, san),
          diff: blk.diff,
          codeX,
          lines: lineOps,
          omittedLines: blk.omittedLines,
          moreH,
        });
        continue;
      }
      if (blk.type === "math") {
        const font = `400 13px ${pal.mono}`;
        const display = sanitizePlainText(blk.text, san);
        const wrapped = display.split("\n").flatMap((line) => wrapMonoLine(ctx, line, Math.max(80, width - 24), font));
        const h = Math.max(34, wrapped.length * 20 + 16);
        ops.push({ kind: "math", x, w: width, y, h, wrapped, redacted: !nested && red.has(blk.rid) });
        y += h;
        continue;
      }
      if (blk.type === "details") {
        const padXInner = 12;
        const padTop = 10;
        const padBot = 12;
        const contentW = Math.max(100, width - padXInner * 2);
        const tLines = layoutInlineTokens(ctx, tokenizeInline(`▾ ${blk.title}`, san), contentW, 13.5, 600, pal);
        const titleH = tLines.length * 20;
        let childOps = [];
        let bodyH = 0;
        if (Array.isArray(blk.blocks) && blk.blocks.length) {
          const bodyY = y + padTop + titleH + 8;
          const laid = layoutBlocks(ctx, blk.blocks, {
            x: x + padXInner,
            width: contentW,
            startY: bodyY,
            gap: 8,
            model,
            pal,
            mediaMap,
            nested: true,
          });
          childOps = laid.ops;
          bodyH = Math.max(0, laid.endY - bodyY);
        } else if (blk.body) {
          const bLines = layoutInlineTokens(ctx, tokenizeInline(blk.body, san), contentW, 12.5, 400, pal);
          const bodyY = y + padTop + titleH + 6;
          bodyH = bLines.length * 19;
          childOps = [{ kind: "details-text", x: x + padXInner, w: contentW, y: bodyY, h: bodyH, lines: bLines }];
        }
        const h = padTop + titleH + (bodyH > 0 ? 8 + bodyH : 0) + padBot;
        ops.push({ kind: "details", x, w: width, y, h, padX: padXInner, padTop, tLines, childOps, redacted: !nested && red.has(blk.rid) });
        y += h;
        continue;
      }
      if (blk.type === "media" || blk.type === "image") {
        const isImg = blk.type === "image";
        const title = isImg
          ? tx("shareCard.imageChip", "图片 · {name}", { name: blk.names.map((n) => (san ? "•••" : n)).join(" · ") })
          : mediaTypeTitle(blk.mediaKind, blk.title ? sanitizePlainText(blk.title, san) : "");
        const badge = isImg ? "IMAGE" : blk.mediaKind.toUpperCase();
        const capKey = isImg ? (blk.paths?.[0] ? `img:${blk.paths[0]}` : "") : blk.mediaKey;
        const captured = !(!nested && red.has(blk.rid)) && capKey && !(isImg && san)
          ? lookupCapturedMedia(mediaMap, capKey, isImg ? false : san)
          : null;
        let drawW = 0, drawH = 0;
        if (captured?.img && captured.width > 0 && captured.height > 0) {
          const vector = blk.mediaKind === "svg";
          const maxImgW = vector ? width : Math.max(80, width - 24);
          const maxImgH = model.scopeMode === "block" && blk.mediaKind === "mermaid"
            ? 720
            : (blk.mediaKind === "mermaid" ? 520 : 260);
          const ratio = Math.min(maxImgW / captured.width, maxImgH / captured.height, 1);
          drawW = Math.max(vector ? 1 : 40, Math.round(captured.width * ratio));
          drawH = Math.max(vector ? 1 : 32, Math.round(captured.height * ratio));
        }
        if (blk.mediaKind === "svg" && drawH > 0) {
          ops.push({ kind: "svg", x, w: width, imgW: drawW, y, h: drawH, captured, fallback: mediaFallbackText("svg") });
          y += drawH;
          continue;
        }
        const h = drawH > 0 ? 44 + drawH : 68;
        ops.push({
          kind: "media",
          x,
          w: width,
          y,
          h,
          mediaKind: isImg ? "image" : blk.mediaKind,
          title,
          badge,
          fallback: isImg ? tx("shareCard.imagePlaceholder", "已附图片（本地安全占位）") : mediaFallbackText(blk.mediaKind),
          captured,
          drawW,
          drawH,
          redacted: !nested && red.has(blk.rid),
        });
        y += h;
        continue;
      }
      if (blk.type === "attach") {
        const label = tx("shareCard.attachChip", "附件 · {n} 个文件", { n: blk.count });
        ops.push({ kind: "attach", x, w: width, y, h: 28, label, redacted: !nested && red.has(blk.rid) });
        y += 28;
      }
    }

    return { ops, endY: y };
  }

  function layoutCardCanvas(ctx, model, pal, mediaMap = null) {
    const cardW = normalizeCardWidth(model.cardWidth);
    const padX = pal.page ? Math.round(cardW * 0.05 + 10) : CARD_PAD_X;
    const innerW = cardW - padX * 2;
    const ops = [];
    let y = CARD_PAD_TOP;
    const san = model.sanitize;
    const red = model.redactedIds;

    // 1. Header eyebrow + date
    if (model.showEyebrow || model.dateText) {
      const headY = y;
      let topicLines = [];
      let dateW = 0;
      if (model.dateText) {
        ctx.font = `400 11.5px ${pal.sans}`;
        dateW = measureTextW(ctx, model.dateText) + 12;
      }
      const topicMaxW = Math.max(120, innerW - dateW);
      if (model.showEyebrow) {
        topicLines = layoutInlineTokens(ctx, tokenizeInline(model.topic, san), topicMaxW, 13, 600, pal).slice(0, 2);
      }
      const headH = Math.max(22, topicLines.length * 19);
      ops.push({
        kind: "header",
        x: padX,
        w: innerW,
        y: headY,
        h: headH,
        topicLines,
        dateText: model.dateText,
        showEyebrow: model.showEyebrow,
        redacted: red.has("eyebrow"),
        topicMaxW,
      });
      y += headH + 14;
      ops.push({ kind: "divider", x: padX, w: innerW, y: y - 6, double: pal.page });
      y += 6;
    }

    // 2. Messages
    for (let mi = 0; mi < model.messages.length; mi++) {
      const msg = model.messages[mi];
      if (mi > 0) y += 16;

      if (msg.role === "user") {
        if (!model.hideUser) {
          ops.push({ kind: "user-meta", x: padX, w: innerW, y, author: msg.author, time: msg.time });
          y += 18;
        }
        const stampSpace = 32;
        const bubbleMaxW = pal.page ? innerW - stampSpace : Math.round(innerW * 0.88);
        const bubblePadX = pal.page ? 0 : 15;
        const padY = pal.page ? 0 : 10;
        const textMaxW = bubbleMaxW - bubblePadX * 2;
        const innerOps = [];
        let by = 0;
        let maxLineW = 0;
        for (const blk of msg.blocks) {
          if (by > 0) by += 6;
          if (blk.type === "attach") {
            const label = tx("shareCard.attachChip", "附件 · {n} 个文件", { n: blk.count });
            ctx.font = `500 12px ${pal.sans}`;
            const w = Math.min(textMaxW, measureTextW(ctx, label) + 18);
            maxLineW = Math.max(maxLineW, w);
            innerOps.push({ kind: "user-attach", y: by, h: 24, w, label, redacted: red.has(blk.rid) });
            by += 24;
          } else if (blk.type === "quote") {
            const quote = layoutQuote(ctx, blk, textMaxW, pal, san);
            maxLineW = textMaxW;
            innerOps.push({ ...quote, kind: "user-quote", y: by, redacted: red.has(blk.rid) });
            by += quote.h;
          } else {
            const lines = layoutInlineTokens(ctx, tokenizeInline(blk.text, san), textMaxW, 14, 400, pal);
            for (const ln of lines) {
              const lw = inlineWidth(ln);
              maxLineW = Math.max(maxLineW, lw);
            }
            const h = Math.max(22, lines.length * 22);
            innerOps.push({ kind: "user-para", y: by, h, lines, redacted: red.has(blk.rid) });
            by += h;
          }
        }
        const bw = pal.page ? bubbleMaxW : Math.min(bubbleMaxW, Math.max(120, Math.ceil(maxLineW) + bubblePadX * 2));
        const bh = by + padY * 2;
        ops.push({ kind: "user-bubble", padX, innerW, y, x: pal.page ? padX + stampSpace : padX + innerW - bw, w: bw, h: bh, padXInner: bubblePadX, padY, innerOps });
        y += bh;
        if (pal.page) {
          y += 12;
          ops.push({ kind: "divider", x: padX, w: innerW, y });
        }
        continue;
      }

      // Single-block exports keep the content and topic, but omit the reply author row.
      if (model.scopeMode !== "block") {
        ops.push({ kind: "collie-head", x: padX, w: innerW, y, author: msg.author, time: msg.time });
        y += 32;
      }

      const laid = layoutBlocks(ctx, msg.blocks, {
        x: padX,
        width: innerW,
        startY: y,
        gap: 10,
        model,
        pal,
        mediaMap,
        nested: false,
      });
      ops.push(...laid.ops);
      y = laid.endY;
    }

    // 3. Brand footer
    if (model.showStamp) {
      y += 18;
      ops.push({ kind: "divider", x: padX, w: innerW, y, double: pal.page });
      y += 12;
      ops.push({ kind: "footer", x: padX, w: innerW, y });
      y += 16;
    }

    const cardH = Math.ceil(y + CARD_PAD_BOT);
    const totalW = cardW + pal.stagePad * 2;
    const totalH = cardH + pal.stagePad * 2;
    return { ops, cardW, cardH, totalW, totalH, padX };
  }

  function tableColumnSlices(colCount, width) {
    if (colCount <= 1 || width / colCount >= MIN_TABLE_COL_W) {
      return [{ start: 0, end: colCount }];
    }
    const maxCols = Math.max(1, Math.floor(width / MIN_TABLE_COL_W));
    const bandCount = Math.ceil(colCount / maxCols);
    const slices = [];
    let cursor = 0;
    for (let b = 0; b < bandCount; b++) {
      const size = Math.ceil((colCount - cursor) / (bandCount - b));
      slices.push({ start: cursor, end: cursor + size });
      cursor += size;
    }
    return slices;
  }

  function pickSafeScale(totalW, totalH, desired = 2) {
    let scale = desired;
    while (
      scale > 1 && (
        Math.round(totalW * scale) * Math.round(totalH * scale) > MAX_CANVAS_AREA
        || Math.round(totalW * scale) > MAX_CANVAS_SIDE
        || Math.round(totalH * scale) > MAX_CANVAS_SIDE
      )
    ) {
      scale = Math.max(1, +(scale - 0.25).toFixed(2));
    }
    return scale;
  }

  function checkCanvasBudget(totalW, totalH, desired = 2) {
    const scale = pickSafeScale(totalW, totalH, desired);
    const width = Math.round(totalW * scale);
    const height = Math.round(totalH * scale);
    const area = width * height;
    const ok = width > 0 && height > 0
      && width <= MAX_CANVAS_SIDE
      && height <= MAX_CANVAS_SIDE
      && area <= MAX_CANVAS_AREA;
    return { ok, scale, width, height, area, maxArea: MAX_CANVAS_AREA, maxSide: MAX_CANVAS_SIDE };
  }

  function measureShareCanvas(model, pal, opts = {}) {
    const createCanvas = opts.createCanvas || (() => document.createElement("canvas"));
    const measureCanvas = createCanvas();
    const layout = layoutCardCanvas(measureCanvas.getContext("2d"), model, pal, opts.mediaMap || null);
    const budget = checkCanvasBudget(layout.totalW, layout.totalH, opts.scale || 2);
    return {
      layout,
      scale: budget.scale,
      width: budget.width,
      height: budget.height,
      area: budget.area,
      overLimit: !budget.ok,
      budget,
    };
  }

  function paintBlockOps(ctx, ops, pal) {
    for (const op of ops) {
      const ox = op.x ?? 0;
      const ow = op.w ?? 0;
      if (op.kind === "divider") {
        ctx.fillStyle = op.double ? pal.fg2 : pal.line;
        ctx.fillRect(ox, op.y, ow, op.double ? 1.5 : 1);
        if (op.double) ctx.fillRect(ox, op.y + 4, ow, 0.5);
      } else if (op.kind === "header") {
        if (op.showEyebrow) {
          if (op.redacted) {
            drawRedactedBox(ctx, ox, op.y, Math.min(ow, op.topicMaxW), op.h, pal, 6 * pal.round);
          } else {
            paintInlineLines(ctx, op.topicLines, ox, op.y, 19, 13, 600, pal.fg, pal);
          }
        }
        if (op.dateText) {
          ctx.font = `400 11.5px ${pal.sans}`;
          ctx.fillStyle = pal.fg3;
          ctx.textAlign = "right";
          ctx.textBaseline = "alphabetic";
          ctx.fillText(op.dateText, ox + ow, op.y + 14);
          ctx.textAlign = "left";
        }
      } else if (op.kind === "user-meta") {
        ctx.font = `500 11.5px ${pal.sans}`;
        ctx.fillStyle = pal.fg3;
        ctx.textAlign = pal.page ? "left" : "right";
        ctx.textBaseline = "alphabetic";
        const meta = op.time ? `${op.author} · ${op.time}` : op.author;
        ctx.fillText(meta, pal.page ? ox + 32 : ox + ow, op.y + 12, ow - 32);
        ctx.textAlign = "left";
      } else if (op.kind === "user-bubble") {
        if (pal.page) {
          ctx.strokeStyle = pal.stamp;
          ctx.lineWidth = 1;
          ctx.strokeRect(op.padX + 0.5, op.y + 1.5, 20, 20);
          ctx.font = `600 12px ${pal.sans}`;
          ctx.fillStyle = pal.stamp;
          ctx.textAlign = "center";
          ctx.textBaseline = "middle";
          ctx.fillText(tx("shareCard.questionStamp", "问"), op.padX + 10.5, op.y + 12);
          ctx.textAlign = "left";
        } else {
          roundRectPath(ctx, op.x, op.y, op.w, op.h, 12);
          ctx.fillStyle = pal.userBg;
          ctx.fill();
        }
        for (const sub of op.innerOps) {
          const sx = op.x + op.padXInner;
          const sy = op.y + op.padY + sub.y;
          if (sub.redacted) {
            drawRedactedBox(ctx, sx, sy, op.w - op.padXInner * 2, sub.h, pal, 5 * pal.round);
          } else if (sub.kind === "user-attach") {
            roundRectPath(ctx, sx, sy, sub.w, sub.h, 6 * pal.round);
            ctx.fillStyle = "rgba(128,128,128,0.18)";
            ctx.fill();
            ctx.font = `500 12px ${pal.sans}`;
            ctx.fillStyle = pal.userFg;
            ctx.textBaseline = "middle";
            ctx.fillText(sub.label, sx + 9, sy + sub.h / 2);
          } else if (sub.kind === "user-quote") {
            paintQuote(ctx, sub, sx, sy, op.w - op.padXInner * 2, pal, true);
          } else {
            paintInlineLines(ctx, sub.lines, sx, sy, 22, 14, 400, pal.userFg, pal, { isUser: true });
          }
        }
      } else if (op.kind === "collie-head") {
        roundRectPath(ctx, ox, op.y, 24, 24, 7 * pal.round);
        ctx.fillStyle = pal.bg;
        ctx.fill();
        ctx.strokeStyle = pal.line;
        ctx.lineWidth = 1;
        ctx.stroke();
        drawDuomuMark(ctx, ox + 3, op.y + 3, 18, pal.fg);
        ctx.font = `600 13.5px ${pal.sans}`;
        ctx.fillStyle = pal.fg;
        ctx.textBaseline = "middle";
        ctx.fillText(op.author, ox + 30, op.y + 12, ow * 0.52);
        if (op.time) {
          const aw = Math.min(measureTextW(ctx, op.author), ow * 0.52);
          ctx.font = `400 11.5px ${pal.sans}`;
          ctx.fillStyle = pal.fg3;
          ctx.fillText(op.time, ox + 38 + aw, op.y + 12, ow - 38 - aw);
        }
      } else if (op.kind === "heading") {
        if (op.redacted) drawRedactedBox(ctx, ox, op.y, ow, op.h, pal, 6 * pal.round);
        else paintInlineLines(ctx, op.lines, ox, op.y, op.lh, op.size, 600, pal.fg, pal);
      } else if (op.kind === "paragraph") {
        if (op.redacted) drawRedactedBox(ctx, ox, op.y, ow, op.h, pal, 6 * pal.round);
        else paintInlineLines(ctx, op.lines, ox, op.y, op.lineH || 24, op.fontSize || 14.5, 400, op.fg || pal.fg, pal);
      } else if (op.kind === "details-text") {
        paintInlineLines(ctx, op.lines, ox, op.y, 19, 12.5, 400, pal.fg2, pal);
      } else if (op.kind === "kpi") {
        for (const row of op.rows) {
          for (const tile of row.tiles) {
            if (tile.redacted) {
              drawRedactedBox(ctx, tile.x, row.y, tile.w, row.h, pal, 9 * pal.round);
              continue;
            }
            roundRectPath(ctx, tile.x, row.y, tile.w, row.h, 9 * pal.round);
            ctx.fillStyle = pal.bg2;
            ctx.fill();
            ctx.strokeStyle = pal.line;
            ctx.lineWidth = 1;
            ctx.stroke();
            let ty = row.y + 8;
            paintInlineLines(ctx, tile.nameLines, tile.x + 10, ty, 16, 11.5, 400, pal.fg3, pal);
            ty += tile.nameLines.length * 16;
            paintInlineLines(ctx, tile.valLines, tile.x + 10, ty, 22, 17, 600, pal.fg, pal);
            ty += tile.valLines.length * 22 + 2;
            if (tile.noteLines.length) {
              const nc = tile.tone === "pos" ? pal.ok : tile.tone === "neg" ? pal.danger : pal.fg3;
              paintInlineLines(ctx, tile.noteLines, tile.x + 10, ty, 15, 11, 400, nc, pal);
            }
          }
        }
      } else if (op.kind === "timeline") {
        if (op.steps.length > 1) {
          const first = op.steps[0];
          const last = op.steps[op.steps.length - 1];
          ctx.strokeStyle = pal.line2;
          ctx.lineWidth = 1;
          ctx.beginPath();
          ctx.moveTo(ox + 8.5, first.y + 12);
          ctx.lineTo(ox + 8.5, last.y + 12);
          ctx.stroke();
        }
        for (const st of op.steps) {
          if (st.redacted) {
            drawRedactedBox(ctx, ox, st.y, ow, st.h, pal, 6 * pal.round);
            continue;
          }
          const col = st.state === "done" ? pal.ok : st.state === "failed" ? pal.danger : st.state === "running" ? pal.info : pal.fg3;
          ctx.fillStyle = pal.cardBg;
          ctx.beginPath();
          ctx.arc(ox + 8.5, st.y + 11, 7.5, 0, Math.PI * 2);
          ctx.fill();
          ctx.strokeStyle = col;
          ctx.lineWidth = 1.4;
          ctx.stroke();
          ctx.fillStyle = col;
          ctx.font = `600 9.5px ${pal.sans}`;
          ctx.textAlign = "center";
          ctx.textBaseline = "middle";
          const g = st.state === "done" ? "✓" : st.state === "failed" ? "!" : st.state === "running" ? "●" : "";
          if (g) ctx.fillText(g, ox + 8.5, st.y + 11.5);
          ctx.textAlign = "left";
          ctx.textBaseline = "alphabetic";
          ctx.font = `600 12.5px ${pal.sans}`;
          ctx.fillStyle = pal.fg;
          ctx.fillText(st.label, ox + 24, st.y + 15);
          paintInlineLines(ctx, st.lines, st.textX, st.y, 21, 13.5, 400, pal.fg2, pal);
        }
      } else if (op.kind === "callout") {
        if (op.redacted) {
          drawRedactedBox(ctx, ox, op.y, ow, op.h, pal, 9 * pal.round);
        } else {
          const tone = calloutToneColor(op.tone, pal);
          roundRectPath(ctx, ox, op.y, ow, op.h, 9 * pal.round);
          ctx.fillStyle = pal.bg2;
          ctx.fill();
          ctx.fillStyle = tone;
          roundRectPath(ctx, ox, op.y, 3.5, op.h, 2);
          ctx.fill();
          paintInlineLines(ctx, op.tLines, ox + op.pad + 4, op.y + op.pad, 20, 13.5, 600, tone, pal);
          if (op.childOps?.length) {
            paintBlockOps(ctx, op.childOps, pal);
          } else if (op.bLines.length) {
            paintInlineLines(ctx, op.bLines, ox + op.pad + 4, op.y + op.pad + op.tLines.length * 20 + 4, 21, 13.5, 400, pal.fg, pal);
          }
        }
      } else if (op.kind === "quote") {
        if (op.redacted) {
          drawRedactedBox(ctx, ox, op.y, ow, op.h, pal, 6 * pal.round);
        } else {
          paintQuote(ctx, op, ox, op.y, ow, pal);
        }
      } else if (op.kind === "list") {
        for (const it of op.items) {
          if (it.redacted) {
            drawRedactedBox(ctx, ox, it.y, ow, it.h, pal, 5 * pal.round);
            continue;
          }
          const markerX = ox + it.offset;
          const fontSize = it.fontSize || 14;
          const lineH = it.lineH || 22;
          const baseline = it.y + fontSize * 0.88;
          if (it.task) {
            roundRectPath(ctx, markerX, it.y + 2, 14, 14, 3 * pal.round);
            if (it.task === "done") {
              ctx.fillStyle = pal.accent;
              ctx.fill();
              ctx.fillStyle = pal.onAccent;
              ctx.font = `700 10px ${pal.sans}`;
              ctx.textAlign = "center";
              ctx.textBaseline = "middle";
              ctx.fillText("✓", markerX + 7, it.y + 9.5);
              ctx.textAlign = "left";
            } else {
              ctx.strokeStyle = pal.line2;
              ctx.lineWidth = 1.2;
              ctx.stroke();
            }
          } else if (it.marker) {
            ctx.font = `500 ${fontSize - 0.5}px ${pal.sans}`;
            ctx.fillStyle = pal.marker;
            ctx.textBaseline = "alphabetic";
            ctx.fillText(it.marker, markerX + 1, baseline);
          } else {
            ctx.fillStyle = pal.marker;
            ctx.beginPath();
            ctx.arc(markerX + 5.5, baseline - 4.5, 2.35, 0, Math.PI * 2);
            ctx.fill();
          }
          paintInlineLines(ctx, it.lines, ox + it.indent, it.y, lineH, fontSize, 400, pal.fg, pal);
        }
      } else if (op.kind === "table") {
        roundRectPath(ctx, ox, op.y, ow, op.h, pal.page ? 0 : 9 * pal.round);
        ctx.fillStyle = pal.cardBg;
        ctx.fill();
        ctx.save();
        ctx.clip();
        ctx.fillStyle = pal.bg2;
        ctx.fillRect(ox, op.y, ow, op.headH);
        const paintCells = (cells, cellY, cellH, weight, color) => {
          for (const [ci, lines] of cells.entries()) {
            const colX = ox + ci * op.colW;
            const cx = colX + op.cellPadX;
            ctx.save();
            roundRectPath(ctx, colX, cellY, op.colW, cellH, 0);
            ctx.clip();
            for (const [lineIndex, line] of lines.entries()) {
              const remaining = Math.max(0, op.colW - op.cellPadX * 2 - inlineWidth(line));
              const offset = op.align[ci] === "right" ? remaining : op.align[ci] === "center" ? remaining / 2 : 0;
              paintInlineLines(ctx, [line], cx + offset, cellY + op.cellPadY + lineIndex * 18, 18, 12.5, weight, color, pal);
            }
            ctx.restore();
          }
        };
        paintCells(op.headCells, op.y, op.headH, 600, pal.fg2);
        ctx.strokeStyle = pal.line;
        ctx.lineWidth = 1;
        ctx.beginPath();
        ctx.moveTo(ox, op.y + op.headH + 0.5);
        ctx.lineTo(ox + ow, op.y + op.headH + 0.5);
        ctx.stroke();
        for (let ri = 0; ri < op.rows.length; ri++) {
          const r = op.rows[ri];
          if (r.redacted) {
            drawRedactedBox(ctx, ox + 4, r.y + 2, ow - 8, r.h - 4, pal, 4 * pal.round);
          } else {
            paintCells(r.cells, r.y, r.h, 400, pal.fg);
          }
          if (!pal.page && ri < op.rows.length - 1) {
            ctx.strokeStyle = pal.line;
            ctx.beginPath();
            ctx.moveTo(ox, r.y + r.h + 0.5);
            ctx.lineTo(ox + ow, r.y + r.h + 0.5);
            ctx.stroke();
          }
        }
        ctx.restore();
        if (pal.page) {
          ctx.fillStyle = pal.fg2;
          ctx.fillRect(ox, op.y, ow, 1.5);
          ctx.fillRect(ox, op.y + op.h - 1.5, ow, 1.5);
        } else {
          roundRectPath(ctx, ox, op.y, ow, op.h, 9 * pal.round);
          ctx.strokeStyle = pal.line;
          ctx.lineWidth = 1;
          ctx.stroke();
        }
      } else if (op.kind === "code") {
        roundRectPath(ctx, ox, op.y, ow, op.h, 10 * pal.round);
        ctx.fillStyle = pal.codeBg;
        ctx.fill();
        ctx.save();
        ctx.clip();
        ctx.fillStyle = pal.bg2;
        ctx.fillRect(ox, op.y, ow, op.headH);
        ctx.font = `500 11.5px ${pal.mono}`;
        ctx.fillStyle = pal.fg3;
        ctx.textBaseline = "middle";
        ctx.fillText(op.lang, ox + 12, op.y + op.headH / 2);
        if (op.diff) {
          const delTxt = `−${op.diff.removed}`;
          const addTxt = `+${op.diff.added}`;
          ctx.textAlign = "right";
          ctx.fillStyle = pal.danger;
          ctx.fillText(delTxt, ox + ow - 12, op.y + op.headH / 2);
          const dw = measureTextW(ctx, delTxt) + 8;
          ctx.fillStyle = pal.ok;
          ctx.fillText(addTxt, ox + ow - 12 - dw, op.y + op.headH / 2);
          ctx.textAlign = "left";
        }
        ctx.strokeStyle = pal.line;
        ctx.beginPath();
        ctx.moveTo(ox, op.y + op.headH + 0.5);
        ctx.lineTo(ox + ow, op.y + op.headH + 0.5);
        ctx.stroke();
        ctx.font = `400 12px ${pal.mono}`;
        ctx.textBaseline = "alphabetic";
        for (const ln of op.lines) {
          if (ln.redacted) {
            drawRedactedBox(ctx, ox + 8, ln.y, ow - 16, ln.h, pal, 4 * pal.round);
            continue;
          }
          ctx.fillStyle = pal.codeLn;
          ctx.textAlign = "right";
          ctx.fillText(String(ln.num), ox + 34, ln.y + 13.5);
          ctx.textAlign = "left";
          for (const [wi, chunks] of ln.wrapped.entries()) {
            let cx = op.codeX;
            for (const chunk of chunks) {
              ctx.fillStyle = pal.syntax[chunk.style] || pal.codeFg;
              ctx.fillText(chunk.text, cx, ln.y + wi * 18 + 13.5);
              cx += measureTextW(ctx, chunk.text);
            }
          }
        }
        if (op.omittedLines > 0) {
          const my = op.y + op.h - op.moreH;
          ctx.strokeStyle = pal.line;
          ctx.beginPath();
          ctx.moveTo(ox, my + 0.5);
          ctx.lineTo(ox + ow, my + 0.5);
          ctx.stroke();
          ctx.font = `400 11px ${pal.sans}`;
          ctx.fillStyle = pal.fg3;
          ctx.textBaseline = "middle";
          ctx.fillText(tx("shareCard.codeOmitted", "其余 {n} 行已省略", { n: op.omittedLines }), ox + 12, my + op.moreH / 2);
        }
        ctx.restore();
        roundRectPath(ctx, ox, op.y, ow, op.h, 10 * pal.round);
        ctx.strokeStyle = pal.line;
        ctx.lineWidth = 1;
        ctx.stroke();
      } else if (op.kind === "math") {
        if (op.redacted) {
          drawRedactedBox(ctx, ox, op.y, ow, op.h, pal, 8 * pal.round);
        } else {
          roundRectPath(ctx, ox, op.y, ow, op.h, 8 * pal.round);
          ctx.fillStyle = pal.bg2;
          ctx.fill();
          ctx.strokeStyle = pal.line;
          ctx.stroke();
          ctx.font = `400 13px ${pal.mono}`;
          ctx.fillStyle = pal.fg;
          ctx.textAlign = "center";
          ctx.textBaseline = "alphabetic";
          for (let wi = 0; wi < op.wrapped.length; wi++) {
            ctx.fillText(op.wrapped[wi], ox + ow / 2, op.y + 8 + wi * 20 + 14);
          }
          ctx.textAlign = "left";
        }
      } else if (op.kind === "details") {
        if (op.redacted) {
          drawRedactedBox(ctx, ox, op.y, ow, op.h, pal, 9 * pal.round);
        } else {
          roundRectPath(ctx, ox, op.y, ow, op.h, 9 * pal.round);
          ctx.fillStyle = pal.bg2;
          ctx.fill();
          ctx.strokeStyle = pal.line;
          ctx.lineWidth = 1;
          ctx.stroke();
          paintInlineLines(ctx, op.tLines, ox + op.padX, op.y + op.padTop, 20, 13.5, 600, pal.fg, pal);
          if (op.childOps?.length) {
            paintBlockOps(ctx, op.childOps, pal);
          }
        }
      } else if (op.kind === "svg") {
        const imgW = op.imgW ?? op.w;
        try {
          ctx.drawImage(op.captured.img, ox + Math.round((ow - imgW) / 2), op.y, imgW, op.h);
        } catch (error) {
          console.warn("share-card SVG drawing:", error);
          ctx.font = `400 12px ${pal.sans}`;
          ctx.fillStyle = pal.fg3;
          ctx.textBaseline = "top";
          ctx.fillText(op.fallback, ox, op.y, ow);
        }
      } else if (op.kind === "media") {
        if (op.redacted) {
          drawRedactedBox(ctx, ox, op.y, ow, op.h, pal, 10 * pal.round);
        } else {
          roundRectPath(ctx, ox, op.y, ow, op.h, 10 * pal.round);
          ctx.fillStyle = pal.bg2;
          ctx.fill();
          ctx.strokeStyle = pal.line;
          ctx.lineWidth = 1;
          ctx.stroke();
          ctx.font = `600 12.5px ${pal.sans}`;
          ctx.fillStyle = pal.fg2;
          ctx.textBaseline = "middle";
          ctx.fillText(op.title, ox + 12, op.y + 18, ow - 96);
          ctx.font = `500 10.5px ${pal.mono}`;
          const bw = measureTextW(ctx, op.badge) + 12;
          roundRectPath(ctx, ox + ow - 12 - bw, op.y + 9, bw, 18, 9);
          ctx.fillStyle = pal.bg3;
          ctx.fill();
          ctx.fillStyle = pal.fg3;
          ctx.textAlign = "center";
          ctx.fillText(op.badge, ox + ow - 12 - bw / 2, op.y + 18.5);
          ctx.textAlign = "left";
          if (op.captured?.img && op.drawW > 0 && op.drawH > 0) {
            const ix = ox + Math.round((ow - op.drawW) / 2);
            const iy = op.y + 34;
            if (op.mediaKind !== "mermaid") {
              roundRectPath(ctx, ix - 1, iy - 1, op.drawW + 2, op.drawH + 2, 6 * pal.round);
              ctx.fillStyle = pal.cardBg;
              ctx.fill();
            }
            try {
              ctx.drawImage(op.captured.img, ix, iy, op.drawW, op.drawH);
            } catch {
              ctx.font = `400 12px ${pal.sans}`;
              ctx.fillStyle = pal.fg3;
              ctx.fillText(op.fallback, ox + 12, op.y + 48);
            }
          } else {
            ctx.font = `400 12px ${pal.sans}`;
            ctx.fillStyle = pal.fg3;
            ctx.fillText(op.fallback, ox + 12, op.y + 48, ow - 24);
          }
        }
      } else if (op.kind === "attach") {
        if (op.redacted) {
          drawRedactedBox(ctx, ox, op.y, Math.min(260, ow), op.h, pal, 8 * pal.round);
        } else {
          ctx.font = `500 12px ${pal.sans}`;
          const w = Math.min(ow, measureTextW(ctx, op.label) + 22);
          roundRectPath(ctx, ox, op.y, w, op.h, 8 * pal.round);
          ctx.fillStyle = pal.bg2;
          ctx.fill();
          ctx.strokeStyle = pal.line;
          ctx.stroke();
          ctx.fillStyle = pal.fg2;
          ctx.textBaseline = "middle";
          ctx.fillText(op.label, ox + 11, op.y + op.h / 2);
        }
      } else if (op.kind === "footer") {
        ctx.font = `500 12px ${pal.sans}`;
        const markX = pal.page ? ox : ox + ow - measureTextW(ctx, "Duomu") - 21;
        drawDuomuMark(ctx, markX, op.y, 16, pal.fg2);
        ctx.fillStyle = pal.fg2;
        ctx.textBaseline = "middle";
        ctx.fillText("Duomu", markX + 21, op.y + 8);
      }
    }
  }

  function renderShareCanvas(model, pal, opts = {}) {
    const createCanvas = opts.createCanvas || (() => document.createElement("canvas"));
    const measured = opts.measured || measureShareCanvas(model, pal, opts);
    const { layout, scale } = measured;
    if (measured.overLimit) {
      const err = new Error(resolvePngNotice("too-large", "", { w: measured.width, h: measured.height }));
      err.code = "SHARE_CARD_TOO_LARGE";
      err.width = measured.width;
      err.height = measured.height;
      err.maxArea = MAX_CANVAS_AREA;
      err.maxSide = MAX_CANVAS_SIDE;
      throw err;
    }

    const canvas = createCanvas();
    canvas.width = measured.width;
    canvas.height = measured.height;
    const ctx = canvas.getContext("2d");
    ctx.scale(scale, scale);

    // Stage background
    ctx.fillStyle = pal.stageBg;
    if (pal.stageStops && ctx.createLinearGradient) {
      const wash = ctx.createLinearGradient(0, 0, layout.totalW, layout.totalH);
      pal.stageStops.forEach((color, i) => wash.addColorStop(i, color));
      ctx.fillStyle = wash;
    }
    ctx.fillRect(0, 0, layout.totalW, layout.totalH);

    // Card surface
    ctx.save();
    ctx.translate(pal.stagePad, pal.stagePad);
    const cardRadius = pal.stagePad ? 14 : 0;
    roundRectPath(ctx, 0, 0, layout.cardW, layout.cardH, cardRadius);
    ctx.fillStyle = pal.cardBg;
    ctx.fill();
    ctx.strokeStyle = pal.line;
    ctx.lineWidth = 1;
    if (pal.stagePad) ctx.stroke();

    paintBlockOps(ctx, layout.ops, pal);

    ctx.restore();
    return { canvas, width: canvas.width, height: canvas.height, logicalW: layout.totalW, logicalH: layout.totalH, scale };
  }

  function canvasToPngBlob(canvas) {
    return new Promise((resolve, reject) => {
      if (canvas && typeof canvas.toBlob === "function") {
        try {
          canvas.toBlob((blob) => {
            if (blob) resolve(blob);
            else reject(new Error("PNG encoding returned empty blob"));
          }, "image/png");
          return;
        } catch (err) {
          reject(err);
          return;
        }
      }
      if (canvas && typeof canvas.toDataURL === "function") {
        try {
          const dataUrl = canvas.toDataURL("image/png");
          const b64 = dataUrl.split(",")[1] || "";
          const bin = atob(b64);
          const arr = new Uint8Array(bin.length);
          for (let i = 0; i < bin.length; i++) arr[i] = bin.charCodeAt(i);
          resolve(new Blob([arr], { type: "image/png" }));
          return;
        } catch (err) {
          reject(err);
          return;
        }
      }
      reject(new Error("Canvas PNG export unsupported"));
    });
  }

  /* ──────────────────────────────────────────────────────────────────────────
     8. Modal State, Media Capture, Clipboard Copy & Download Controller
     ────────────────────────────────────────────────────────────────────────── */
  const bridge = {
    getContext: null,
    getThumbUrl: null,
    toast: null,
  };

  const state = {
    bundle: null,
    contextMode: "with-q",
    layout: "frame",
    tone: "follow",
    pageSurface: "white",
    frameSurface: "mist",
    pageFont: "sans",
    multiSelectedIds: new Set(),
    showEyebrow: true,
    hideUser: false,
    sanitize: true,
    showStamp: true,
    redactedIds: new Set(),
    deletedIds: new Set(),
    scopeMode: "reply",
    block: null,
    cardWidth: CARD_W,
    editMode: "preview",
    widthFrame: 0,
    pngNotice: "",
    pngNoticeKind: "",
    pngNoticeVars: null,
    pngRenderSeq: 0,
    mediaCaptureSeq: 0,
    mediaCaptureAbort: null,
    mediaPending: false,
    exportOverLimit: false,
    mediaCache: new Map(),
    lastUrl: "",
    lastCanvasMeta: null,
    copyTimer: 0,
    liveCardObserver: null,
    wired: false,
  };

  const notify = (msg, kind = "") => {
    if (typeof bridge.toast === "function") bridge.toast(msg, kind);
  };

  function getModal() {
    return $("#share-card-modal");
  }

  const raf = (fn) => typeof requestAnimationFrame === "function" ? requestAnimationFrame(fn) : setTimeout(fn, 0);
  const caf = (id) => {
    if (typeof cancelAnimationFrame === "function") cancelAnimationFrame(id);
    else clearTimeout(id);
  };

  function setEditMode(mode) {
    state.editMode = ["preview", "trim", "redact"].includes(mode) ? mode : "preview";
    if (state.editMode !== "preview") {
      state.pngNotice = "";
      state.pngNoticeKind = "";
    }
  }

  function blockKindLabel(kind) {
    if (kind === "mermaid") return tx("shareCard.singleMermaid", "单块直出 · Mermaid 图表");
    if (kind === "table") return tx("shareCard.singleTable", "单块直出 · Markdown 表格");
    return tx("shareCard.singleCode", "单块直出 · 代码块");
  }

  function buildFilename(appOpt = null) {
    const now = new Date();
    const pad = (n) => String(n).padStart(2, "0");
    const stamp = `${now.getFullYear()}${pad(now.getMonth() + 1)}${pad(now.getDate())}-${pad(now.getHours())}${pad(now.getMinutes())}`;
    const app = appOpt || getActiveAppearance();
    return `duomu-share-${stamp}-${app.skin}-${app.theme}.png`;
  }

  function isIOSStandalone() {
    if (typeof navigator === "undefined") return false;
    const ua = String(navigator.userAgent || "");
    const ios = /iPad|iPhone|iPod/.test(ua) || (navigator.platform === "MacIntel" && Number(navigator.maxTouchPoints || 0) > 1);
    const standalone = !!navigator.standalone || (typeof matchMedia === "function" && !!matchMedia("(display-mode: standalone)")?.matches);
    return ios && standalone;
  }

  function resolvePngNotice(kind, raw, vars = null) {
    if (kind === "http") return tx("shareCard.httpCopyFallback", "当前为 HTTP 链接，浏览器限制写入剪贴板，可右键预览图复制或点下载 PNG");
    if (kind === "copy-fail") return tx("shareCard.copyFailFallback", "未能写入剪贴板，可右键预览图复制或点下载 PNG");
    if (kind === "ios-save") return tx("shareCard.iosSaveHint", "长按上方预览图即可存储到相册");
    if (kind === "too-large") {
      return tx(
        "shareCard.tooLargeNotice",
        "当前内容尺寸超出 PNG 导出上限（{w} × {h} px），请切换到「删减段落」移除部分内容或减少消息后再导出",
        vars || state.pngNoticeVars || { w: 0, h: 0 },
      );
    }
    return raw || "";
  }

  function clearCopyFeedback(modal) {
    if (state.copyTimer) {
      clearTimeout(state.copyTimer);
      state.copyTimer = 0;
    }
    const btn = modal && $("#sc-copy-btn", modal);
    if (btn) btn.classList.remove("is-copied");
    const lbl = modal && $("#sc-copy-btn-label", modal);
    if (lbl) lbl.textContent = tx("shareCard.copyBtn", "复制图片");
  }

  function showCopyFeedback(modal) {
    clearCopyFeedback(modal);
    const btn = modal && $("#sc-copy-btn", modal);
    if (btn) btn.classList.add("is-copied");
    const lbl = modal && $("#sc-copy-btn-label", modal);
    if (lbl) lbl.textContent = tx("shareCard.copiedBtn", "已复制");
    state.copyTimer = setTimeout(() => clearCopyFeedback(modal), 2000);
  }

  function shareCardDiagramVars(pal) {
    return {
      "--bg": pal.bg, "--bg-2": pal.bg2, "--bg-3": pal.bg3,
      "--line": pal.line, "--line-2": pal.line2, "--fg": pal.fg,
      "--t-meta": pal.fg3, "--t-secondary": pal.fg2, "--accent": pal.accent,
      "--info": pal.info, "--ok": pal.ok, "--attn": pal.attn, "--danger": pal.danger,
      "--sans": pal.sans, "--mono": pal.mono,
      "--diagram-scheme": pal.isDark ? "dark" : "light",
    };
  }

  function walkBlocks(blocks, visitor) {
    for (const blk of blocks || []) {
      visitor(blk);
      if (Array.isArray(blk.blocks) && blk.blocks.length) {
        walkBlocks(blk.blocks, visitor);
      }
    }
  }

  function makeAbortController() {
    if (typeof AbortController === "function") return new AbortController();
    const listeners = new Set();
    const signal = {
      aborted: false,
      reason: undefined,
      addEventListener(type, fn) { if (type === "abort" && typeof fn === "function") listeners.add(fn); },
      removeEventListener(type, fn) { if (type === "abort") listeners.delete(fn); },
      throwIfAborted() { if (this.aborted) throw this.reason || new Error("Aborted"); },
    };
    return {
      signal,
      abort(reason = new Error("Aborted")) {
        if (signal.aborted) return;
        signal.aborted = true;
        signal.reason = reason;
        for (const fn of Array.from(listeners)) { listeners.delete(fn); fn(); }
      },
    };
  }

  function createCaptureSignal(parentSignal, timeoutMs) {
    const ctrl = makeAbortController();
    const abortFromParent = () => ctrl.abort(parentSignal.reason || new Error("Aborted"));
    if (parentSignal?.aborted) {
      abortFromParent();
      return { signal: ctrl.signal, cleanup() {} };
    }
    parentSignal?.addEventListener?.("abort", abortFromParent, { once: true });
    const timer = timeoutMs > 0
      ? setTimeout(() => ctrl.abort(new Error("Timeout")), timeoutMs)
      : 0;
    return {
      signal: ctrl.signal,
      cleanup() {
        if (timer) clearTimeout(timer);
        parentSignal?.removeEventListener?.("abort", abortFromParent);
      },
    };
  }

  function abortMediaCapture() {
    const active = state.mediaCaptureAbort;
    state.mediaCaptureAbort = null;
    if (active) {
      try { active.abort(new Error("Aborted")); } catch {}
    }
  }

  async function captureMediaForModel(model, pal = resolvePalette(getActiveAppearance(), state)) {
    abortMediaCapture();
    const seq = ++state.mediaCaptureSeq;
    const roundController = makeAbortController();
    const roundSignal = roundController.signal;
    state.mediaCaptureAbort = roundController;
    const tasks = [];
    const seen = new Set();
    const san = !!model.sanitize;
    const activeApp = getActiveAppearance();
    const isNarrowViewport = typeof matchMedia === "function"
      && Boolean(matchMedia("(max-width: 760px), (max-height: 500px) and (pointer: coarse)")?.matches);
    const diagramVars = shareCardDiagramVars(pal);
    const diagramTargetWidth = Math.max(360, normalizeCardWidth(model.cardWidth) - 76);

    for (const msg of model.messages) {
      const msgEl = (state.bundle?.msgEl?.dataset?.id === msg.id ? state.bundle.msgEl : null)
        || (typeof document !== "undefined" ? document.querySelector(`.msg[data-id="${CSS.escape ? CSS.escape(msg.id) : msg.id}"]`) : null);
      const topLevelOnly = (el) => !el.closest(".rich-details, .rich-callout");
      const mermaidFigures = msgEl ? $$('figure.rich-card[data-rich-card="mermaid"]', msgEl).filter(topLevelOnly) : [];
      const mermaidFrames = mermaidFigures.length
        ? mermaidFigures.map((fig) => fig.querySelector('.rich-canvas > iframe.rich-diagram'))
        : (msgEl ? $$('figure.rich-card[data-rich-card="mermaid"] .rich-canvas > iframe.rich-diagram', msgEl).filter(topLevelOnly) : []);
      const svgCards = msgEl ? $$('figure.rich-card[data-rich-card="svg"]', msgEl).filter(topLevelOnly) : [];

      walkBlocks(msg.blocks, (blk) => {
        if (blk.type === "media") {
          const cacheKey = mediaCacheKey(blk.mediaKey, san);
          if (seen.has(cacheKey)) return;
          seen.add(cacheKey);
          if (state.mediaCache.has(cacheKey)) return;
          if (blk.mediaKind === "mermaid") {
            const frame = !blk.nested && blk.mediaIndex >= 0 ? mermaidFrames[blk.mediaIndex] : null;
            const exporter = globalThis.duomuRichViewer?.frameSVG;
            const renderer = globalThis.duomuRichText?.renderDiagramSVG;
            const canReuseLive = Boolean(frame && typeof exporter === "function")
              && (!renderer || (!pal.page && pal.theme === activeApp.theme && pal.skin === activeApp.skin && !isNarrowViewport));
            if (canReuseLive || typeof renderer === "function" || (frame && typeof exporter === "function")) {
              tasks.push((async () => {
                let markup = "";
                if (canReuseLive && !roundSignal.aborted) {
                  const scoped = createCaptureSignal(roundSignal, 5000);
                  try {
                    markup = await exporter(frame, scoped.signal);
                  } catch (error) {
                    if (!roundSignal.aborted) console.warn("share-card Mermaid live capture:", error);
                  } finally {
                    scoped.cleanup();
                  }
                }
                if (!markup && !roundSignal.aborted && typeof renderer === "function" && blk.source) {
                  const scoped = createCaptureSignal(roundSignal, 10000);
                  try {
                    markup = await renderer(blk.source, {
                      palette: diagramVars,
                      width: diagramTargetWidth,
                      narrow: false,
                      signal: scoped.signal,
                    });
                  } catch (error) {
                    if (!roundSignal.aborted) console.warn("share-card Mermaid on-demand capture:", error);
                  } finally {
                    scoped.cleanup();
                  }
                }
                if (!markup && !roundSignal.aborted && !canReuseLive && frame && typeof exporter === "function") {
                  const scoped = createCaptureSignal(roundSignal, 5000);
                  try {
                    markup = await exporter(frame, scoped.signal);
                  } catch (error) {
                    if (!roundSignal.aborted) console.warn("share-card Mermaid fallback capture:", error);
                  } finally {
                    scoped.cleanup();
                  }
                }
                if (!markup || roundSignal.aborted || seq !== state.mediaCaptureSeq) return;
                const prepared = prepareMermaidSvgDataUrl(markup, san);
                if (!prepared?.src) return;
                const cap = await loadSafeImage(prepared.src, { width: prepared.logicalW, height: prepared.logicalH }, roundSignal);
                if (cap && !roundSignal.aborted && seq === state.mediaCaptureSeq) state.mediaCache.set(cacheKey, cap);
              })());
            }
            return;
          }
          let src = "";
          if (blk.mediaKind === "svg") {
            const inline = !blk.nested && blk.mediaIndex >= 0 ? svgCards[blk.mediaIndex]?.querySelector(".rich-canvas > svg") : null;
            const svg = inline || globalThis.duomuRichText?.safeSVG(blk.source);
            if (svg && typeof globalThis.duomuRichViewer?.staticSVG === "function") {
              const context = inline || msgEl || document.body;
              try {
                const appearance = { palette: diagramVars, color: pal.fg, font: pal.sans, dark: pal.isDark };
                src = svgSourceToDataUrl(globalThis.duomuRichViewer.staticSVG(svg, context, appearance), san);
              } catch (error) {
                console.warn("share-card SVG capture:", error);
              }
            }
          }
          if (src) {
            tasks.push(loadSafeImage(src, null, roundSignal).then((cap) => {
              if (cap && !roundSignal.aborted && seq === state.mediaCaptureSeq) state.mediaCache.set(cacheKey, cap);
            }));
          }
        } else if (!san && blk.type === "image" && blk.paths?.[0]) {
          const p = blk.paths[0];
          const cacheKey = mediaCacheKey(`img:${p}`, false);
          if (seen.has(cacheKey) || state.mediaCache.has(cacheKey)) return;
          seen.add(cacheKey);
          const url = typeof bridge.getThumbUrl === "function" ? bridge.getThumbUrl(p) : "";
          if (url) {
            tasks.push(loadSafeImage(url, null, roundSignal).then((cap) => {
              if (cap && !roundSignal.aborted && seq === state.mediaCaptureSeq) state.mediaCache.set(cacheKey, cap);
            }));
          }
        }
      });
    }

    const modal = getModal();
    setMediaPending(modal, tasks.length > 0);
    if (!tasks.length) {
      if (state.mediaCaptureAbort === roundController) state.mediaCaptureAbort = null;
      return;
    }
    try {
      await Promise.all(tasks);
    } finally {
      if (state.mediaCaptureAbort === roundController) state.mediaCaptureAbort = null;
      if (seq === state.mediaCaptureSeq) setMediaPending(modal, false);
    }
    if (roundSignal.aborted || seq !== state.mediaCaptureSeq) return;
    if (modal?.open) renderPreview({ skipMediaCapture: true });
  }

  function syncExportActions(modal) {
    const disabled = Boolean(state.mediaPending || state.exportOverLimit);
    for (const id of ["#sc-copy-btn", "#sc-download-btn"]) {
      const button = $(id, modal);
      if (button) button.disabled = disabled;
    }
  }

  function setMediaPending(modal, pending) {
    state.mediaPending = Boolean(pending);
    syncExportActions(modal);
  }

  function renderCurrentPng() {
    if (!state.bundle) return null;
    const model = buildRenderModel(state.bundle, state);
    const pal = resolvePalette(getActiveAppearance(), state);
    const measured = measureShareCanvas(model, pal, { mediaMap: state.mediaCache });
    if (measured.overLimit) {
      return { model, pal, measured, overLimit: true, rendered: null, blobPromise: null };
    }
    const rendered = renderShareCanvas(model, pal, { mediaMap: state.mediaCache, measured });
    const blobPromise = canvasToPngBlob(rendered.canvas);
    return { model, pal, measured, overLimit: false, rendered, blobPromise };
  }

  function renderMultiChecklist(modal) {
    const box = $("#sc-multi-box", modal);
    const list = $("#sc-multi-list", modal);
    const hint = $("#sc-multi-hint", modal);
    if (!box || !list || !state.bundle) return;
    const show = state.contextMode === "multi";
    box.hidden = !show;
    if (!show) return;
    if (hint) hint.textContent = tx("shareCard.multiHint", "勾选要收入分享图的相邻消息（最多 {max} 条）", { max: MAX_MULTI_SELECT });
    const restore = globalThis.duomuViewState?.captureViewState(list, { focusAttrs: ["data-sc-pick"] });
    list.innerHTML = state.bundle.candidates.map((e) => {
      const id = entryIdOf(e);
      const checked = state.multiSelectedIds.has(id);
      const isUser = e.role === "user";
      const roleLbl = isUser ? tx("shareCard.userSelf", "我") : state.bundle.assistantName;
      return `<label class="sc-multi-item${checked ? " is-selected" : ""}${isUser ? " is-user" : ""}">
        <input type="checkbox" data-sc-pick="${esc(id)}"${checked ? " checked" : ""}>
        <span class="sc-multi-role">${esc(roleLbl)}</span>
        <span class="sc-multi-snip">${esc(snippetOf(e, state.sanitize))}</span>
      </label>`;
    }).join("");
    restore?.();
  }

  function syncModalTexts(modal) {
    if (!modal) return;
    for (const button of $$("[data-sc-appearance]", modal)) {
      const active = state[button.dataset.scAppearance] === button.value;
      button.classList.toggle("is-active", active);
      button.setAttribute("aria-pressed", String(active));
    }
    const pageControls = $("#sc-page-options", modal);
    const frameControls = $("#sc-frame-options", modal);
    if (pageControls) pageControls.hidden = state.layout !== "page";
    if (frameControls) frameControls.hidden = state.layout !== "frame";

    const isBlock = state.scopeMode === "block" && state.block;
    const titleKey = !isBlock ? "shareCard.modalTitle"
      : state.block.kind === "mermaid" ? "shareCard.diagramModalTitle"
      : state.block.kind === "table" ? "shareCard.tableModalTitle" : "shareCard.codeModalTitle";
    const title = $("#sc-modal-title", modal);
    if (title) title.textContent = tx(titleKey, "生成回复分享图");
    const contextSeg = $("#sc-context-seg", modal);
    if (contextSeg) contextSeg.hidden = !!isBlock;
    const blockScope = $("#sc-block-scope", modal);
    if (blockScope) blockScope.hidden = !isBlock;
    const hideUserRow = $("#sc-hide-user-row", modal);
    if (hideUserRow) hideUserRow.hidden = !!isBlock;
    if (isBlock) {
      const kind = $("#sc-block-kind", modal);
      const blockTitle = $("#sc-block-title", modal);
      if (kind) kind.textContent = blockKindLabel(state.block.kind);
      if (blockTitle) blockTitle.textContent = state.block.title || state.bundle?.topic || "";
    }

    for (const btn of $$("[data-sc-ctx]", modal)) {
      const active = btn.dataset.scCtx === state.contextMode;
      btn.classList.toggle("is-active", active);
      btn.setAttribute("aria-pressed", String(active));
      if (btn.dataset.scCtx === "with-q") {
        btn.disabled = !state.bundle || state.bundle.withQIds.length < 2;
      } else if (btn.dataset.scCtx === "multi") {
        btn.disabled = !state.bundle || state.bundle.candidates.length < 2;
      }
    }

    const widthVal = $("#sc-width-val", modal);
    if (widthVal) widthVal.textContent = `${state.cardWidth} px`;
    const widthSlider = $("#sc-width-slider", modal);
    if (widthSlider) widthSlider.value = String(state.cardWidth);
    for (const btn of $$("[data-card-width]", modal)) {
      const active = Number(btn.dataset.cardWidth) === state.cardWidth;
      btn.classList.toggle("is-active", active);
      btn.setAttribute("aria-pressed", String(active));
    }

    for (const btn of $$("[data-sc-mode]", modal)) {
      const active = btn.dataset.scMode === state.editMode;
      btn.classList.toggle("is-active", active);
      btn.setAttribute("aria-selected", String(active));
    }
    const trimN = state.deletedIds.size;
    const trimCounter = $("#sc-trim-counter", modal);
    if (trimCounter) {
      trimCounter.parentElement.hidden = trimN === 0;
      trimCounter.textContent = tx("shareCard.trimCount", "已移除 {n} 处", { n: trimN });
    }
    const trimReset = $("#sc-trim-reset", modal);
    if (trimReset) trimReset.disabled = trimN === 0;
    const stageTrimReset = $("#sc-stage-trim-reset", modal);
    if (stageTrimReset) {
      stageTrimReset.hidden = trimN === 0 || state.editMode !== "trim";
      stageTrimReset.textContent = `${tx("shareCard.trimReset", "还原全部")} (${trimN})`;
    }

    const n = state.redactedIds.size;
    const counter = $("#sc-redact-counter", modal);
    if (counter) {
      counter.parentElement.hidden = n === 0;
      counter.textContent = tx("shareCard.redactCount", "已局部打码 {n} 处", { n });
    }
    const resetBtn = $("#sc-redact-reset", modal);
    if (resetBtn) resetBtn.disabled = n === 0;
    const stageRedactReset = $("#sc-stage-redact-reset", modal);
    if (stageRedactReset) {
      stageRedactReset.hidden = n === 0 || state.editMode !== "redact";
      stageRedactReset.textContent = `${tx("shareCard.redactReset", "重置")} (${n})`;
    }

    const notice = $("#sc-png-notice", modal);
    if (notice) {
      const txt = resolvePngNotice(state.pngNoticeKind, state.pngNotice);
      state.pngNotice = txt;
      notice.textContent = txt;
      notice.hidden = !txt;
    }

    const copyBtn = $("#sc-copy-btn", modal);
    const copyLbl = $("#sc-copy-btn-label", modal);
    if (copyLbl && !copyBtn?.classList.contains("is-copied")) {
      copyLbl.textContent = tx("shareCard.copyBtn", "复制图片");
    }
  }

  function updateExportMeta(rendered) {
    state.lastCanvasMeta = {
      width: rendered.width,
      height: rendered.height,
      scale: rendered.scale,
      overLimit: Boolean(rendered.overLimit),
    };
    const meta = $("#sc-png-meta", getModal());
    if (meta) {
      meta.textContent = rendered.overLimit
        ? tx("shareCard.pngMetaOverLimit", "{w} × {h} px · 超出 PNG 导出上限", {
          w: rendered.width,
          h: rendered.height,
        })
        : tx("shareCard.pngMeta", "{w} × {h} px · {scale}× PNG · 仅本地绘制", {
          w: rendered.width,
          h: rendered.height,
          scale: rendered.scale,
        });
    }
  }

  function syncLiveCardScale() {
    const modal = getModal();
    const viewport = $("#sc-card-viewport", modal);
    const scaler = $("#sc-card-scaler", modal);
    const card = $("#sc-live-card", modal);
    if (!viewport || !scaler || !card || viewport.hidden || card.hidden) return;
    card.style.setProperty("--sc-card-w", `${state.cardWidth}px`);
    scaler.style.width = `${state.cardWidth}px`;
    scaler.style.transform = "none";
    const style = typeof getComputedStyle === "function" ? getComputedStyle(viewport) : null;
    const padX = (parseFloat(style?.paddingLeft) || 0) + (parseFloat(style?.paddingRight) || 0);
    const available = Math.max(1, viewport.clientWidth - padX - 2);
    const scale = Math.min(1, available / state.cardWidth);
    const naturalH = Math.ceil(card.getBoundingClientRect().height);
    scaler.style.transform = scale < 1 ? `scale(${scale})` : "none";
    viewport.style.height = scale < 1 ? `${Math.ceil(naturalH * scale)}px` : "auto";
  }

  function refreshPngPreview(outOpt = null) {
    const modal = getModal();
    if (!modal || !state.bundle) return null;
    const out = outOpt || renderCurrentPng();
    if (!out) return null;
    const { rendered, blobPromise } = out;
    const seq = ++state.pngRenderSeq;
    updateExportMeta(rendered);

    const img = $("#sc-png-img", modal);
    if (img) {
      img.hidden = false;
      img.alt = tx("shareCard.pngAlt", "Duomu 对话分享图预览");
    }

    blobPromise.then((blob) => {
      if (!blob || seq !== state.pngRenderSeq || !modal.open) return;
      let url = "";
      if (typeof URL !== "undefined" && typeof URL.createObjectURL === "function") {
        url = URL.createObjectURL(blob);
      } else if (typeof rendered.canvas?.toDataURL === "function") {
        try { url = rendered.canvas.toDataURL("image/png"); } catch {}
      }
      const prevUrl = state.lastUrl;
      state.lastUrl = url && url.startsWith("blob:") ? url : "";
      if (img && url) img.src = url;
      if (prevUrl && prevUrl !== url && typeof URL !== "undefined" && typeof URL.revokeObjectURL === "function") {
        setTimeout(() => URL.revokeObjectURL(prevUrl), 1500);
      }
    }).catch((err) => {
      console.warn("share-card preview render:", err);
    });
    return out;
  }

  function renderPreview(opts = {}) {
    const modal = getModal();
    if (!modal || !state.bundle) return;
    const exportModel = buildRenderModel(state.bundle, state);
    const pal = resolvePalette(getActiveAppearance(), state);

    const measured = measureShareCanvas(exportModel, pal, { mediaMap: state.mediaCache });
    state.exportOverLimit = measured.overLimit;
    if (measured.overLimit) {
      state.pngNoticeKind = "too-large";
      state.pngNoticeVars = { w: measured.width, h: measured.height };
      state.pngNotice = resolvePngNotice("too-large", "", state.pngNoticeVars);
    } else if (state.pngNoticeKind === "too-large") {
      state.pngNoticeKind = "";
      state.pngNoticeVars = null;
      state.pngNotice = "";
    }

    renderMultiChecklist(modal);
    syncModalTexts(modal);
    syncExportActions(modal);

    const pngView = $("#sc-png-view", modal);
    const viewport = $("#sc-card-viewport", modal);
    const liveCard = $("#sc-live-card", modal);
    const stage = $(".sc-stage", modal);
    if (stage) stage.dataset.layout = state.layout;
    if (pngView) pngView.style.maxWidth = `${state.cardWidth + pal.stagePad * 2}px`;
    const preview = state.editMode === "preview";
    if (pngView) pngView.hidden = !preview;
    if (viewport) viewport.hidden = preview;
    if (liveCard) {
      liveCard.hidden = preview;
      if (!preview) {
        const domModel = state.editMode === "trim"
          ? buildRenderModel(state.bundle, { ...state, includeDeleted: true })
          : exportModel;
        const restore = globalThis.duomuViewState?.captureViewState(liveCard, { focusAttrs: ["data-rid", "data-restore-id"] });
        liveCard.dataset.mode = state.editMode;
        liveCard.dataset.layout = state.layout;
        liveCard.style.setProperty("--sc-card-w", `${state.cardWidth}px`);
        const colors = {
          "--bg": pal.bg, "--bg-2": pal.bg2, "--bg-3": pal.bg3, "--fg": pal.fg,
          "--fg-2": pal.fg2, "--fg-3": pal.fg3, "--line": pal.line, "--line-2": pal.line2,
          "--t-secondary": pal.fg2, "--t-meta": pal.fg3, "--t-desc": pal.fg3,
          "--accent": pal.accent, "--on-accent": pal.onAccent,
          "--user-bg": pal.userBg, "--user-fg": pal.userFg,
          "--ok": pal.ok, "--info": pal.info, "--attn": pal.attn, "--danger": pal.danger,
          "--marker": pal.marker, "--pin": pal.pin,
          "--code-bg": pal.codeBg, "--code-fg": pal.codeFg, "--code-ln": pal.codeLn,
          "--sc-redact-bg": pal.redactBg, "--sc-redact-fg": pal.redactFg, "--sc-redact-stripe": pal.redactStripe,
          "--sans": pal.sans, "--round": pal.round, "--sc-stamp": pal.stamp || pal.accent,
        };
        for (const [cls, color] of Object.entries(pal.syntax)) colors["--hl-" + cls] = color;
        for (const [name, value] of Object.entries(colors)) liveCard.style.setProperty(name, value);
        liveCard.innerHTML = buildDomCardHtml(domModel, pal, state.mediaCache);
        restore?.();
      }
    }

    if (preview) {
      if (measured.overLimit) {
        state.pngRenderSeq++;
        if (state.lastUrl && typeof URL !== "undefined" && typeof URL.revokeObjectURL === "function") {
          URL.revokeObjectURL(state.lastUrl);
          state.lastUrl = "";
        }
        const img = $("#sc-png-img", modal);
        if (img) {
          img.hidden = true;
          img.removeAttribute("src");
        }
        updateExportMeta({
          width: measured.width,
          height: measured.height,
          scale: measured.scale,
          overLimit: true,
        });
      } else {
        const exportRendered = renderShareCanvas(exportModel, pal, { mediaMap: state.mediaCache, measured });
        const blobPromise = canvasToPngBlob(exportRendered.canvas);
        refreshPngPreview({ model: exportModel, pal, rendered: exportRendered, blobPromise });
      }
    } else {
      updateExportMeta({
        width: measured.width,
        height: measured.height,
        scale: measured.scale,
        overLimit: measured.overLimit,
      });
      raf(syncLiveCardScale);
    }

    if (!opts.skipMediaCapture) {
      void captureMediaForModel(exportModel, pal);
    }
  }

  function handleOverLimitExport(modal, measured) {
    setEditMode("preview");
    state.exportOverLimit = true;
    state.pngNoticeKind = "too-large";
    state.pngNoticeVars = { w: measured.width, h: measured.height };
    state.pngNotice = resolvePngNotice("too-large", "", state.pngNoticeVars);
    syncModalTexts(modal);
    syncExportActions(modal);
    notify(state.pngNotice, "attn");
  }

  function copyShareImage() {
    const modal = getModal();
    if (!modal || !state.bundle) return Promise.resolve(false);

    const out = renderCurrentPng();
    if (!out) return Promise.resolve(false);
    if (out.overLimit) {
      handleOverLimitExport(modal, out.measured);
      return Promise.resolve(false);
    }
    const { blobPromise } = out;

    const secure = typeof window === "undefined" ? true : window.isSecureContext !== false;
    const canClipboard = secure
      && typeof navigator !== "undefined"
      && navigator.clipboard
      && typeof navigator.clipboard.write === "function"
      && typeof ClipboardItem === "function";

    if (!canClipboard) {
      setEditMode("preview");
      state.pngNoticeKind = secure ? "copy-fail" : "http";
      state.pngNotice = resolvePngNotice(state.pngNoticeKind, "");
      renderPreview({ skipMediaCapture: true });
      notify(state.pngNotice, "attn");
      return Promise.resolve(false);
    }

    try {
      // Synchronous ClipboardItem invocation keeps Safari/WebKit user gesture valid
      const item = new ClipboardItem({ "image/png": blobPromise });
      return navigator.clipboard.write([item]).then(() => {
        state.pngNoticeKind = "";
        state.pngNotice = "";
        showCopyFeedback(modal);
        syncModalTexts(modal);
        notify(tx("shareCard.copiedToast", "已复制 2× 高清分享图到剪贴板"));
        return true;
      }).catch(() => {
        setEditMode("preview");
        state.pngNoticeKind = "copy-fail";
        state.pngNotice = resolvePngNotice("copy-fail", "");
        renderPreview({ skipMediaCapture: true });
        notify(state.pngNotice, "attn");
        return false;
      });
    } catch {
      setEditMode("preview");
      state.pngNoticeKind = "copy-fail";
      state.pngNotice = resolvePngNotice("copy-fail", "");
      renderPreview({ skipMediaCapture: true });
      notify(state.pngNotice, "attn");
      return Promise.resolve(false);
    }
  }

  async function downloadShareImage() {
    const modal = getModal();
    if (!modal || !state.bundle) return false;
    const out = renderCurrentPng();
    if (!out) return false;
    if (out.overLimit) {
      handleOverLimitExport(modal, out.measured);
      return false;
    }

    if (isIOSStandalone()) {
      setEditMode("preview");
      state.pngNoticeKind = "ios-save";
      state.pngNotice = resolvePngNotice("ios-save", "");
      renderPreview({ skipMediaCapture: true });
      notify(state.pngNotice);
      return true;
    }

    try {
      const blob = await out.blobPromise;
      const url = URL.createObjectURL(blob);
      const a = document.createElement("a");
      a.href = url;
      a.download = buildFilename(out.pal);
      a.rel = "noopener";
      document.body.appendChild(a);
      a.click();
      a.remove();
      setTimeout(() => URL.revokeObjectURL(url), 4000);
      notify(tx("shareCard.downloadedToast", "已保存 2× 高清 PNG 到本地"));
      return true;
    } catch (err) {
      console.warn("share-card download:", err);
      notify(tx("shareCard.downloadFailToast", "保存失败，请重试"), "attn");
      return false;
    }
  }

  function cleanupModal(modal) {
    clearCopyFeedback(modal);
    if (state.widthFrame) {
      caf(state.widthFrame);
      state.widthFrame = 0;
    }
    abortMediaCapture();
    state.pngRenderSeq++;
    state.mediaCaptureSeq++;
    state.mediaPending = false;
    state.exportOverLimit = false;
    syncExportActions(modal);
    globalThis.duomuRichText?.disposeDiagramRenderer?.();
    if (state.lastUrl && typeof URL !== "undefined" && typeof URL.revokeObjectURL === "function") {
      URL.revokeObjectURL(state.lastUrl);
      state.lastUrl = "";
    }
  }

  function closeModal() {
    const modal = getModal();
    if (modal?.open) modal.close();
    cleanupModal(modal);
  }

  function toggleRedactBlock(rid) {
    if (!rid) return;
    if (state.redactedIds.has(rid)) state.redactedIds.delete(rid);
    else state.redactedIds.add(rid);
    renderPreview({ skipMediaCapture: true });
  }

  function toggleTrimBlock(rid) {
    if (!rid) return;
    if (state.deletedIds.has(rid)) {
      state.deletedIds.delete(rid);
      renderPreview();
      return;
    }
    if (rid !== "eyebrow" && visibleContentCount(state.bundle, state) <= 1) {
      notify(tx("shareCard.minOneToast", "至少保留 1 个内容块"), "attn");
      return;
    }
    state.deletedIds.add(rid);
    renderPreview({ skipMediaCapture: true });
  }

  function resetTrim() {
    if (!state.deletedIds.size) return;
    state.deletedIds.clear();
    renderPreview();
    notify(tx("shareCard.trimResetToast", "已还原全部删减段落"));
  }

  function wireModalEvents(modal) {
    if (!modal || state.wired) return;
    state.wired = true;

    const setWidth = (value, immediate) => {
      state.cardWidth = normalizeCardWidth(value);
      if (state.widthFrame) { caf(state.widthFrame); state.widthFrame = 0; }
      syncModalTexts(modal);
      if (immediate) renderPreview({ skipMediaCapture: true });
      else state.widthFrame = raf(() => {
        state.widthFrame = 0;
        renderPreview({ skipMediaCapture: true });
      });
    };

    $("#sc-modal-close", modal)?.addEventListener("click", closeModal);
    modal.addEventListener("close", () => {
      if (!modal.open) cleanupModal(modal);
    });

    modal.addEventListener("click", (ev) => {
      const appearance = ev.target?.closest?.("[data-sc-appearance]");
      if (appearance) {
        const key = appearance.dataset.scAppearance;
        if (state[key] === appearance.value) return;
        state[key] = appearance.value;
        state.mediaCache.clear();
        renderPreview();
        return;
      }
      const modeBtn = ev.target?.closest?.("[data-sc-mode]");
      if (modeBtn) {
        setEditMode(modeBtn.dataset.scMode);
        renderPreview({ skipMediaCapture: true });
        return;
      }
      const widthBtn = ev.target?.closest?.("[data-card-width]");
      if (widthBtn) {
        setWidth(Number(widthBtn.dataset.cardWidth), true);
        return;
      }
      if (ev.target?.closest?.("#sc-to-full-reply")) {
        state.scopeMode = "reply";
        state.block = null;
        state.cardWidth = CARD_W;
        renderPreview();
        return;
      }
      const restore = ev.target?.closest?.("#sc-live-card [data-restore-id]");
      if (restore) {
        ev.preventDefault();
        toggleTrimBlock(restore.dataset.restoreId);
        return;
      }
      const editEl = ev.target?.closest?.("#sc-live-card [data-rid]");
      if (editEl) {
        ev.preventDefault();
        if (state.editMode === "trim") toggleTrimBlock(editEl.dataset.rid);
        else if (state.editMode === "redact") toggleRedactBlock(editEl.dataset.rid);
        return;
      }
      const ctxBtn = ev.target?.closest?.("[data-sc-ctx]");
      if (ctxBtn) {
        if (ctxBtn.disabled) return;
        state.contextMode = ctxBtn.dataset.scCtx || "with-q";
        renderPreview();
      }
    });

    modal.addEventListener("keydown", (ev) => {
      if (ev.key !== "Enter" && ev.key !== " ") return;
      const restore = ev.target?.closest?.("#sc-live-card [data-restore-id]");
      if (restore) {
        ev.preventDefault();
        toggleTrimBlock(restore.dataset.restoreId);
        return;
      }
      const editEl = ev.target?.closest?.("#sc-live-card [data-rid]");
      if (!editEl) return;
      ev.preventDefault();
      if (state.editMode === "trim") toggleTrimBlock(editEl.dataset.rid);
      else if (state.editMode === "redact") toggleRedactBlock(editEl.dataset.rid);
    });

    modal.addEventListener("change", (ev) => {
      const pick = ev.target?.closest?.("[data-sc-pick]");
      if (pick) {
        const id = pick.dataset.scPick;
        if (pick.checked) {
          if (state.multiSelectedIds.size >= MAX_MULTI_SELECT) { pick.checked = false; return; }
          state.multiSelectedIds.add(id);
        } else {
          if (state.multiSelectedIds.size <= 1) { pick.checked = true; return; }
          state.multiSelectedIds.delete(id);
        }
        renderPreview();
        return;
      }
      const id = ev.target?.id || "";
      if (id === "sc-opt-eyebrow") { state.showEyebrow = !!ev.target.checked; renderPreview({ skipMediaCapture: true }); }
      else if (id === "sc-opt-hide-user") { state.hideUser = !!ev.target.checked; renderPreview({ skipMediaCapture: true }); }
      else if (id === "sc-opt-sanitize") {
        state.sanitize = !!ev.target.checked;
        if (state.sanitize) {
          for (const k of Array.from(state.mediaCache.keys())) {
            if (k.endsWith(":san=0") || !k.includes(":san=")) state.mediaCache.delete(k);
          }
        }
        renderPreview();
      }
      else if (id === "sc-opt-stamp") { state.showStamp = !!ev.target.checked; renderPreview({ skipMediaCapture: true }); }
    });

    for (const id of ["#sc-trim-reset", "#sc-stage-trim-reset"]) {
      $(id, modal)?.addEventListener("click", resetTrim);
    }

    const resetRedact = () => {
      if (!state.redactedIds.size) return;
      state.redactedIds.clear();
      renderPreview({ skipMediaCapture: true });
      notify(tx("shareCard.redactResetToast", "已恢复全部手动打码区块"));
    };
    for (const id of ["#sc-redact-reset", "#sc-stage-redact-reset"]) {
      $(id, modal)?.addEventListener("click", resetRedact);
    }

    $("#sc-width-slider", modal)?.addEventListener("input", (ev) => setWidth(Number(ev.target.value), false));
    $("#sc-copy-btn", modal)?.addEventListener("click", () => { void copyShareImage(); });
    $("#sc-download-btn", modal)?.addEventListener("click", () => { void downloadShareImage(); });

    const liveCard = $("#sc-live-card", modal);
    if (liveCard && typeof ResizeObserver === "function" && !state.liveCardObserver) {
      state.liveCardObserver = new ResizeObserver(() => {
        if (modal.open && state.editMode !== "preview") syncLiveCardScale();
      });
      state.liveCardObserver.observe(liveCard);
    }

    if (typeof window !== "undefined" && typeof window.addEventListener === "function") {
      window.addEventListener("resize", () => {
        if (modal.open && state.editMode !== "preview") raf(syncLiveCardScale);
      });
      window.addEventListener("collie:theme", () => {
        if (!modal.open) return;
        abortMediaCapture();
        state.mediaCaptureSeq++;
        state.mediaCache.clear();
        raf(() => {
          if (modal.open) renderPreview();
        });
      });
    }
    globalThis.DuomuI18n?.onChange?.(() => {
      if (modal.open) renderPreview({ skipMediaCapture: true });
    });
  }

  function openShareCard(entryId, msgEl = null, options = {}) {
    if (!entryId || typeof bridge.getContext !== "function") return false;
    const rawCtx = bridge.getContext(entryId, msgEl);
    const bundle = resolveContextBundle(rawCtx);
    if (!bundle) return false;
    const selected = options.block ? findSingleBlock(bundle, options.block) : null;
    if (options.block && !selected) return false;

    const modal = getModal();
    if (!modal) return false;
    wireModalEvents(modal);

    state.bundle = bundle;
    state.contextMode = bundle.withQIds.length >= 2 ? "with-q" : "reply-only";
    state.multiSelectedIds = new Set(bundle.defaultMultiIds);
    state.redactedIds = new Set();
    state.deletedIds = new Set();
    state.scopeMode = options.block ? "block" : "reply";
    state.block = options.block ? {
      ...options.block,
      title: options.block.title || selected.title || selected.lang || "",
    } : null;
    state.cardWidth = options.block ? defaultBlockWidth(selected, options.block) : CARD_W;
    if (state.widthFrame) { caf(state.widthFrame); state.widthFrame = 0; }
    state.mediaCache.clear();
    abortMediaCapture();
    state.exportOverLimit = false;
    setEditMode("preview");
    state.pngNotice = "";
    state.pngNoticeKind = "";
    state.pngNoticeVars = null;
    clearCopyFeedback(modal);

    const setChk = (sel, val) => { const el = $(sel, modal); if (el) el.checked = !!val; };
    setChk("#sc-opt-eyebrow", state.showEyebrow);
    setChk("#sc-opt-hide-user", state.hideUser);
    setChk("#sc-opt-sanitize", state.sanitize);
    setChk("#sc-opt-stamp", state.showStamp);

    if (!modal.open && typeof modal.showModal === "function") modal.showModal();
    renderPreview();
    return true;
  }

  function init(opts = {}) {
    if (typeof opts.getContext === "function") bridge.getContext = opts.getContext;
    if (typeof opts.getThumbUrl === "function") bridge.getThumbUrl = opts.getThumbUrl;
    if (typeof opts.toast === "function") bridge.toast = opts.toast;
    const modal = getModal();
    if (modal) wireModalEvents(modal);
  }

  const api = {
    init,
    open: openShareCard,
    close: closeModal,
    copyImage: copyShareImage,
    downloadImage: downloadShareImage,
    _test: {
      CARD_W,
      STAGE_PAD,
      MAX_MULTI_SELECT,
      MAX_CODE_LINES,
      MAX_BLOCK_CODE_LINES,
      MIN_CARD_WIDTH,
      MAX_CARD_WIDTH,
      MAX_CANVAS_AREA,
      MAX_CANVAS_SIDE,
      MIN_TABLE_COL_W,
      SKIN_PRESETS,
      SENSITIVE_PATTERNS,
      getActiveAppearance,
      resolvePalette,
      splitSensitiveSegments,
      sanitizePlainText,
      isSensitiveInlineCode,
      tokenizeInline,
      parseKpiBlock,
      parseTimelineBlock,
      parseMessageBlocks,
      resolveContextBundle,
      normalizeCardWidth,
      selectBlockFromParsed,
      findSingleBlock,
      defaultBlockWidth,
      filterDeletedBlocks,
      editableLeafRids,
      visibleContentCount,
      buildRenderModel,
      buildDomCardHtml,
      layoutCardCanvas,
      renderShareCanvas,
      pickSafeScale,
      checkCanvasBudget,
      measureShareCanvas,
      canvasToPngBlob,
      buildFilename,
      isSafeSvgMarkup,
      sanitizeSvgMarkup,
      svgSourceToDataUrl,
      isSensitiveKeyLabel,
      shouldMaskTableCell,
      captureMediaForModel,
      toggleRedactBlock,
      toggleTrimBlock,
      resetTrim,
      setEditMode,
      state,
    },
  };

  if (typeof window !== "undefined") window.duomuShareCard = api;
  globalThis.duomuShareCard = api;
})();
