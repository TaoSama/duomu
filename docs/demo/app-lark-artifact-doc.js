/* Feishu document reader body: the hub's doc XML (lark-cli docs +fetch
 * --doc-format xml) → sanitized HTML laid out like the Feishu web page.
 * Only an allow-list of elements is emitted; every text and attribute is
 * escaped, colors and sizes are validated, links must be http(s), and media
 * only loads through the hub's media route. Loaded after
 * app-lark-artifact-core.js; installs xmlToSafeHTML on that namespace. */
(() => {
  "use strict";
  const C = globalThis.duomuLarkCore;
  if (!C) return;
  const { esc, parseXMLTree, safeHref } = C;

  const MAX_HTML_FRAME_HEIGHT = 4000;
  const BLOCK_ID = /^[A-Za-z0-9_-]{1,160}$/;
  const MEDIA_TOKEN = /^[A-Za-z0-9_-]{1,128}$/;
  const CHAT_ID = /^oc_[A-Za-z0-9]{1,64}$/;
  const USER_ID = /^ou_[A-Za-z0-9]{1,64}$/;
  // rgb()/rgba()/#hex only: these land in style attributes.
  const COLOR = /^(#[0-9a-f]{3,8}|rgba?\(\s*\d{1,3}\s*,\s*\d{1,3}\s*,\s*\d{1,3}\s*(,\s*(0|1|0?\.\d+)\s*)?\))$/i;
  const DOC_KINDS = new Set(["docx", "doc", "wiki", "sheets", "base", "bitable", "mindnote", "slides", "file"]);
  const DROP = new Set(["script", "style", "iframe", "object", "embed", "link", "meta", "title"]);
  const INLINE = new Set(["b", "strong", "i", "em", "u", "s", "del", "span", "a", "br", "code", "cite"]);
  const PLAIN_BLOCK = { h1: "h1", h2: "h2", h3: "h3", h4: "h4", h5: "h5", h6: "h6", hr: "hr" };
  // Feishu's avatar palette for people and groups without a picture.
  const AVATAR_TONES = ["#3370ff", "#7f3bf5", "#f54a45", "#ff8800", "#2ea121", "#00b2b2", "#d136d1", "#4954e6"];

  const color = (value) => (typeof value === "string" && COLOR.test(value.trim()) ? value.trim() : "");
  // Match Feishu's neutral light-mode palette literals so they map cleanly to
  // semantic --lark-* tokens in both light and dark themes.
  const isPaletteRGB = (value, r, g, b, hex) => {
    const v = value.toLowerCase().replace(/\s+/g, "");
    return v === `rgb(${r},${g},${b})` || v === hex;
  };
  const isLarkMutedGray = (value) => isPaletteRGB(value, 143, 149, 158, "#8f959e");
  const isLarkNeutralBg = (value) => isPaletteRGB(value, 245, 246, 247, "#f5f6f7");
  const isLarkNeutralLine = (value) => isPaletteRGB(value, 239, 240, 241, "#eff0f1");
  const blockAttr = (attrs) => (attrs.id && BLOCK_ID.test(attrs.id) ? ` data-lk-block="${esc(attrs.id)}"` : "");
  const int = (value, lo, hi) => {
    const n = Number.parseInt(value, 10);
    return Number.isFinite(n) && n >= lo && n <= hi ? n : 0;
  };
  function tone(seed) {
    let h = 0;
    for (const ch of String(seed || "")) h = (h * 31 + ch.codePointAt(0)) >>> 0;
    return AVATAR_TONES[h % AVATAR_TONES.length];
  }
  const textOf = (node) => (node.type === "text" ? node.text : (node.children || []).map(textOf).join(""));
  const isBlank = (node) => node.type === "text" && !node.text.trim();
  const headingMarker = (attrs) => {
    const m = String(attrs?.["seq-marker"] || "").trim();
    return m && m.length <= 24 ? m : "";
  };

  function formatBytes(raw) {
    const n = Number(raw);
    if (!Number.isFinite(n) || n <= 0) return "";
    if (n < 1024) return `${Math.round(n)} B`;
    const units = ["KB", "MB", "GB", "TB"];
    let value = n / 1024, unit = 0;
    while (value >= 1024 && unit < units.length - 1) {
      value /= 1024;
      unit++;
    }
    const text = value >= 100 ? String(Math.round(value)) : value.toFixed(1).replace(/\.0$/, "");
    return `${text} ${units[unit]}`;
  }

  // Bare http(s) URLs in prose become clickable links; trailing punctuation
  // stays outside the anchor while balanced parentheses stay in the URL.
  const PROSE_URL_RE = /https?:\/\/[^\s<>"'`\u3000-\u303F\uFF01-\uFF0F\uFF1A-\uFF20\uFF3B-\uFF40\uFF5B-\uFF65\u2018-\u201F]+/gi;
  const TRAIL_CLOSE = { ")": "(", "]": "[", "}": "{" };
  function splitTrailingURLPunct(raw) {
    let url = raw, trail = "";
    while (url.length > 0) {
      const last = url[url.length - 1];
      if (/[.,;:!?]/.test(last)) {
        trail = last + trail;
        url = url.slice(0, -1);
        continue;
      }
      const open = TRAIL_CLOSE[last];
      if (open) {
        let opens = 0, closes = 0;
        for (const ch of url) {
          if (ch === open) opens++;
          else if (ch === last) closes++;
        }
        if (closes > opens) {
          trail = last + trail;
          url = url.slice(0, -1);
          continue;
        }
      }
      break;
    }
    return [url, trail];
  }
  function linkifyText(text) {
    const s = String(text);
    if (!/https?:\/\//i.test(s)) return esc(s);
    let out = "", last = 0;
    for (const m of s.matchAll(PROSE_URL_RE)) {
      const [candidate, trail] = splitTrailingURLPunct(m[0]);
      const href = safeHref(candidate);
      out += esc(s.slice(last, m.index));
      out += href
        ? `<a href="${esc(href)}" target="_blank" rel="noopener noreferrer">${esc(candidate)}</a>${esc(trail)}`
        : esc(m[0]);
      last = m.index + m[0].length;
    }
    return out + esc(s.slice(last));
  }

  // Bare https URLs inside inline code read as links, as Feishu shows them.
  function linkifyCode(text) {
    let out = "", last = 0;
    for (const m of String(text).matchAll(/https?:\/\/[^\s<>"'`|)）]+/g)) {
      const href = safeHref(m[0]);
      out += esc(text.slice(last, m.index));
      out += href ? `<a href="${esc(href)}" target="_blank" rel="noopener noreferrer">${esc(m[0])}</a>` : esc(m[0]);
      last = m.index + m[0].length;
    }
    return out + esc(text.slice(last));
  }

  function openLink(ctx, blockId) {
    const href = safeHref(ctx.docURL || "");
    if (!href) return "";
    const url = blockId ? `${href.split("#")[0]}#${blockId}` : href;
    return `<a class="lk-open" href="${esc(url)}" target="_blank" rel="noopener noreferrer">${esc(ctx.t("larkReader.openInLark", "在飞书中打开"))}</a>`;
  }

  // Placeholder for content the reader cannot draw: Feishu's grey block with
  // the title (or summary) and a way to open it in Feishu.
  function placeholder(ctx, attrs, { icon, title, body, reason = false, retry = false }) {
    const bodyHTML = body ? `<p${reason ? " data-lk-ph-reason" : ""}>${esc(body)}</p>` : "";
    const retryBtn = retry
      ? `<button type="button" class="lk-open lk-ph-retry" data-lk-media-retry>${esc(ctx.t("common.retry", "重试"))}</button>`
      : "";
    const openBtn = openLink(ctx, attrs.id && BLOCK_ID.test(attrs.id) ? attrs.id : "");
    const acts = retryBtn && openBtn
      ? `<div class="lk-ph-acts">${retryBtn}${openBtn}</div>`
      : (retryBtn || openBtn);
    return `<div class="lk-ph"${blockAttr(attrs)}><span class="lk-ph-ico">${ctx.icon(icon)}</span>` +
      `<div class="lk-ph-main"><strong>${esc(title)}</strong>${bodyHTML}</div>${acts}</div>`;
  }

  function mention(attrs, ctx) {
    if (attrs.type === "user") {
      const name = attrs["user-name"] || "";
      if (!name) return "";
      // data-lk-user lets the reader fill in the name in the reader's
      // language and the real picture once the hub has looked them up.
      const user = USER_ID.test(attrs["user-id"] || "") ? ` data-lk-user="${attrs["user-id"]}"` : "";
      return `<span class="lk-mention" title="${esc(name)}"${user}><span class="lk-avatar" style="background:${tone(attrs["user-id"] || name)}">` +
        `${esc(C.initials(name))}</span><span class="lk-mention-name">${esc(name)}</span></span>`;
    }
    if (attrs.type === "doc") {
      const kind = String(attrs["file-type"] || "").toLowerCase();
      const id = attrs["doc-id"] || attrs.token || "";
      const title = attrs.title || ctx.t("larkReader.untitled", "飞书内容");
      const icon = globalThis.duomuLarkDocIcons?.svg(kind) || "";
      const href = DOC_KINDS.has(kind) && MEDIA_TOKEN.test(id) && ctx.host ? safeHref(`https://${ctx.host}/${kind}/${id}`) : "";
      const inner = `${icon}<span>${esc(title)}</span>`;
      return href ? `<a class="lk-mention-doc" href="${esc(href)}" target="_blank" rel="noopener noreferrer">${inner}</a>`
        : `<span class="lk-mention-doc">${inner}</span>`;
    }
    return "";
  }

  function chatCard(attrs, ctx) {
    const name = attrs.name || ctx.t("larkReader.groupChat", "群聊");
    const id = CHAT_ID.test(attrs["chat-id"] || "") ? attrs["chat-id"] : "";
    const open = id ? `<a class="lk-chat-open" href="${esc(`https://applink.feishu.cn/client/chat/open?openChatId=${id}`)}" target="_blank" rel="noopener noreferrer">${esc(ctx.t("larkReader.open", "打开"))}</a>` : "";
    return `<div class="lk-chat"${blockAttr(attrs)}${id ? ` data-lk-chat="${id}"` : ""}><div class="lk-chat-head"><span class="lk-chat-avatar" style="background:${tone(id || name)}">${ctx.icon("users")}</span>` +
      `<strong title="${esc(name)}">${esc(name)}</strong></div><div class="lk-chat-foot"><span data-lk-chat-label>${esc(ctx.t("larkReader.groupCard", "群名片"))}</span>${open}</div></div>`;
  }

  function sourceAttachment(srcAttrs, ctx, blockAttrs = srcAttrs) {
    const name = String(srcAttrs.name || "").trim();
    const mime = String(srcAttrs.mime || "").trim().toLowerCase();
    const extMatch = /\.([A-Za-z0-9]{1,10})$/.exec(name);
    const ext = extMatch ? extMatch[1].toLowerCase() : "";
    const isVideo = mime.startsWith("video/") || /^(mp4|mov|webm|mkv|avi|m4v)$/.test(ext);
    const isAudio = !isVideo && (mime.startsWith("audio/") || /^(mp3|wav|m4a|ogg|flac|aac)$/.test(ext));
    const icon = isVideo ? "video" : isAudio ? "volume-2" : "file";
    const kind = isVideo
      ? ctx.t("larkReader.video", "视频")
      : isAudio
        ? ctx.t("larkReader.audio", "音频")
        : ctx.t("larkReader.attachment", "文件附件");
    const mimeSub = mime && mime !== "application/octet-stream" && mime.includes("/")
      ? mime.split("/")[1].replace(/^x-/, "").replace(/[^a-z0-9.+-]/g, "").toUpperCase().slice(0, 12)
      : "";
    const subtype = ext ? ext.toUpperCase() : mimeSub;
    const sizeText = formatBytes(srcAttrs.size);
    const body = [kind, subtype, sizeText].filter(Boolean).join(" · ");
    const id = blockAttrs.id && BLOCK_ID.test(blockAttrs.id) ? blockAttrs.id : srcAttrs.id;
    return placeholder(ctx, id ? { id } : {}, { icon, title: name || kind, body });
  }

  function figure(attrs, ctx, type) {
    const token = attrs.src || attrs.token || "";
    const caption = String(attrs.caption || "").trim();
    const w = int(attrs.width, 1, 100000), h = int(attrs.height, 1, 100000);
    const src = MEDIA_TOKEN.test(token) && ctx.media ? ctx.media(token, type) : "";
    const isBoard = type === "whiteboard";
    const phTitle = isBoard ? ctx.t("larkReader.whiteboard", "画板") : (caption || ctx.t("larkReader.image", "图片"));
    if (!src) {
      return placeholder(ctx, attrs, {
        icon: isBoard ? "presentation" : "image",
        title: phTitle,
        body: isBoard
          ? ctx.t("larkReader.whiteboardUnavailable", "缺少画板信息，可在飞书中查看。")
          : ctx.t("larkReader.imageUnavailable", "缺少图片地址，可在飞书中查看。"),
        reason: true,
      });
    }
    const fallback = placeholder(ctx, attrs, {
      icon: isBoard ? "presentation" : "image",
      title: phTitle,
      body: isBoard
        ? ctx.t("larkReader.whiteboardLoadFailed", "画板加载失败，可在飞书中查看。")
        : ctx.t("larkReader.imageLoadFailed", "图片加载失败，可在飞书中查看。"),
      reason: true,
      retry: true,
    });
    const ratio = w && h ? ` style="aspect-ratio:${w}/${h}"` : "";
    const align = ["left", "right"].includes(attrs.align) ? ` data-align="${attrs.align}"` : "";
    // Feishu shows the image at its own width, never wider than the column.
    const maxW = w ? ` style="max-width:${Math.round(w / (isBoard ? 1 : 2))}px"` : "";
    const fileName = String(attrs.name || "").trim();
    const nameAttr = fileName ? ` data-lk-name="${esc(fileName)}"` : "";
    return `<figure class="lk-figure lk-figure-${type}"${blockAttr(attrs)}${align}><div class="lk-figure-box"${maxW}>` +
      `<img data-lk-src="${esc(src)}"${nameAttr} alt="${esc(caption || fileName || "")}" decoding="async"${ratio} tabindex="0" role="button" data-lk-media></div>` +
      `${caption ? `<figcaption>${esc(caption)}</figcaption>` : ""}<template data-lk-fallback>${fallback}</template></figure>`;
  }

  function codeBlock(node, ctx) {
    const { attrs } = node;
    const code = node.children.find((c) => c.tag === "code") || node;
    // Lines are split at <br/>, the hub's line break inside code.
    const lines = [""];
    (function walk(n) {
      for (const c of n.children || []) {
        if (c.type === "text") lines[lines.length - 1] += esc(c.text);
        else if (c.tag === "br") lines.push("");
        else walk(c);
      }
    })(code);
    const lang = String(attrs.lang || "").replace(/[^A-Za-z0-9+#.-]/g, "").slice(0, 24);
    const label = lang ? lang[0].toUpperCase() + lang.slice(1) : ctx.t("larkReader.codeBlock", "代码块");
    const wrap = attrs.wrap === "true" ? " lk-code-wrap" : "";
    const caption = String(attrs.caption || "").trim();
    return `<div class="lk-code${wrap}"${blockAttr(attrs)}><div class="lk-code-head">${esc(label)}</div>` +
      `<pre><code>${lines.map((l) => `<span class="lk-code-line">${l || " "}</span>`).join("")}</code></pre>` +
      `${caption ? `<p class="lk-code-caption">${esc(caption)}</p>` : ""}</div>`;
  }

  function table(node, ctx) {
    const { attrs } = node;
    const meta = attrs.id && ctx.tableMeta && Object.hasOwn(ctx.tableMeta, attrs.id) ? ctx.tableMeta[attrs.id] : null;
    const headerCol = Boolean(meta?.header_column) || attrs["header-column"] === "true";
    const hasThead = node.children.some((c) => c.tag === "thead");
    const headerRow = !hasThead && (Boolean(meta?.header_row) || attrs["header-row"] === "true");
    const cols = [];
    for (const group of node.children.filter((c) => c.tag === "colgroup")) {
      for (const col of group.children.filter((c) => c.tag === "col")) cols.push(int(col.attrs.width, 1, 4000));
    }
    const total = cols.reduce((a, b) => a + (b || 100), 0);
    const colgroup = cols.length ? `<colgroup>${cols.map((w) => `<col style="width:${w || 100}px">`).join("")}</colgroup>` : "";
    const occupied = new Map();
    let rowIdx = 0;
    const sections = node.children.filter((c) => c.tag === "thead" || c.tag === "tbody" || c.tag === "tr").map((sec) => {
      const rows = sec.tag === "tr" ? [sec] : sec.children.filter((c) => c.tag === "tr");
      const body = rows.map((tr) => {
        const r = rowIdx++;
        let colIdx = 0;
        const cells = tr.children.filter((c) => c.tag === "td" || c.tag === "th").map((cell) => {
          while (occupied.has(`${r}:${colIdx}`)) colIdx++;
          const c = colIdx;
          const a = cell.attrs;
          const rs = int(a.rowspan, 2, 1000) || 1;
          const cs = int(a.colspan, 2, 1000) || 1;
          for (let dr = 0; dr < rs; dr++) {
            for (let dc = 0; dc < cs; dc++) {
              if (dr || dc) occupied.set(`${r + dr}:${c + dc}`, true);
            }
          }
          colIdx += cs;
          const span = (rs > 1 ? ` rowspan="${rs}"` : "") + (cs > 1 ? ` colspan="${cs}"` : "");
          const bg = color(a["background-color"]);
          const va = ["top", "middle", "bottom"].includes(a["vertical-align"]) ? a["vertical-align"] : "";
          const cls = [
            bg && "lk-tint",
            headerRow && r === 0 && cell.tag !== "th" && "lk-th-row",
            headerCol && c === 0 && cell.tag !== "th" && "lk-th-col",
          ].filter(Boolean).join(" ");
          const style = [bg && `--lk-bg:${bg}`, va && `vertical-align:${va}`].filter(Boolean).join(";");
          return `<${cell.tag}${span}${cls ? ` class="${cls}"` : ""}${style ? ` style="${style}"` : ""}>${renderChildren(cell, ctx)}</${cell.tag}>`;
        }).join("");
        return `<tr>${cells}</tr>`;
      }).join("");
      return sec.tag === "thead" ? `<thead>${body}</thead>` : `<tbody>${body}</tbody>`;
    }).join("");
    const width = cols.length ? ` style="width:${total}px"` : "";
    return `<div class="lk-table-box"${blockAttr(attrs)}><div class="lk-table-wrap"><table class="lk-table"${width}>${colgroup}${sections}</table></div></div>`;
  }

  // A list item: its own line, then nested blocks; a folded item hides them.
  function listItem(node, ctx, ordered) {
    const { attrs } = node;
    const inline = [], nested = [];
    for (const c of node.children) (c.type === "element" && !INLINE.has(c.tag) ? nested : inline).push(c);
    const own = inline.map((c) => renderNode(c, ctx)).join("");
    const kids = nested.map((c) => renderNode(c, ctx)).join("");
    const marker = ordered ? String(attrs["seq-marker"] || "").trim() : "";
    const seq = /^\d{1,6}\.?$/.test(marker) ? ` value="${Number.parseInt(marker, 10)}"` : "";
    if (attrs.folded === "true" && kids) {
      return `<li${blockAttr(attrs)}${seq}><details class="lk-fold"><summary>${own || "&nbsp;"}</summary>${kids}</details></li>`;
    }
    return `<li${blockAttr(attrs)}${seq}><div class="lk-li">${own || "<br>"}</div>${kids}</li>`;
  }

  function renderNodes(nodes, ctx, inLink = false) {
    let afterSheet = false;
    return nodes.map((node) => {
      const spacer = afterSheet && node.tag === "p" &&
        node.children.every((child) => isBlank(child) || child.tag === "br");
      if (!spacer && !isBlank(node)) afterSheet = node.tag === "sheet";
      return renderNode(node, ctx, spacer, inLink);
    }).join("");
  }

  function renderChildren(node, ctx, inLink = false) {
    return renderNodes(node.children, ctx, inLink);
  }

  function renderNode(node, ctx, spacer = false, inLink = false) {
    if (node.type === "text") return inLink ? esc(node.text) : linkifyText(node.text);
    const { tag, attrs } = node;
    if (DROP.has(tag)) return "";
    switch (tag) {
      case "sheet": {
        const sheet = ctx.embeddedSheet?.(attrs.id);
        return sheet
          ? `<div class="lk-embed" data-lk-embed="${esc(attrs.id)}"${blockAttr(attrs)}>${sheet}</div>`
          : placeholder(ctx, attrs, { icon: "table-2", title: ctx.t("larkReader.sheet", "工作表") });
      }
      case "br": return "<br>";
      case "p": {
        const inner = renderChildren(node, ctx, inLink);
        const align = ["center", "right"].includes(attrs.align) ? ` style="text-align:${attrs.align}"` : "";
        return `<p${spacer ? ' class="lk-embed-spacer"' : ""}${blockAttr(attrs)}${align}>${inner || "<br>"}</p>`;
      }
      case "a": {
        const href = safeHref(attrs.href || attrs.url);
        const inner = renderChildren(node, ctx, true);
        return href ? `<a href="${esc(href)}" target="_blank" rel="noopener noreferrer">${inner}</a>` : `<span>${inner}</span>`;
      }
      case "code": return `<code>${inLink ? esc(textOf(node)) : linkifyCode(textOf(node))}</code>`;
      case "span": {
        const fg = color(attrs["text-color"]), bg = color(attrs["background-color"]);
        const muted = fg && isLarkMutedGray(fg);
        const style = [!muted && fg && `--lk-fg:${fg}`, bg && `--lk-bg:${bg}`].filter(Boolean).join(";");
        const cls = [muted ? "lk-ink-muted" : (fg && "lk-ink"), bg && "lk-tint"].filter(Boolean).join(" ");
        return `<span${cls ? ` class="${cls}"` : ""}${style ? ` style="${style}"` : ""}>${renderChildren(node, ctx, inLink)}</span>`;
      }
      case "b": case "strong": case "i": case "em": case "u": case "s": case "del":
        return `<${tag}>${renderChildren(node, ctx, inLink)}</${tag}>`;
      case "cite":
        return mention(attrs["file-type"] === "sheets" ? { ...attrs, type: "doc" } : attrs, ctx);
      case "ul": case "ol":
        return `<${tag}${blockAttr(attrs)}>${node.children.filter((c) => c.tag === "li").map((li) => listItem(li, ctx, tag === "ol")).join("")}</${tag}>`;
      case "li": return `<ul>${listItem(node, ctx, false)}</ul>`;
      case "blockquote": return `<blockquote${blockAttr(attrs)}>${renderChildren(node, ctx, inLink)}</blockquote>`;
      case "callout": {
        const rawBg = color(attrs["background-color"]), rawLine = color(attrs["border-color"]);
        const bg = rawBg && !isLarkNeutralBg(rawBg) ? rawBg : "";
        const line = rawLine && !isLarkNeutralLine(rawLine) ? rawLine : "";
        const style = [bg && `--lk-bg:${bg}`, line && `--lk-line:${line}`].filter(Boolean).join(";");
        const emoji = Array.from(String(attrs.emoji || "")).slice(0, 4).join("");
        return `<div class="lk-callout"${blockAttr(attrs)}${style ? ` style="${style}"` : ""}>` +
          `${emoji ? `<span class="lk-callout-emoji" aria-hidden="true">${esc(emoji)}</span>` : ""}<div class="lk-callout-body">${renderChildren(node, ctx, inLink)}</div></div>`;
      }
      case "grid": {
        const cols = node.children.filter((c) => c.tag === "column");
        return `<div class="lk-grid-cols"${blockAttr(attrs)}>${cols.map((col) => {
          const ratio = Number.parseFloat(col.attrs["width-ratio"]);
          const grow = Number.isFinite(ratio) && ratio > 0 && ratio <= 1 ? ratio.toFixed(3) : "1";
          return `<div class="lk-col"${blockAttr(col.attrs)} style="flex:${grow} 1 0">${renderChildren(col, ctx, inLink)}</div>`;
        }).join("")}</div>`;
      }
      case "checkbox": {
        const done = attrs.done === "true";
        return `<div class="lk-todo${done ? " done" : ""}"${blockAttr(attrs)}><span class="lk-todo-box" role="img" aria-label="${esc(done ? ctx.t("larkReader.todoDone", "已完成") : ctx.t("larkReader.todoOpen", "未完成"))}"></span>` +
          `<div class="lk-todo-text">${renderChildren(node, ctx, inLink) || "<br>"}</div></div>`;
      }
      case "pre": return codeBlock(node, ctx);
      case "table": return table(node, ctx);
      case "img": return figure(attrs, ctx, "image");
      case "whiteboard": return figure(attrs, ctx, "whiteboard");
      case "source": return sourceAttachment(attrs, ctx, attrs);
      case "figure": {
        const kids = node.children.filter((c) => !isBlank(c));
        if (kids.length === 1 && kids[0].tag === "source") {
          return sourceAttachment(kids[0].attrs, ctx, attrs);
        }
        return renderChildren(node, ctx, inLink);
      }
      case "chat_card": return chatCard(attrs, ctx);
      case "html5-block": {
        const ref = attrs["data-ref"];
        const html = ctx.htmlBlocks && Object.hasOwn(ctx.htmlBlocks, ref) && ctx.htmlBlocks[ref];
        const title = ctx.t("larkReader.webBlock", "网页内容块");
        const fallback = placeholder(ctx, attrs, { icon: "globe", title, body: attrs.alt || "" });
        return html
          ? `<div class="lk-html-block"${blockAttr(attrs)}><iframe class="lk-html-frame" sandbox="allow-same-origin" referrerpolicy="no-referrer" title="${esc(attrs.alt || title)}"></iframe><template data-lk-html>${esc(html)}</template><template data-lk-html-fallback>${fallback}</template></div>`
          : fallback;
      }
      case "readonly-block": {
        const content = renderChildren(node, ctx, inLink).trim();
        return content ? `<div${blockAttr(attrs)}>${content}</div>`
          : placeholder(ctx, attrs, { icon: "globe", title: ctx.t("larkReader.appBlock", "应用内容块") });
      }
      case "bitable": case "base_ref": case "base-ref":
        return placeholder(ctx, attrs, { icon: "table-2", title: ctx.t("larkReader.kindBitable", "多维表格") });
      case "synced-source": case "synced-reference": case "synced_source": case "synced_reference": {
        const synced = renderChildren(node, ctx, inLink).trim();
        return synced ? `<div class="lk-synced"${blockAttr(attrs)}>${synced}</div>`
          : placeholder(ctx, attrs, { icon: "link", title: ctx.t("larkReader.syncedBlock", "同步块") });
      }
      default:
        if (Object.hasOwn(PLAIN_BLOCK, tag)) {
          if (tag === "hr") return `<hr${blockAttr(attrs)}>`;
          const marker = headingMarker(attrs);
          const prefix = marker ? `<span class="lk-h-seq">${esc(marker)}</span> ` : "";
          return `<${tag}${blockAttr(attrs)}>${prefix}${renderChildren(node, ctx, inLink)}</${tag}>`;
        }
        if (/^h([7-9])$/.test(tag)) {
          const level = tag[1];
          const marker = headingMarker(attrs);
          const prefix = marker ? `<span class="lk-h-seq">${esc(marker)}</span> ` : "";
          return `<div class="lk-h lk-h${level}" role="heading" aria-level="${level}"${blockAttr(attrs)}>${prefix}${renderChildren(node, ctx, inLink)}</div>`;
        }
        if (tag === "div" || tag === "section") return `<div${blockAttr(attrs)}>${renderChildren(node, ctx, inLink)}</div>`;
        // Unknown tags: keep their (escaped) content, drop the wrapper.
        return renderChildren(node, ctx, inLink);
    }
  }

  function xmlToSafeHTML(xml, ctx) {
    return renderNodes(parseXMLTree(xml).filter((n) => !isBlank(n)), ctx);
  }

  // The document's own title (<title>), shown once in the reader's header.
  function docTitle(xml) {
    const title = parseXMLTree(xml).find((n) => n.tag === "title");
    return title ? textOf(title).trim() : "";
  }

  // Headings for the table of contents, in document order.
  function docOutline(xml) {
    const out = [];
    (function walk(nodes) {
      for (const n of nodes) {
        if (n.type !== "element") continue;
        const m = /^h([1-9])$/.exec(n.tag);
        if (m && n.attrs.id && BLOCK_ID.test(n.attrs.id)) {
          const raw = textOf(n).trim();
          const marker = headingMarker(n.attrs);
          const text = raw ? (marker ? `${marker} ${raw}` : raw) : "";
          if (text) out.push({ level: Number(m[1]), id: n.attrs.id, text });
        } else if (n.tag !== "table") walk(n.children);
      }
    })(parseXMLTree(xml));
    return out;
  }

  function mountHTMLBlocks(body) {
    for (const source of body.querySelectorAll("template[data-lk-html]")) {
      const frame = source.previousElementSibling;
      const markup = document.createElement("template");
      markup.innerHTML = source.content.textContent;
      // Keep authored HTML and SVG styling inside a read-only document.
      markup.content.querySelectorAll("script, noscript, iframe, frame, object, embed, base, link, meta, title, form").forEach((el) => el.remove());
      markup.content.querySelectorAll("a, area").forEach((el) => {
        el.removeAttribute("href");
        el.removeAttribute("xlink:href");
      });
      frame.addEventListener("load", () => {
        const doc = frame.contentDocument;
        if (!doc?.body || doc.URL !== "about:srcdoc") return;
        const observer = new ResizeObserver(() => {
          if (!frame.isConnected) {
            observer.disconnect();
            return;
          }
          // A closed disclosure has no layout. Measure once its frame is visible.
          if (!frame.clientWidth) return;
          const height = Math.ceil(Math.max(doc.body.scrollHeight, doc.body.getBoundingClientRect().height));
          if (!height) {
            observer.disconnect();
            frame.parentElement.replaceWith(source.nextElementSibling.content.cloneNode(true));
            return;
          }
          // Viewport-relative author styles can grow as the iframe grows.
          const fittedHeight = Math.min(height, MAX_HTML_FRAME_HEIGHT);
          frame.classList.toggle("lk-html-overflow", height > fittedHeight);
          if (Number(frame.height) !== fittedHeight) frame.height = fittedHeight;
        });
        observer.observe(frame);
        observer.observe(doc.body);
      });
      frame.srcdoc = '<!doctype html><meta charset="utf-8">' +
        `<meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'unsafe-inline'; img-src data:; base-uri 'none'; form-action 'none'">` +
        '<style>body{display:flow-root;margin:0}</style>' + markup.innerHTML;
    }
  }

  // Show subtle horizontal scroll edge fades on wide tables; fade out cleanly at either end.
  function mountTableFades(body) {
    if (!body?.querySelectorAll) return;
    const EDGE = 2;
    for (const box of body.querySelectorAll(".lk-table-box")) {
      const wrap = box.querySelector(".lk-table-wrap");
      if (!wrap) continue;
      const update = () => {
        box.classList.toggle("more-right", wrap.scrollLeft + wrap.clientWidth < wrap.scrollWidth - EDGE);
        box.classList.toggle("more-left", wrap.scrollLeft > EDGE);
      };
      wrap.addEventListener("scroll", update, { passive: true });
      if (typeof globalThis.ResizeObserver === "function") {
        const ro = new globalThis.ResizeObserver(() => {
          if (!box.isConnected) { ro.disconnect(); return; }
          update();
        });
        ro.observe(wrap);
      }
      update();
    }
  }

  Object.assign(C, { xmlToSafeHTML, docTitle, docOutline, mountHTMLBlocks, mountTableFades });
})();
