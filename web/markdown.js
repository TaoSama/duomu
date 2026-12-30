// Render Markdown used in chat, memory, and file previews.
(() => {
  "use strict";

  const tx = (k, zh, v) => globalThis.DuomuI18n
    ? globalThis.DuomuI18n.t(k, v, zh)
    : v ? String(zh).replace(/\{(\w+)\}/g, (_, m) => v[m] ?? "") : zh;
  const esc = (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
  const unesc = (s) => s.replace(/&(amp|lt|gt|quot|#39);/g, (m) => ({ "&amp;": "&", "&lt;": "<", "&gt;": ">", "&quot;": '"', "&#39;": "'" }[m]));
  const TABLE_NUMBER = /^[+−-]?(?:\d+|\d{1,3}(?:,\d{3})+)(?:\.\d+)?[%％]?$/;
  const tableCells = (row) => row.trim().replace(/^\|/, "").replace(/\|$/, "").split(/(?<!\\)\|/).map((c) => c.trim().replace(/\\\|/g, "|"));
  const isTableNumber = (value) => TABLE_NUMBER.test(value);
  const QUOTE_LINE = /^ {0,3}&gt;[ \t]?(.*)$/;

  const reminderChannels = new Set(["github", "larkx", "lark-bot"]);
  function inboxLink(href, { extension = false } = {}) {
    const m = /^(#\/inbox\/([a-z][a-z0-9-]{0,31})\/((?:[\w.~-]|%[0-9a-fA-F]{2})+)(?:\/([\w-]{1,128}))?)(?:\?draft=(e[0-9]+))?$/.exec(href);
    if (!m || (m[4] && m[2] !== "larkx")) return null;
    if ((!extension || m[5]) && !reminderChannels.has(m[2])) return null;
    try {
      const id = decodeURIComponent(m[3]);
      return id.trim() && !/[\x00-\x1f\x7f-\x9f]/.test(id) ? { href: m[1], channel: m[2], id, topic: m[4] || "", draft: m[5] } : null;
    } catch (err) {
      if (err instanceof URIError) return null;
      throw err;
    }
  }

  // A bare link: ASCII URL characters up to whitespace, tags or non-ASCII text
  // and punctuation, shown whole with its scheme so http and https stay
  // distinguishable ([name](url) is better still: the name shows).
  const URL_RE = /(?<![A-Za-z0-9_\/])https?:\/\/[^\x00-\x20<>\x7f-\uffff]+/g;
  const urlLabel = (u) => u.replace(/\/$/, "");
  function replaceBareURLs(text, render) {
    return text.replace(URL_RE, (m) => {
      const raw = unesc(m);
      const cut = raw.search(/[<>"`]/);
      let u = cut < 0 ? raw : raw.slice(0, cut);
      const rest = cut < 0 ? "" : raw.slice(cut);
      let tail = "";
      const count = (x, ch) => x.split(ch).length - 1;
      while (u.length) {
        if (/[.,;:!?']$/.test(u) ||
            (u.endsWith(")") && count(u, "(") < count(u, ")")) ||
            (u.endsWith("]") && count(u, "[") < count(u, "]"))) {
          tail = u.slice(-1) + tail;
          u = u.slice(0, -1);
        } else break;
      }
      if (!/^https?:\/\/[^\/.\s]/.test(u)) return m;
      return render(u) + esc(tail + rest);
    });
  }
  function replaceBareLinks(text, keep, verbatim = false, reference) {
    return replaceBareURLs(text, (url) => {
      const eu = esc(url);
      return keep(reference?.(url) || `<a class="url" href="${eu}" target="_blank" rel="noopener noreferrer" title="${eu}">${esc(verbatim ? url : urlLabel(url))}</a>`);
    });
  }

  function relativeFileTarget(raw) {
    if (!raw || /^(?:[\/#?]|~\/|[\w+.-]+:)/.test(raw)) return "";
    try {
      const path = decodeURIComponent(raw);
      return !/^(?:\/|~\/)/.test(path) && !/[\\\x00-\x1f]/.test(path) ? path : "";
    } catch {
      return "";
    }
  }

  // Parse one img tag as data. The renderer constructs all output attributes.
  const HTML_IMG = /^<img((?:\s+[\w:-]+(?:\s*=\s*(?:"[^"]*"|'[^']*'|[^\s"'=<>\x60]+))?)*)\s*\/?>/i;
  const IMG_ATTR = /\s+([\w:-]+)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'=<>\x60]+)))?/g;
  function imageTagEnd(text, start, tokens) {
    tokens.lastIndex = start;
    let quote = "", token;
    while ((token = tokens.exec(text))) {
      const value = token[0];
      if (value === "&lt;") return -1;
      if (quote) {
        if (value === quote) quote = "";
      } else if (value === "&gt;") {
        return tokens.lastIndex;
      } else {
        quote = value;
      }
    }
    return -1;
  }
  const imageSize = (name, value) => /^[1-9][0-9]{0,5}$/.test(value) ? ` ${name}="${value}"` : "";

  const CACHE_BYTES = 4 * 1024 ** 2;
  const CACHE_ENTRY_OVERHEAD = 128;
  // Fences can contain blank lines. Details and citation rewrites can span
  // them too, so keep those constructs in the mutable suffix for the parser.
  function stablePrefixEnd(text) {
    let end = 0, closeFence = null;
    for (let start = 0, newline; (newline = text.indexOf("\n", start)) >= 0; start = newline + 1) {
      const line = text.slice(start, text[newline - 1] === "\r" ? newline - 1 : newline);
      if (/[\r\u0000\u0001\u2028\u2029]/.test(line)) break;
      if (closeFence) {
        if (closeFence.test(line)) {
          closeFence = null;
          end = newline + 1;
        }
        continue;
      }
      const fence = /^ {0,3}(`{3,}|~{3,})(.*)$/.exec(line);
      if (fence && (fence[1][0] === "~" || !fence[2].includes("`"))) {
        closeFence = new RegExp("^ {0,3}" + fence[1][0] + "{" + fence[1].length + ",}[ \\t]*$");
      } else if (/<(?:details(?: |>)|oai-mem-citation>)/i.test(line)) {
        break;
      } else if (!line.trim()) {
        end = newline + 1;
      }
    }
    return end;
  }

  function createRenderer({ fileLinkAttrs, filePattern = /(?!)/g, imagePattern, thumbnailURL, detectCodeLang, highlightCode, externalContent = false, externalImages = false, hideComments = false }) {
    const cache = new Map();
    let cacheBytes = 0;
    const CODE_CHIP_MAX = 24; // inline code up to this length stays on one line in a table cell
    function get(key) {
      const entry = cache.get(key);
      if (entry) {
        cache.delete(key);
        cache.set(key, entry);
      }
      return entry;
    }
    function put(key, value, length) {
      // Account for both the key and rendered strings at two bytes per code
      // unit, plus a fixed allowance for the entry and its metadata.
      const bytes = (key.length + length) * 2 + CACHE_ENTRY_OVERHEAD;
      cacheBytes -= cache.get(key)?.bytes || 0;
      cache.delete(key);
      if (bytes > CACHE_BYTES) return;
      while (cacheBytes + bytes > CACHE_BYTES) {
        const oldest = cache.keys().next().value;
        cacheBytes -= cache.get(oldest).bytes;
        cache.delete(oldest);
      }
      cache.set(key, { ...value, bytes });
      cacheBytes += bytes;
    }
    function md(src, { session = false, rich = false, copyCode = session, shareBlocks = false, sourceLines = false, relativeFiles = false, fileImage = null, cwd = "", workers = [], stream = "", streamId = "" } = {}) {
      rich = rich && !externalContent ? window.duomuRichContent : null;
      const source = String(src || "");
      const text = shareBlocks ? (window.duomuPromptButtons?.stripAllMarkers?.(source) ?? window.duomuPromptButtons?.stripPlanMarker?.(source) ?? source) : source;
      if ((sourceLines || fileImage) && !session) return mdRender(text, { rich, relativeFiles, sourceLines, fileImage, copyCode, shareBlocks });
      const opts = { session, rich, relativeFiles, copyCode, shareBlocks, cwd, workers };
      const lang = globalThis.DuomuI18n?.getLang?.() || "zh";
      const version = globalThis.DuomuI18n?.dictVersion?.() ?? 0;
      const config = JSON.stringify([lang, version, session, !!rich, copyCode, shareBlocks, relativeFiles, cwd, workers]);
      if (stream) {
        if (hideComments) return mdRender(text, opts);
        const key = "stream:" + stream;
        const prior = get(key);
        const same = prior?.id === streamId && prior.config === config && text.startsWith(prior.text);
        if (same && text === prior.text) return prior.prefix + prior.tail;
        const start = same ? prior.end : 0;
        let prefix = same ? prior.prefix : "";
        const next = text.slice(start);
        const cut = stablePrefixEnd(next);
        if (cut) prefix += mdRender(next.slice(0, cut), opts);
        const tail = mdRender(next.slice(cut), opts);
        put(key, { id: streamId, config, text, end: start + cut, prefix, tail },
          streamId.length + config.length + text.length + prefix.length + tail.length);
        return prefix + tail;
      }
      // JSON escapes newlines in config, leaving this separator unambiguous.
      const key = config + "\n" + text;
      const cached = get(key);
      if (cached) return cached.html;
      const html = mdRender(text, opts);
      put(key, { html }, html.length);
      return html;
    }
    function parseInlineCodePath(raw) {
      if (!raw || raw.includes("://") || raw.includes("//") || /[\s<>"'`*?;$&|()\\]/.test(raw)) return "";
      const base = raw.replace(/(?:#L\d+(?:-L?\d+)?|:\d+(?:[-:]\d+)?)$/i, "");
      if (/^(?:~\/|\/)(?:[\w.\-+@%~\u4e00-\u9fff]+\/)+$/.test(base)) {
        const segments = base.replace(/^~?\/|\/$/g, "").split("/");
        return segments.some((seg) => /^\.+$/.test(seg)) ? "" : base;
      }
      if (!/^(?:~\/(?:[\w.\-+@%~\u4e00-\u9fff]+\/)*|\/(?:[\w.\-+@%~\u4e00-\u9fff]+\/)+)[\w.\-+@%~\u4e00-\u9fff]*[A-Za-z0-9_\u4e00-\u9fff][\w.\-+@%~\u4e00-\u9fff]*\.[A-Za-z][A-Za-z0-9]{0,9}$/.test(base)) {
        return "";
      }
      const segs = (base.startsWith("~/") ? base.slice(2) : base.slice(1)).split("/");
      if (segs.some((seg) => !seg || seg === "." || /^\.{2,}$/.test(seg))) return "";
      return base;
    }
    function isPureHttpUrl(raw) {
      if (!/^https?:\/\/[^\x00-\x20<>"'`]+$/i.test(raw)) return false;
      try {
        const u = new URL(raw);
        if (u.protocol !== "http:" && u.protocol !== "https:") return false;
        const h = u.hostname;
        if (!h || h.startsWith(".") || h.endsWith(".")) return false;
        return h === "localhost" || h.includes(".") || h.startsWith("[") || Boolean(u.port);
      } catch {
        return false;
      }
    }
    // CommonMark ASCII punctuation characters that may be backslash-escaped.
    // inline() runs on HTML-escaped text, so the five escaped entities are
    // matched alongside the remaining 27 literal ASCII punctuation characters.
    const CM_ESC_ENTITY_RE = /^(?:&amp;|&lt;|&gt;|&quot;|&#39;)/;
    const CM_ESC_PUNCT_RE = /^[!#$%()*+,\-.\/:;=?@\[\\\]^_`{|}~]/;
    function mdRender(src, { session, rich, relativeFiles, sourceLines = false, fileImage = null, copyCode, shareBlocks = false, quoteDepth = 0, cwd = "", workers = [], lineOffset = 0 }) {
      const { extractMathBlocks, looksLikeLatexMath, renderMath, findLatexClose, findDoubleDollarClose, findDollarClose, isInlineDollarMath } = window.duomuMarkdownMath;
      const blocks = [];
      const spans = sourceLines ? new Map() : null;
      const attrs = (a, b = a) => sourceLines
        ? ` data-source-line="${a}"${a !== b ? ` data-source-end="${b}"` : ""}` : "";
      const storeCode = (info, code) => {
        const raw = code.replace(/\n$/, "");
        const block = rich?.fence(info, raw, shareBlocks);
        if (block) {
          const entry = sourceLines && /^<(?:dl|ol)\b/i.test(block)
            ? (start) => rich.fence(info, raw, shareBlocks, (k) => attrs(start + 1 + k))
            : block;
          return `\u0000${blocks.push(entry) - 1}\u0000`;
        }
        const lang = detectCodeLang(info, false);
        const codePre = (text, attrs = "") => `<pre${attrs}><code${lang ? ` data-lang="${lang.id}"` : ""}>${lang ? highlightCode(text, lang.id) : esc(text)}</code></pre>`;
        if (copyCode || shareBlocks) {
          const label = lang?.label || info.trim().split(/\s+/, 1)[0] || tx("md.plainText", "纯文本");
          const shareIcon = window.duomuIcons?.svg("image") || "";
          const shareLabel = tx("shareCard.codeModalTitle", "导出代码为图片");
          const shareButton = shareBlocks ? `<button type="button" class="md-code-share" data-share-block="code" data-i18n-title="shareCard.codeModalTitle" data-i18n-aria="shareCard.codeModalTitle" aria-label="${esc(shareLabel)}" title="${esc(shareLabel)}">${shareIcon}<span data-i18n="shareCard.blockExport">${tx("shareCard.blockExport", "出图")}</span></button>` : "";
          const copyButton = copyCode ? `<button type="button" class="md-code-copy" aria-label="${esc(tx("md.copyCodeAria", "复制代码"))}">${window.duomuIcons?.svg("copy") || ""}<span>${tx("common.copy", "复制")}</span></button>` : "";
          const { stats, body } = rich ? rich.codeBlock(raw, lang?.id, codePre) : { stats: "", body: codePre(raw) };
          blocks.push(`<div class="md-code"><div class="md-code-bar"><span class="md-code-lang">${esc(label)}</span>${stats}<span class="md-code-acts" title="">${shareButton}${copyButton}${shareBlocks ? window.duomuPromptButtons?.buttons(window.duomuPromptButtons.codeActions?.() ?? ["code"], "code") || "" : ""}</span></div>${body}</div>`);
        } else blocks.push(codePre(raw));
        return `\u0000${blocks.length - 1}\u0000`;
      };
      let text = src.replace(/\r\n?/g, "\n").replace(/[\u0000\u0001]/g, "");
      text = window.duomuRichContent.extractFences(text, storeCode, spans, blocks, hideComments);
      text = extractMathBlocks(text, blocks, spans);
      text = esc(text);
      if (rich) text = window.duomuMemoryCite?.rewrite(text) ?? text;
      function remoteImage(url, alt, size = "") {
        if (externalImages) {
          if (!/^https?:\/\/[^\s<>"'\\\x00-\x1f]+$/i.test(url)) return "";
          try {
            const parsed = new URL(url);
            if (parsed.username || parsed.password) return "";
          } catch (err) {
            if (err instanceof TypeError) return "";
            throw err;
          }
        }
        const eu = esc(url);
        return `<button type="button" class="md-img-btn" data-img-url="${eu}" data-img-alt="${alt}" aria-label="${alt || esc(tx("reader.viewImagePlain", "查看大图"))}"><img class="md-img" src="${eu}" alt="${alt}"${size} loading="lazy"></button>`;
      }
      function localImage(path, alt, size = "") {
        const machine = fileImage?.machine;
        const scope = machine === undefined ? "" : ` data-img-machine="${esc(machine)}"`;
        const url = thumbnailURL(path, machine);
        return `<button type="button" class="thumb md-thumb" data-img="${esc(path)}"${scope} data-img-alt="${alt}" aria-label="${alt || esc(tx("reader.viewImage", "查看大图 {name}", { name: path.split("/").pop() }))}"><img class="md-img" alt="${alt}"${size}${url ? ` src="${url}"` : ""}></button>`;
      }
      function previewImage(raw, alt, size = "") {
        raw = raw.trim();
        if (!raw || /[\\\x00-\x1f]/.test(raw)) return "";
        if (/^https?:\/\/[^\s<>"']+$/i.test(raw)) return remoteImage(raw, alt, size);
        if (!fileImage || externalContent) return "";
        const target = raw.split(/[?#]/, 1)[0];
        const relative = relativeFileTarget(target);
        const path = relative ? fileImage.resolve(relative) : /^(?:\/(?!\/)|~\/)/.test(target) ? target : "";
        return path && imagePattern.test(path) ? localImage(path, alt, size) : "";
      }
      const inlineBreak = /&lt;br[ \t]*\/?&gt;/iy;
      const references = rich?.references({ cwd, workers, fileLinkAttrs });
      const tagTokens = /&lt;|&gt;|&quot;|&#39;/g;
      const inline = (s) => {
        const stash = [];
        let linkLabels;
        const keep = (h) => `\u0001${stash.push(h) - 1}\u0001`;
        const keepWithLabel = (html, label) => {
          (linkLabels ??= new Map()).set(stash.length, label);
          return keep(html);
        };
        const formatText = (text) => (rich?.highlight(text, keep) ?? text)
          .replace(/\*\*([^*\n]+)\*\*/g, "<strong>$1</strong>")
          .replace(/(?<![A-Za-z0-9*])\*(?![\s*])([^*\n]*?[^\s*])\*(?![A-Za-z0-9*])/g, "<em>$1</em>")
          .replace(/(?<![\p{L}\p{N}_])_(?![\s_])([^_\n]*?[^\s_])_(?![\p{L}\p{N}_])/gu, "<em>$1</em>");
        const linkLabel = (label) => formatText(label).replace(/\u0001(\d+)\u0001/g,
          (token, index) => linkLabels?.get(+index) ?? token);
        let scanned = "";
        for (let i = 0; i < s.length; ) {
          const ch = s[i];
          if ((externalImages || (fileImage && !externalContent)) && ch === "&" && /^&lt;img(?=\s)/i.test(s.slice(i, i + 8))) {
            // Stop at the next opening bracket even if this tag is malformed.
            const end = imageTagEnd(s, i + "&lt;img".length, tagTokens);
            const tag = end >= 0 && HTML_IMG.exec(unesc(s.slice(i, end)));
            if (tag) {
              const attrs = new Map();
              for (const [, name, double, single, plain] of tag[1].matchAll(IMG_ATTR)) {
                const key = name.toLowerCase();
                if (!attrs.has(key)) attrs.set(key, double ?? single ?? plain ?? "");
              }
              const size = imageSize("width", attrs.get("width")) + imageSize("height", attrs.get("height"));
              const alt = esc(unesc(attrs.get("alt") ?? ""));
              const image = previewImage(unesc(attrs.get("src") ?? ""), alt, size);
              if (image) {
                scanned += keepWithLabel(image, alt || tx("msg.imageFallback", "图片"));
                i = end;
                continue;
              }
            }
          }
          if (rich && ch === "&") {
            inlineBreak.lastIndex = i;
            if (inlineBreak.test(s)) {
              scanned += keep("<br>");
              i = inlineBreak.lastIndex;
              continue;
            }
          }
          if (ch === "`") {
            let ticks = 1;
            while (s[i + ticks] === "`") ticks++;
            let close = -1;
            for (let j = i + ticks; j < s.length; j++) {
              if (s[j] !== "`") continue;
              let n = 1;
              while (s[j + n] === "`") n++;
              if (n === ticks) { close = j; break; }
              j += n - 1;
            }
            if (close > i + ticks) {
              let c = s.slice(i + ticks, close);
              if (ticks > 1 && c.length >= 2 && c.startsWith(" ") && c.endsWith(" ") && c.trim()) {
                c = c.slice(1, -1);
              }
              const raw = unesc(c).trim();
              const cleanP = parseInlineCodePath(raw);
              const chip = raw.length <= CODE_CHIP_MAX ? " data-chip" : "";
              const link = references?.code(raw, cleanP, c);
              if (link) {
                scanned += keepWithLabel(link, `<code${chip}>${c}</code>`);
              } else if (cleanP && !externalContent) {
                const ep = esc(cleanP);
                scanned += keepWithLabel(`<a ${fileLinkAttrs(cleanP, ep, tx("reader.openFileTitle", "打开这个文件"))}><code class="code-link"${chip}>${c}</code></a>`, `<code${chip}>${c}</code>`);
              } else if (isPureHttpUrl(raw)) {
                const eu = esc(raw);
                scanned += keepWithLabel(`<a class="url" href="${eu}" target="_blank" rel="noopener noreferrer" title="${eu}"><code class="code-link"${chip}>${c}</code></a>`, `<code${chip}>${c}</code>`);
              } else {
                scanned += keep(`<code${chip}>${c}</code>`);
              }
              i = close + ticks;
              continue;
            }
            scanned += s.slice(i, i + ticks);
            i += ticks;
            continue;
          }
          if (ch === "\\" && i + 1 < s.length) {
            const next = s[i + 1];
            if (next === "[" && !(i > 0 && /[A-Za-z0-9_]/.test(s[i - 1]))) {
              const close = findLatexClose(s, i + 2, "]");
              if (close > i + 2 && s[close + 2] !== "(") {
                const raw = unesc(s.slice(i + 2, close));
                if (looksLikeLatexMath(raw)) {
                  scanned += keep(renderMath(raw, true, true));
                  i = close + 2;
                  continue;
                }
              }
            }
            if (next === "(" && !(i > 0 && s[i - 1] === "]")) {
              const close = findLatexClose(s, i + 2, ")");
              if (close > i + 2) {
                const raw = unesc(s.slice(i + 2, close));
                if (looksLikeLatexMath(raw)) {
                  scanned += keep(renderMath(raw, false));
                  i = close + 2;
                  continue;
                }
              }
            }
            const rest = s.slice(i + 1);
            const ent = rest.match(CM_ESC_ENTITY_RE);
            if (ent) {
              scanned += keep(ent[0]);
              i += 1 + ent[0].length;
              continue;
            }
            if (CM_ESC_PUNCT_RE.test(next)) {
              scanned += keep(next);
              i += 2;
              continue;
            }
          }
          if (ch === "$") {
            if (s[i + 1] === "$") {
              const close = findDoubleDollarClose(s, i + 2);
              if (close > i + 2) {
                const raw = unesc(s.slice(i + 2, close));
                if (raw.trim()) {
                  scanned += keep(renderMath(raw, true, true));
                  i = close + 2;
                  continue;
                }
              }
              scanned += "$$";
              i += 2;
              continue;
            }
            if (!(i > 0 && /[A-Za-z0-9_]/.test(s[i - 1])) && i + 1 < s.length && !/\s/.test(s[i + 1])) {
              const close = findDollarClose(s, i + 1);
              if (close > i + 1) {
                const raw = unesc(s.slice(i + 1, close));
                if (isInlineDollarMath(raw)) {
                  scanned += keep(renderMath(raw, false));
                  i = close + 1;
                  continue;
                }
              }
            }
          }
          scanned += ch;
          i++;
        }
        let r = (rich?.inline(scanned, keep) ?? scanned)
          .replace(/!\[([^\]\n\u0001]*)\]\((https?:\/\/(?:[^()\s"\u0001]|\([^()\s"\u0001]*\))+)\)/g, (_, alt, u) => {
            const image = !externalContent || externalImages ? remoteImage(unesc(u), alt) : "";
            return image ? keep(image) : alt || tx("msg.imageFallback", "图片");
          })
          .replace(/!\[([^\]\n\u0001]*)\]\((?:file:\/\/)?((?:\/|~\/)[^)\s"#\u0001]+)(?:#[^)\s"\u0001]*)?\)/g, (_, alt, p) => {
            if (externalContent) return alt || tx("msg.imageFallback", "图片");
            p = unesc(p).replace(/:\d+(?:[-:]\d+)?$/, "");
            try { p = decodeURI(p); } catch {}
            const ep = esc(p);
            if (!imagePattern.test(p)) return keep(`<a ${fileLinkAttrs(p, ep, ep)}>${alt || ep}</a>`);
            return keep(localImage(p, alt));
          })
          .replace(/!\[([^\]\n\u0001]*)\]\(((?:[^()\s"\u0001]|\([^()\s"\u0001]*\))+)\)/g, (match, alt, src) => {
            if (!fileImage || externalContent) return match;
            const image = previewImage(unesc(src), alt);
            return image ? keep(image) : match;
          })
          .replace(/\[([^\]\n]+)\]\((https?:\/\/(?:[^()\s"\u0001]|\([^()\s"\u0001]*\))+)\)/g, (_, l, u) => {
            const label = linkLabel(l);
            const expanded = label.replace(/\u0001(\d+)\u0001/g, (_, index) => stash[+index]);
            return keep(references?.url(unesc(u), label, expanded) || `<a href="${u}" target="_blank" rel="noopener noreferrer">${label}</a>`);
          })
          .replace(/(?<!!)\[([^\]\n]+)\]\((#\/inbox\/[^()\s\u0001]+)\)/g, (match, label, href) =>
            !externalContent && inboxLink(href) ? keep(`<a href="${href}">${linkLabel(label)}</a>`) : match)
          .replace(/(?<!!)\[([^\]\n]+)\]\((?:file:\/\/|([A-Za-z0-9][A-Za-z0-9._-]{0,63}):)?((?:\/(?!\/)|~\/)[^)\s"#\u0001]+)(#[^)\s"\u0001]*)?\)/g, (match, label, machine, p, fragment = "") => {
            if (externalContent) return label;
            const target = rich?.fileLineReference(unesc(p + fragment));
            p = target?.line ? target.path : unesc(p).replace(/:\d+(?:[-:]\d+)?$/, "");
            try { p = decodeURI(p); } catch (err) { if (machine) return match; }
            if (/[\\\x00-\x1f\x7f-\x9f]/.test(p) || (machine &&
                (/^(?:https?|file|javascript|data|mailto|ftp|ftps|ssh|ws|wss|blob|tel|about)$/i.test(machine) || !p.startsWith("/") || /\s/.test(p)))) return match;
            const ep = esc(p);
            const scope = machine ? ` data-file-machine="${esc(machine)}"` : ' data-file-fallback="1"';
            const attrs = fileLinkAttrs(p, ep, ep);
            if (target?.line) return keep(references.file(attrs, linkLabel(label), target.line, scope));
            return keep(`<a ${attrs}${scope}>${linkLabel(label)}</a>`);
          })
          .replace(/(?<!!)\[([^\]\n]+)\]\((?![\/#?]|~\/)([^()\s"#?\u0001]+)(#[^()\s"\u0001]*)?\)/g, (match, label, p, fragment = "") => {
            if (externalContent || (!relativeFiles && !cwd)) return match;
            const target = cwd && rich?.fileLineReference(unesc(p + fragment));
            p = relativeFileTarget(target?.line ? target.path : unesc(p));
            if (!p) return match;
            if (cwd) return keep(references.relative(p, linkLabel(label), target?.line));
            return keep(`<a class="fpath" href="#" data-relative-file="${esc(p)}">${linkLabel(label)}</a>`);
          });
        r = replaceBareLinks(r, keep, false, references?.url);
        r = (references?.paths(r, keep) ?? r).replace(filePattern, (_, pre, p) => {
            if (externalContent) return pre + p;
            const rawP = unesc(p);
            return `${pre}${keep(`<a ${fileLinkAttrs(rawP, p, tx("reader.openFileTitle", "打开这个文件"))}>${p}</a>`)}`;
          });
        // Format only prose after protecting link destinations and labels.
        r = formatText(references?.workers(r, keep) ?? r);
        while (r.includes("\u0001")) r = r.replace(/\u0001(\d+)\u0001/g, (_, n) => stash[+n]);
        return r;
      };
      const out = [];
      let list = null, para = [];
      const flushPara = () => { if (para.length) { out.push(`<p>${para.map(({ line, n }) => sourceLines ? `<span${attrs(n)}>${inline(line)}</span>` : inline(line)).join("<br>")}</p>`); para = []; } };
      const flushList = () => { if (list) { out.push(`<${list.tag}${list.start > 1 ? ` start="${list.start}"` : ""}>${list.items.map(({ line, n, indent }) => rich ? rich.listItem(line, inline, indent, attrs(n)) : `<li${attrs(n)}>${inline(line)}</li>`).join("")}</${list.tag}>`); list = null; } };
      // A GFM table: a | row, a |---| row, then more | rows.
      const isSep = (row) => /^\s*\|?\s*:?-+:?\s*(\|\s*:?-+:?\s*)*\|?\s*$/.test(row) && row.includes("-");
      const lines = text.split("\n");
      let offset = 0;
      const source = lines.map((line, i) => {
        const n = i + 1 + offset + lineOffset;
        if (spans) {
          for (const match of line.matchAll(/\u0000(\d+)\u0000/g)) {
            const index = +match[1], extra = spans.get(index) || 0, start = i + 1 + offset + lineOffset;
            blocks[index] = typeof blocks[index] === "function"
              ? blocks[index](start)
              : blocks[index].replace(/^<[a-z][^\s>]*/i, "$&" + attrs(start, start + extra));
            offset += extra;
          }
        }
        return n;
      });
      const details = rich?.detailsBlocks(lines, inline, sourceLines ? (a, b = a) => attrs(source[a], source[b]) : null);
      let detailsDepth = 0;
      for (let li = 0; li < lines.length; li++) {
        const line = lines[li], n = source[li];
        let m;
        if (details?.has(li)) {
          flushPara(); flushList();
          const chunk = details.get(li);
          if (chunk) {
            out.push(chunk);
            detailsDepth += (chunk.match(/<details\b/gi) || []).length;
            detailsDepth = Math.max(0, detailsDepth - (chunk.match(/<\/details>/gi) || []).length);
          }
          continue;
        }
        if (line.includes("|") && li + 1 < lines.length && isSep(lines[li + 1]) && lines[li + 1].includes("|")) {
          flushPara(); flushList();
          const head = tableCells(line), start = li;
          const alignNumbers = session || rich;
          const align = tableCells(lines[li + 1]).map((c) => {
            if (c.endsWith(":")) return c.startsWith(":") ? "center" : "right";
            return alignNumbers && c.startsWith(":") ? "left" : "";
          });
          const rows = [], rowSources = [];
          li += 2;
          while (li < lines.length && !details?.has(li) && lines[li].includes("|") && lines[li].trim()) {
            rows.push(tableCells(lines[li]));
            rowSources.push(source[li]);
            li++;
          }
          li--;
          const numeric = alignNumbers ? head.map((_, k) => {
            const values = rows.map((row) => row[k]).filter(Boolean);
            return values.length > 0 && values.every(isTableNumber);
          }) : [];
          const td = (tag, c, k) => {
            const direction = align[k] || (numeric[k] ? "right" : "");
            return `<${tag}${rich && tag === "th" ? ' scope="col"' : ""}${numeric[k] ? ' class="md-number"' : ""}${direction ? ` style="text-align:${direction}"` : ""}>${inline(c)}</${tag}>`;
          };
          const body = rows.map((row, i) => `<tr${attrs(rowSources[i])}>${head.map((_, k) => td("td", row[k] || "", k)).join("")}</tr>`).join("");
          const table = `<table><thead><tr${attrs(n)}>${head.map((c, k) => td("th", c, k)).join("")}</tr></thead><tbody>${body}</tbody></table>`;
          out.push(rich ? rich.table(table, head.length, lines.slice(start, li + 1).map(unesc).join("\n"), shareBlocks && detailsDepth === 0)
            : `<div class="md-table" tabindex="0" role="region" aria-label="${esc(tx("md.dataTable", "数据表格"))}">${table}</div>`);
          continue;
        }
        if (/^\u0000\d+\u0000$/.test(line.trim())) { flushPara(); flushList(); out.push(line.trim()); continue; }
        if (/^\s{0,3}([-*_])(\s*\1){2,}\s*$/.test(line)) { flushPara(); flushList(); out.push(`<hr${attrs(n)}>`); continue; }
        if ((m = line.match(/^(#{1,4})\s+(.*)$/))) { flushPara(); flushList(); const h = session ? m[1].length : Math.min(m[1].length + 1, 4); out.push(`<h${h}${attrs(n)}>${inline(m[2])}</h${h}>`); continue; }
        if ((m = line.match(/^([ \t]*)([-*+•]|\d+[.)])\s+(.*)$/)) && (rich || m[2] !== "+")) {
          const tag = /^\d/.test(m[2]) ? "ol" : "ul";
          flushPara();
          // "2." after a few bullets carries on the numbering, as the agent wrote it.
          if (!list || list.tag !== tag) { flushList(); list = { tag, items: [], start: parseInt(line) || 1 }; }
          list.items.push({ line: m[3], n, indent: m[1].replaceAll("\t", "    ").length });
          continue;
        }
        if ((m = line.match(session ? QUOTE_LINE : /^&gt;\s?(.*)$/))) {
          flushPara(); flushList();
          const quote = [m[1]], callout = quoteDepth < 16 && rich?.calloutMarker(m[1]);
          if (session || callout) {
            while ((m = lines[li + 1]?.match(QUOTE_LINE))) {
              quote.push(m[1]);
              li++;
            }
          }
          out.push(callout ? rich.callout(callout, inline, mdRender(quote.slice(1).map(unesc).join("\n"), {
            session, rich, relativeFiles, sourceLines, fileImage, copyCode, shareBlocks: false, cwd, workers, quoteDepth: quoteDepth + 1, lineOffset: n,
          }), attrs(n)) : `<blockquote${attrs(n, source[li])}>${quote.map(inline).join("<br>")}</blockquote>`);
          continue;
        }
        if (!line.trim()) { flushPara(); flushList(); continue; }
        flushList();
        para.push({ line, n });
      }
      flushPara(); flushList();
      return out.join("").replace(/\u0000(\d+)\u0000/g, (_, n) => blocks[+n]);
    }
    return md;
  }

  const api = { createRenderer, esc, unesc, inboxLink, replaceBareLinks, replaceBareURLs, tableCells, isTableNumber };
  if (typeof window !== "undefined") window.duomuMarkdown = api;
  globalThis.duomuMarkdown = api;
})();
