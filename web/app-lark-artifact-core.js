/* Feishu artifact multi-tab reader: pure helpers, coordinates and safe XML
 * rendering. No DOM access here so the whole contract is offline-testable.
 * The tab state machine lives in app-lark-artifact-store.js; the DOM
 * controller lives in app-lark-artifact-reader.js. */
(() => {
  "use strict";
  const SEP = "\u001f";

  function esc(value) {
    return String(value == null ? "" : value).replace(/[&<>"']/g, (ch) => ({
      "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;",
    })[ch]);
  }

  /* ── identity / composite keys ─────────────────────────────────────── */
  const taskTabKey = (artifact, share) => `t${SEP}${artifact}${SEP}${share}`;
  const messageTabKey = (conv, messageId, url) =>
    `m${SEP}${conv}${SEP}${messageId}${SEP}${url}`;
  // A Feishu link in a chat message, read on behalf of a Collie entry or an
  // agent session (scope is "e:<entry>" or "s:<session>").
  const linkTabKey = (scope, url) => `l${SEP}${scope}${SEP}${url}`;

  /* ── text links in chat messages ────────────────────────────────────── */
  // [title](url) names the document; a bare link's text is the URL itself
  // (shown without its scheme).
  function linkTitle(text) {
    const t = String(text || "").trim();
    return t && !isLarkURL(t) && !isLarkURL("https://" + t) ? t : "";
  }
  // Cards for the readable Feishu links in a message's text, one per
  // document and none for a document already attached. links: [{url, text}].
  function textLinkCards(attached, links, t, attrs = "") {
    const seen = new Set(attached.map((url) => larkDocRef(url)?.canonical).filter(Boolean));
    let html = "";
    for (const { url, text } of links) {
      const ref = larkDocRef(url);
      if (!ref || seen.has(ref.canonical)) continue;
      seen.add(ref.canonical);
      html += linkCardHTML({ name: linkTitle(text), url, kind: ref.kind }, t, attrs);
    }
    return html;
  }

  /* ── labels and chat cards ──────────────────────────────────────────── */
  // t(key, zh) localizes.
  function kindLabel(kind, t) {
    const k = String(kind || "");
    if (k === "sheet") return t("larkReader.kindSheet", "飞书电子表格");
    if (k === "bitable") return t("larkReader.kindBitable", "多维表格");
    if (k === "wiki") return t("larkReader.kindWiki", "知识库文档");
    if (k === "docx" || k === "doc" || k === "docs") return t("larkReader.kindDoc", "飞书文档");
    return "";
  }
  // One Feishu link as a chat card, for attachments and links in message text
  // alike: the inbox's link-card (inbox-message.js), titled by the message
  // until the Feishu extension's preview fills in the document's own title.
  // attrs marks the <li> (e.g. text-link cards).
  function linkCardHTML({ name, url, kind }, t, attrs = "") {
    const label = kindLabel(kind, t);
    const title = name ? ` data-lark-title="${esc(name)}"` : "";
    const body = linkCardBody({ url, tone: kind, text: name || label || t("deliv.larkArtifacts", "飞书产物"),
      name: name && label !== name ? label : "" });
    return `<li${attrs}><a class="im-link-card reply-file-lark" href="${esc(url)}" target="_blank" rel="noopener noreferrer" data-lark-url="${esc(url)}" data-lark-kind="${esc(kind)}"${title} title="${esc(url)}">${body}</a></li>`;
  }
  // Fill a card with the extension's preview (the inbox's link-card node):
  // Feishu's own title, type, owner and update time. When Feishu could not
  // answer, the card keeps the message's title unless the preview says more
  // (no permission, deleted) than the type alone.
  function paintLinkPreview(a, card) {
    if (!card || !a || a.dataset.lkPreview) return;
    a.dataset.lkPreview = "1";
    if (!card.resolved && (a.dataset.larkTitle || card.text === card.name)) return;
    a.innerHTML = linkCardBody({ ...card, url: a.getAttribute("href") || card.url });
    if (card.resolved && card.text) a.dataset.larkTitle = card.text;
  }
  const linkCardBody = (node) => globalThis.collieInboxMessage?.linkCardBody?.(node) ?? esc(node.text || node.url);

  // A child is anchored inside its parent document block. The compound key
  // keeps several embeds of one document from overwriting each other.
  const childTabKey = (child) => {
    const parent = child?.parent || {};
    const block = child?.location?.block_id || parent.block_id || "";
    return `c${SEP}${parent.share || ""}${SEP}${block}${SEP}${child?.share || ""}`;
  };

  /* ── URL / anchor helpers ──────────────────────────────────────────── */
  const LARK_HOST_RE = /(^|\.)(feishu\.cn|larkoffice\.com|larksuite\.com)$/i;
  // The document shapes the hub can read: one kind segment plus one token.
  const READABLE_PATH = /^\/(docx|sheets|wiki)\/([A-Za-z0-9_-]{1,128})$/i;
  const READABLE_KIND = { docx: "docx", sheets: "sheet", wiki: "wiki" };
  // {canonical, kind} for a link the reader can open, else null; canonical
  // identifies the document across share links.
  function larkDocRef(raw) {
    if (!isLarkURL(raw)) return null;
    try {
      const u = new URL(raw);
      const m = u.pathname.match(READABLE_PATH);
      if (!m) return null;
      const kind = m[1].toLowerCase();
      return { canonical: `https://${u.hostname.toLowerCase()}/${kind}/${m[2]}`, kind: READABLE_KIND[kind] };
    } catch { return null; }
  }
  function isLarkURL(raw) {
    if (typeof raw !== "string" || !/^https:\/\//i.test(raw)) return false;
    try {
      const u = new URL(raw);
      return LARK_HOST_RE.test(u.hostname) && !u.username && !u.password;
    } catch { return false; }
  }

  function colToNum(letters) {
    let n = 0;
    for (const ch of String(letters).toUpperCase()) {
      if (ch < "A" || ch > "Z") return 0;
      n = n * 26 + (ch.charCodeAt(0) - 64);
    }
    return n;
  }
  function numToCol(num) {
    let n = Math.max(1, Math.floor(num) || 1), out = "";
    while (n > 0) {
      const m = (n - 1) % 26;
      out = String.fromCharCode(65 + m) + out;
      n = Math.floor((n - 1) / 26);
    }
    return out;
  }
  function firstCell(range) {
    if (!range) return "";
    const first = String(range).split(":")[0].trim().replace(/\$/g, "");
    return /^[A-Za-z]{1,3}[0-9]{1,7}$/.test(first) ? first.toUpperCase() : "";
  }
  // Mirror the hub's browser jump: keep sheet/range and force the web client.
  function browserJumpURL(raw) {
    if (!isLarkURL(raw)) return "";
    const u = new URL(raw);
    u.searchParams.set("lk_jump_to_browser", "true");
    return u.toString();
  }
  function appLinkURL(raw) {
    if (!isLarkURL(raw)) return "";
    return "https://applink.feishu.cn/client/docs/open?url=" + encodeURIComponent(raw);
  }
  // Desktop shares currently carry the ordinary https URL; a custom scheme is
  // the only signal that an OS handler can actually be invoked.
  function desktopLaunchKind(desktopAppURL) {
    const value = String(desktopAppURL || "");
    if (/^https?:\/\//i.test(value)) return "web-only";
    if (/^[a-z][a-z0-9+.-]*:/i.test(value)) return "scheme";
    return "none";
  }
  function anchorFromShareURL(raw) {
    if (!isLarkURL(raw)) return { blockId: "", cell: "", sheet: "", range: "" };
    const u = new URL(raw);
    const range = u.searchParams.get("range") || "";
    const sheet = u.searchParams.get("sheet") || "";
    const blockId = (u.hash || "").replace(/^#/, "");
    return { blockId, sheet, range, cell: firstCell(range) };
  }
  function anchorLabel(raw, location) {
    const loc = location || {};
    const cell = firstCell(loc.requested_range || loc.actual_range) || anchorFromShareURL(raw).cell;
    if (cell) return `${loc.sheet_title || loc.sheet_id || ""}${loc.sheet_title ? "!" : ""}${cell}`.replace(/^!/, "");
    if (loc.block_id) return loc.block_id;
    const a = anchorFromShareURL(raw);
    if (a.cell) return a.cell;
    if (a.blockId) return a.blockId;
    return "";
  }

  // Resolve the three independent open targets. A read result carries the
  // hub-built URLs; a task share meta is the fallback; the bare URL is the
  // last resort for the browser target.
  function resolveShareURLs(res, meta) {
    const r = res || {}, m = meta || {};
    const url = r.url || m.url || "";
    return {
      url,
      browser: r.browser_url || m.browser_url || browserJumpURL(url) || url,
      app: r.app_url || m.app_url || appLinkURL(url),
      desktop: r.desktop_app_url || m.desktop_app_url || url,
    };
  }

  // Decide what the APP button should do without touching selection/scroll.
  // mobile uses the mobile app link; desktop only claims success for a real
  // custom scheme, otherwise it asks for browser choice.
  function launchPlan(urls, isMobile) {
    if (isMobile) {
      return { mode: "open", url: urls.app || urls.browser || urls.url, confirm: false };
    }
    const kind = desktopLaunchKind(urls.desktop);
    if (kind === "scheme") return { mode: "open", url: urls.desktop, confirm: true };
    if (kind === "web-only") return { mode: "confirm-web", urls };
    return { mode: "browser", url: urls.browser || urls.url };
  }

  /* ── annotated CSV → real-coordinate grid ──────────────────────────── */
  // Split into physical records while honouring quoted fields and newlines.
  function splitCsvRecords(text) {
    const records = [];
    let field = "", record = [], inQuotes = false;
    const pushField = () => { record.push(field); field = ""; };
    const pushRecord = () => { pushField(); records.push(record); record = []; };
    for (let i = 0; i < text.length; i++) {
      const ch = text[i];
      if (inQuotes) {
        if (ch === '"') {
          if (text[i + 1] === '"') { field += '"'; i++; }
          else inQuotes = false;
        } else field += ch;
        continue;
      }
      if (ch === '"') { inQuotes = true; continue; }
      if (ch === ",") { pushField(); continue; }
      if (ch === "\n") { pushRecord(); continue; }
      if (ch === "\r") { if (text[i + 1] === "\n") i++; pushRecord(); continue; }
      field += ch;
    }
    if (field !== "" || record.length) pushRecord();
    return records;
  }
  function parseAnnotatedCSV(text) {
    return splitCsvRecords(String(text || "")).map((cells) => {
      const first = cells[0] || "";
      const mark = /^\[row=(\d+)\][ \t]?/.exec(first);
      let row = null;
      if (mark) {
        row = Number(mark[1]);
        cells[0] = first.slice(mark[0].length);
      }
      return { row, cells };
    }).filter((r) => r.cells.some((c) => c !== "") || r.row != null);
  }

  // Build expanded column items: real letters plus gap markers between
  // non-adjacent coordinates (e.g. A,B,H → gap covering C–G).
  function columnItems(colIndices, fallbackCount) {
    let letters = Array.isArray(colIndices) ? colIndices.map((c) => String(c).toUpperCase()) : [];
    letters = letters.filter((c) => /^[A-Z]{1,3}$/.test(c));
    if (!letters.length && fallbackCount > 0) {
      letters = Array.from({ length: fallbackCount }, (_, i) => numToCol(i + 1));
    }
    const items = [];
    let prevNum = 0;
    for (const letter of letters) {
      const num = colToNum(letter);
      if (prevNum && num > prevNum + 1) {
        const from = numToCol(prevNum + 1), to = numToCol(num - 1);
        items.push({ kind: "gap", label: from === to ? from : `${from}–${to}`, title: `${from}–${to} 列已省略` });
      }
      items.push({ kind: "col", letter, num });
      prevNum = num;
    }
    return items;
  }

  function buildSheetModel(res) {
    const records = parseAnnotatedCSV(res?.content);
    const colLetters = Array.isArray(res?.col_indices) ? res.col_indices.map(String) : [];
    const maxFields = records.reduce((m, r) => Math.max(m, r.cells.length), 0);
    const columns = columnItems(colLetters, maxFields);
    const realLetters = columns.filter((c) => c.kind === "col").map((c) => c.letter);
    const rowIndices = Array.isArray(res?.row_indices) ? res.row_indices.map(Number) : [];
    const rows = [];
    let prevRow = 0;
    records.forEach((rec, i) => {
      const rowNum = rec.row || rowIndices[i] || (i + 1);
      if (prevRow && rowNum > prevRow + 1) {
        rows.push({ kind: "rowgap", label: `${prevRow + 1}–${rowNum - 1}` });
      }
      const byLetter = new Map();
      rec.cells.forEach((value, j) => {
        const letter = realLetters[j] || numToCol(j + 1);
        byLetter.set(letter, value);
      });
      rows.push({ kind: "row", num: rowNum, cells: byLetter });
      prevRow = rowNum;
    });
    const selected = firstCell(res?.location?.requested_range || res?.location?.actual_range);
    return { columns, rows, selected, sheetTitle: res?.location?.sheet_title || "" };
  }

  function cellKey(letter, row) { return `${letter}${row}`; }

  /* ── safe Lark XML → sanitized HTML string ──────────────────────────── */
  // Small tolerant parser for the hub's doc XML. It builds a node tree; the
  // renderer only emits an allow-list of tags and escapes every text/attr.
  // Raw response.content is never assigned to innerHTML.
  function parseXMLTree(xml) {
    const src = String(xml || "");
    let i = 0;
    const forest = [];
    const stack = [];
    const decode = (s) => s.replace(/&#x([0-9a-f]+);/gi, (_, h) => String.fromCodePoint(parseInt(h, 16)))
      .replace(/&#(\d+);/g, (_, d) => String.fromCodePoint(Number(d)))
      .replace(/&lt;/g, "<").replace(/&gt;/g, ">").replace(/&quot;/g, '"')
      .replace(/&apos;/g, "'").replace(/&amp;/g, "&");
    function parseAttrs(text) {
      const attrs = {};
      const re = /([A-Za-z_:][\w:.-]*)(?:\s*=\s*("([^"]*)"|'([^']*)'|([^\s>]+)))?/g;
      let m;
      while ((m = re.exec(text))) attrs[m[1]] = decode(m[3] ?? m[4] ?? m[5] ?? "");
      return attrs;
    }
    function top() { return stack[stack.length - 1]; }
    while (i < src.length) {
      if (src.startsWith("<!--", i)) { const end = src.indexOf("-->", i + 4); i = end < 0 ? src.length : end + 3; continue; }
      if (src.startsWith("<![CDATA[", i)) { const end = src.indexOf("]]>", i + 9); const text = end < 0 ? src.slice(i + 9) : src.slice(i + 9, end); const node = { type: "text", text }; if (top()) top().children.push(node); else forest.push(node); i = end < 0 ? src.length : end + 3; continue; }
      if (src[i] === "<") {
        const close = src.indexOf(">", i);
        if (close < 0) break;
        let tag = src.slice(i + 1, close);
        i = close + 1;
        if (tag.startsWith("?")) continue;
        if (tag.startsWith("/")) {
          const name = tag.slice(1).trim().toLowerCase();
          for (let k = stack.length - 1; k >= 0; k--) {
            if (stack[k].tag === name) { stack.length = k; break; }
          }
          continue;
        }
        const selfClosing = tag.endsWith("/");
        if (selfClosing) tag = tag.slice(0, -1);
        const space = tag.search(/\s/);
        const name = (space < 0 ? tag : tag.slice(0, space)).toLowerCase();
        const attrs = parseAttrs(space < 0 ? "" : tag.slice(space + 1));
        const node = { type: "element", tag: name, attrs, children: [] };
        if (top()) top().children.push(node); else forest.push(node);
        if (!selfClosing && !/^(br|hr|img|col|meta|link|input)$/.test(name)) stack.push(node);
        continue;
      }
      const next = src.indexOf("<", i);
      const text = decode(src.slice(i, next < 0 ? src.length : next));
      if (text) { const node = { type: "text", text }; if (top()) top().children.push(node); else forest.push(node); }
      i = next < 0 ? src.length : next;
    }
    return forest;
  }

  const XML_BLOCK_TAGS = new Set(["h1", "h2", "h3", "h4", "h5", "h6", "p", "div", "section", "blockquote", "li", "tr", "table", "ul", "ol", "pre", "hr"]);
  const XML_INLINE_TAGS = new Set(["b", "strong", "i", "em", "u", "s", "del", "code", "span", "a", "br", "cite"]);

  function safeHref(value) {
    if (typeof value !== "string") return "";
    const v = value.trim();
    if (/^https?:\/\//i.test(v)) { try { const u = new URL(v); return /^(http|https):$/.test(u.protocol) ? u.href : ""; } catch { return ""; } }
    return "";
  }

  function renderXmlNode(node, ctx) {
    if (node.type === "text") return esc(node.text);
    const { tag, attrs } = node;
    // Raw/embedded active content is never rendered, including its text.
    if (["script", "style", "iframe", "object", "embed", "link", "meta"].includes(tag)) return "";
    if (tag === "sheet" || (tag === "cite" && attrs["file-type"] === "sheets")) {
      const block = attrs.id || "";
      const ready = block && ctx.embedBlocks && ctx.embedBlocks.has(block);
      const range = attrs.range || attrs.cell || "";
      return `<div class="lk-embed" data-lk-embed="${esc(block)}" data-lk-embed-ready="${ready ? "1" : "0"}">` +
        `<span class="lk-embed-ico">${globalThis.collieLarkDocIcons?.svg("sheet") || ctx.icon("table-2")}</span>` +
        `<button type="button" class="lk-embed-open" data-lk-embed-open="${esc(block)}"${ready ? "" : " disabled"}>` +
        `${esc(ctx.t("larkReader.embedOpen", "打开内嵌表格"))}${range ? ` · ${esc(range)}` : ""}</button></div>`;
    }
    if (tag === "br") return "<br>";
    if (tag === "hr") return "<hr>";
    if (tag === "img") return ""; // images are not carried as safe readable content here
    const inner = node.children.map((c) => renderXmlNode(c, ctx)).join("");
    const blockId = attrs.id && /^[A-Za-z0-9_-]{1,160}$/.test(attrs.id) ? attrs.id : "";
    const anchorAttr = blockId ? ` data-lk-block="${esc(blockId)}"` : "";
    if (tag === "a") {
      const href = safeHref(attrs.href || attrs.url);
      return href ? `<a href="${esc(href)}" target="_blank" rel="noopener noreferrer"${anchorAttr}>${inner}</a>` : `<span${anchorAttr}>${inner}</span>`;
    }
    if (XML_BLOCK_TAGS.has(tag) || XML_INLINE_TAGS.has(tag)) {
      const cls = tag === "cite" ? "lk-cite" : "";
      return `<${tag}${cls ? ` class="${cls}"` : ""}${anchorAttr}>${inner}</${tag}>`;
    }
    // Unknown tags: keep their (already escaped) content, drop the wrapper.
    return inner;
  }

  function xmlToSafeHTML(xml, ctx) {
    const tree = parseXMLTree(xml);
    return tree.map((n) => renderXmlNode(n, ctx)).join("");
  }

  /* ── return-to-source geometry: only fill the gap, never over-scroll ── */
  function returnScrollDelta(openerRect, viewRect) {
    if (!openerRect || !viewRect) return 0;
    if (openerRect.bottom > viewRect.bottom) return Math.ceil(openerRect.bottom - viewRect.bottom);
    if (openerRect.top < viewRect.top) return Math.floor(openerRect.top - viewRect.top);
    return 0;
  }

  /* ── source message resolution (loaded DOM first, then API) ────────── */
  // loader(conv, messageId) → message-like or null; throws on transport error.
  async function locateSourceMessage(source, deps) {
    const conv = source?.conv, messageId = source?.messageId;
    if (!conv || !messageId) return { ok: false, reason: "missing-ref" };
    if (deps?.findLoaded) {
      try {
        const el = await deps.findLoaded(conv, messageId);
        if (el) return { ok: true, node: el, loaded: true };
      } catch (err) {
        return { ok: false, reason: "unavailable", error: err };
      }
    }
    if (deps?.load) {
      try {
        const msg = await deps.load(conv, messageId);
        if (msg) return { ok: true, message: msg, loaded: false };
        return { ok: false, reason: "missing" };
      } catch (err) {
        return { ok: false, reason: "unavailable", error: err };
      }
    }
    return { ok: false, reason: "unavailable" };
  }

  const api = {
    esc, isLarkURL, colToNum, numToCol, firstCell,
    browserJumpURL, appLinkURL, desktopLaunchKind, anchorFromShareURL, anchorLabel,
    resolveShareURLs, launchPlan,
    parseAnnotatedCSV, splitCsvRecords, columnItems, buildSheetModel, cellKey,
    parseXMLTree, xmlToSafeHTML, safeHref, returnScrollDelta, locateSourceMessage,
    taskTabKey, messageTabKey, linkTabKey, childTabKey, kindLabel, linkCardHTML, paintLinkPreview, larkDocRef, linkTitle, textLinkCards,
  };
  if (typeof window !== "undefined") window.collieLarkCore = api;
  if (typeof globalThis !== "undefined") globalThis.collieLarkCore = api;
  if (typeof module !== "undefined" && module.exports) module.exports = api;
})();
