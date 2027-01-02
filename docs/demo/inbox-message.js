(() => {
  const { esc, createRenderer } = window.duomuMarkdown;
  const tx = (k, zh, vars) => globalThis.DuomuI18n?.t(k, vars, zh) ?? (vars ? String(zh).replace(/\{(\w+)\}/g, (_, n) => vars[n] ?? "") : zh);
  const loc = () => globalThis.DuomuI18n?.locale?.() || "zh-CN";
  const dateFmtCache = new Map();
  let dateFmtTz = "";
  function getDateFmt(locale, key, opts) {
    const tz = `${new Date(Date.UTC(2026, 0, 1, 12)).getTimezoneOffset()}|${new Date(Date.UTC(2026, 6, 1, 12)).getTimezoneOffset()}|${new Date().getTimezoneOffset()}`;
    if (tz !== dateFmtTz) { dateFmtCache.clear(); dateFmtTz = tz; }
    const cacheKey = `${locale}|${key}`;
    let fmt = dateFmtCache.get(cacheKey);
    if (!fmt) {
      fmt = new Intl.DateTimeFormat(locale, opts);
      dateFmtCache.set(cacheKey, fmt);
    }
    return fmt;
  }
  const markdown = createRenderer({ externalContent: true, detectCodeLang: () => null });
  const marks = { bold: "strong", italic: "em", underline: "u", strike: "s" };
  const FAILED_POSTER_MAX = 256;
  const FAILED_POSTER_RETRY_MS = 60 * 1000;
  const FAILED_POSTER_LONG_MS = 30 * 60 * 1000;
  const PERMANENT_POSTER_STATUSES = new Set([403, 404, 410, 415]);
  const failedPosters = new Map();

  function pruneFailedPosters(now) {
    for (const [key, entry] of failedPosters) {
      if (now >= entry.until) failedPosters.delete(key);
    }
  }

  function isPosterFailed(url, now = Date.now()) {
    if (typeof url !== "string") return false;
    const entry = failedPosters.get(url);
    if (!entry) return false;
    if (now >= entry.until) {
      failedPosters.delete(url);
      return false;
    }
    return true;
  }

  function markPosterFailed(url, opts = {}) {
    if (typeof url !== "string" || !url.startsWith("/api/inbox/media?")) return;
    const now = typeof opts.now === "number" ? opts.now : Date.now();
    const permanent = PERMANENT_POSTER_STATUSES.has(opts.status);
    const ttl = permanent ? FAILED_POSTER_LONG_MS : FAILED_POSTER_RETRY_MS;
    failedPosters.delete(url);
    if (failedPosters.size >= FAILED_POSTER_MAX) pruneFailedPosters(now);
    while (failedPosters.size >= FAILED_POSTER_MAX) {
      failedPosters.delete(failedPosters.keys().next().value);
    }
    failedPosters.set(url, { until: now + ttl, permanent });
  }

  function clearTransientPosterFailures() {
    for (const [key, entry] of failedPosters) {
      if (!entry.permanent) failedPosters.delete(key);
    }
  }

  window.addEventListener?.("online", clearTransientPosterFailures);

  function httpURL(value) {
    if (typeof value !== "string" || !/^https?:\/\//i.test(value) || /[\x00-\x20\x7f]/.test(value)) return "";
    try {
      const u = new URL(value);
      return !u.username && !u.password ? u.href : "";
    } catch {
      return "";
    }
  }

  const external = (url, body, cls = "") =>
    `<a class="${cls}" href="${esc(url)}" target="_blank" rel="noopener noreferrer">${body}</a>`;

  function plainText(value, { email = false, linkClass = "url" } = {}) {
    const text = String(value ?? "");
    let out = "", start = 0;
    const web = /(?<![\w/])https?:\/\/[^\x00-\x20<>"`\x7f-\uffff]+/gi;
    const address = /(?<![\w.%+@/-])[a-z0-9_%+-]+(?:\.[a-z0-9_%+-]+)*@(?:[a-z0-9](?:[a-z0-9-]*[a-z0-9])?\.)+[a-z]{2,}(?![\w@-])/gi;
    const links = email ? new RegExp(web.source + "|" + address.source, "gi") : web;
    for (const m of text.matchAll(links)) {
      let label = m[0];
      while (/[.,;:!?']$/.test(label) ||
          (label.endsWith(")") && label.split(")").length > label.split("(").length) ||
          (label.endsWith("]") && label.split("]").length > label.split("[").length)) {
        label = label.slice(0, -1);
      }
      const url = /^https?:/i.test(label) ? httpURL(label) :
        "mailto:" + encodeURIComponent(label).replace("%40", "@");
      if (!url) continue;
      out += esc(text.slice(start, m.index)) + external(url, esc(label), linkClass);
      start = m.index + label.length;
    }
    return out + esc(text.slice(start));
  }

  function fmtBytes(raw) {
    const bytes = Number(raw);
    if (!(bytes > 0 && Number.isFinite(bytes))) return "";
    return bytes >= 1048576 ? `${(bytes / 1048576).toFixed(1)} MB` : bytes >= 1024 ? `${(bytes / 1024).toFixed(1)} KB` : `${bytes} B`;
  }

  function fmtDuration(raw) {
    const sec = Math.round((Number(raw) || 0) / 1000);
    if (!Number.isFinite(sec) || sec <= 0) return "";
    const h = Math.floor(sec / 3600), m = Math.floor((sec % 3600) / 60), s = sec % 60;
    const pad = (v) => String(v).padStart(2, "0");
    return h > 0 ? `${h}:${pad(m)}:${pad(s)}` : `${m}:${pad(s)}`;
  }

  function fileIconName(name, mime = "") {
    const lower = String(name || "").toLowerCase();
    const m = String(mime || "").toLowerCase();
    if (m.startsWith("video/") || /\.(mp4|webm|mov|m4v|ogv|mkv)$/i.test(lower)) return "video";
    if (m.startsWith("audio/") || /\.(mp3|wav|m4a|ogg|opus|aac|flac|weba)$/i.test(lower)) return "volume-2";
    if (m.startsWith("image/") || /\.(png|jpe?g|gif|webp|svg|bmp|ico)$/i.test(lower)) return "image";
    if (/\.(xlsx|xls|csv|tsv)$/i.test(lower)) return "table-2";
    if (/\.(pptx|ppt)$/i.test(lower)) return "presentation";
    if (/\.(zip|tar|gz|tgz|7z|rar)$/i.test(lower)) return "archive";
    if (/\.(js|mjs|cjs|ts|tsx|jsx|py|go|rs|java|c|cpp|h|hpp|json|yaml|yml|toml|sh|bash|zsh|html|htm|css|sql|xml|rb|php|swift|kt)$/i.test(lower)) return "file-code";
    return "file-text";
  }

  function mediaDownloadLink(url, name) {
    const dl = `${url}${url.includes("?") ? "&" : "?"}download=1`;
    const label = esc(tx("im.downloadNamed", "下载 {name}", { name }));
    return `<a class="im-file-dl" href="${esc(dl)}" download="${esc(name)}" aria-label="${label}" data-tip="${esc(tx("im.downloadFile", "下载文件"))}">${window.duomuIcons.svg("download")}</a>`;
  }

  function media(n) {
    const rawURL = typeof n.url === "string" && n.url.startsWith("/api/inbox/media?") ? n.url : "";
    const url = rawURL ? esc(rawURL) : "";
    if (n.kind === "image") {
      const alt = esc(n.text || tx("im.imageAlt", "飞书图片"));
      const cls = n.tone === "sticker" ? "im-image im-sticker" : "im-image";
      if (!url) return `<span class="im-note">${tx("im.imageMissing", "图片暂不可用 · 飞书未提供图片资源")}</span>`;
      return `<figure class="im-figure"><img class="${cls}" src="${url}" alt="${alt}" loading="lazy" decoding="async">
        <figcaption class="im-note" hidden>${tx("im.imageFail", '图片暂不可用 · <a href="{url}" target="_blank" rel="noopener noreferrer">查看原因</a>', { url })}</figcaption></figure>`;
    }
    const size = fmtBytes(n.tone);
    const dur = fmtDuration(n.value);
    const mime = String(n.meta || "");
    if (n.kind === "video") {
      const rawName = n.text || tx("im.videoAlt", "飞书视频");
      const name = esc(rawName);
      const posterNode = Array.isArray(n.children) ? n.children.find((c) => c?.kind === "image" && typeof c.url === "string" && c.url.startsWith("/api/inbox/media?")) : null;
      const rawPoster = posterNode ? posterNode.url : "";
      const poster = rawPoster && !isPosterFailed(rawPoster) ? rawPoster : "";
      const meta = [dur, size].filter(Boolean).join(" · ");
      if (!rawURL) {
        return `<span class="im-file">${window.duomuIcons.svg("video")}<span><strong>${name}</strong><small>${esc(meta || tx("im.videoUnavail", "视频暂不可用"))}</small></span></span>`;
      }
      const attrs = `data-inbox-preview data-preview-url="${url}" data-preview-name="${name}" data-preview-kind="video" data-preview-size="${esc(String(n.tone || ""))}" data-preview-mime="${esc(mime)}" data-preview-duration="${esc(String(n.value || ""))}"${poster ? ` data-preview-poster="${esc(poster)}"` : ""}`;
      const stage = poster
        ? `<span class="im-video-stage"><img class="im-video-poster" src="${esc(poster)}" alt="" loading="lazy" decoding="async"><span class="im-video-play" aria-hidden="true">${window.duomuIcons.svg("play")}</span>${dur ? `<span class="im-video-dur">${esc(dur)}</span>` : ""}</span>`
        : `<span class="im-video-stage no-poster"><span class="im-video-play" aria-hidden="true">${window.duomuIcons.svg("play")}</span>${dur ? `<span class="im-video-dur">${esc(dur)}</span>` : ""}</span>`;
      return `<div class="im-video-card"><button type="button" class="im-video-btn${poster ? "" : " no-poster"}" ${attrs} aria-label="${esc(tx("im.playVideo", "播放视频 {name}", { name: rawName }))}">${stage}</button><div class="im-video-foot"><span class="im-video-info"><strong>${name}</strong><small>${esc(meta || tx("im.previewVideo", "点击播放"))}</small></span>${mediaDownloadLink(rawURL, rawName)}</div></div>`;
    }
    if (n.kind === "audio") {
      const rawName = n.text || tx("im.audioAlt", "语音消息");
      const name = esc(rawName);
      const noteNode = Array.isArray(n.children) ? n.children.find((c) => c?.kind === "note" && c.text) : null;
      const transcript = noteNode ? String(noteNode.text) : "";
      const meta = [dur, size].filter(Boolean).join(" · ");
      const icon = window.duomuIcons.svg("volume-2");
      const inner = `${icon}<span><strong>${name}</strong><small>${esc(meta || (rawURL ? tx("im.playAudio", "点击播放") : tx("im.audioUnavail", "语音暂不可用")))}</small></span>`;
      const transcriptHTML = transcript ? `<p class="im-audio-transcript">${esc(transcript)}</p>` : "";
      if (!rawURL) return `<div class="im-audio-block"><span class="im-file">${inner}</span>${transcriptHTML}</div>`;
      const attrs = `data-inbox-preview data-preview-url="${url}" data-preview-name="${name}" data-preview-kind="audio" data-preview-size="${esc(String(n.tone || ""))}" data-preview-mime="${esc(mime)}" data-preview-duration="${esc(String(n.value || ""))}"${transcript ? ` data-preview-transcript="${esc(transcript)}"` : ""}`;
      return `<div class="im-audio-block"><div class="im-file-row"><button type="button" class="im-file im-file-preview" ${attrs}>${inner}</button>${mediaDownloadLink(rawURL, rawName)}</div>${transcriptHTML}</div>`;
    }
    const rawName = n.text || tx("im.fileAlt", "飞书文件");
    const name = esc(rawName);
    const icon = window.duomuIcons.svg(fileIconName(rawName, mime));
    const inner = `${icon}<span><strong>${name}</strong><small>${esc(size || (rawURL ? tx("im.previewFile", "点击预览") : tx("im.fileUnavail", "文件暂不可用")))}</small></span>`;
    if (!rawURL) return `<span class="im-file">${inner}</span>`;
    const attrs = `data-inbox-preview data-preview-url="${url}" data-preview-name="${name}" data-preview-kind="file" data-preview-size="${esc(String(n.tone || ""))}" data-preview-mime="${esc(mime)}"`;
    return `<div class="im-file-row"><button type="button" class="im-file im-file-preview" ${attrs}>${inner}</button>${mediaDownloadLink(rawURL, rawName)}</div>`;
  }

  const LINK_TYPES = {
    doc: [null, "info"],
    docs: [null, "info"],
    docx: [null, "info"],
    sheet: [null, "ok"],
    sheets: [null, "ok"],
    bitable: [null, "ok"],
    base: [null, "ok"],
    wiki: [null, "info"],
    slides: [null, "attn"],
    mindnote: [null, "attn"],
    mindnotes: [null, "attn"],
    file: [null, "muted"],
    pages: [null, "info"],
    folder: ["folder", "muted"],
    minutes: ["video", "info"],
    board: [null, "attn"],
    "meego-issue": ["bug", "danger"],
    "meego-story": ["clipboard-list", "info"],
    "meego-view": ["layout-dashboard", "info"],
    meego: ["clipboard-list", "info"],
  };

  function linkUpdated(iso) {
    if (!iso) return null;
    const d = new Date(iso);
    if (!Number.isFinite(+d)) return null;
    const now = new Date();
    const sameYear = d.getFullYear() === now.getFullYear();
    const shortOpts = sameYear
      ? { month: "numeric", day: "numeric", hour: "2-digit", minute: "2-digit", hourCycle: "h23" }
      : { year: "numeric", month: "numeric", day: "numeric" };
    const fullOpts = { year: "numeric", month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit", hourCycle: "h23" };
    const locale = loc();
    const short = getDateFmt(locale, sameYear ? "linkShort" : "linkYear", shortOpts).format(d);
    const full = getDateFmt(locale, "linkFull", fullOpts).format(d);
    const label = tx("im.updatedAt", "更新于 {time}", { time: full });
    return { short, full, label };
  }

  function linkTags(options, inline = false) {
    const list = (Array.isArray(options) ? options : []).filter((o) => o && o.text);
    if (!list.length) return "";
    return list.slice(0, 3).map((o) => {
      const tone = /^(info|ok|attn|danger|muted)$/.test(o.value || "") ? o.value : "muted";
      return `<span class="im-link-tag${inline ? " inline" : ""}" data-tone="${tone}">${esc(o.text)}</span>`;
    }).join("");
  }

  function renderRichLink(n, inner) {
    const url = httpURL(n.url);
    if (!url) return inner;
    const spec = Object.hasOwn(LINK_TYPES, n.tone) ? LINK_TYPES[n.tone] : null;
    if (!spec) return external(url, inner || esc(url));
    const [icoName, accent] = spec;
    const ico = icoName ? window.duomuIcons?.svg(icoName) || "" : window.duomuLarkDocIcons.svg(n.tone);
    const isMeego = String(n.tone || "").startsWith("meego");
    const prefix = isMeego && n.name ? `<span class="im-rich-link-kind">[${esc(n.name)}]</span> ` : "";
    const tags = linkTags(n.options, true);
    const body = `<span class="im-rich-link-ico" data-accent="${accent}">${ico}</span>${prefix}<span class="im-rich-link-text">${inner || esc(url)}</span>${tags}`;
    return external(url, body, "im-rich-link");
  }

  // The card's inside; chat artifact cards (app-lark-artifact-core.js) wrap it in their own link.
  function linkCardBody(n) {
    const url = httpURL(n.url);
    const spec = Object.hasOwn(LINK_TYPES, n.tone) ? LINK_TYPES[n.tone] : ["globe", "info"];
    const [icoName, accent] = spec;
    const ico = icoName ? window.duomuIcons?.svg(icoName) || "" : window.duomuLarkDocIcons.svg(n.tone);
    const extIco = window.duomuIcons?.svg ? `<span class="im-link-ext" aria-hidden="true">${window.duomuIcons.svg("external-link")}</span>` : "";
    const title = esc(n.text || n.name || url || tx("im.link", "链接"));
    const updated = linkUpdated(n.updated_at);
    const metaSegs = [];
    if (n.name) metaSegs.push(`<span class="im-link-seg im-link-type">${esc(n.name)}</span>`);
    if (n.meta) metaSegs.push(`<span class="im-link-seg im-link-author" title="${esc(n.meta)}">${esc(n.meta)}</span>`);
    if (updated) {
      metaSegs.push(`<time class="im-link-seg im-link-time" datetime="${esc(n.updated_at)}" title="${esc(updated.label)}" aria-label="${esc(updated.label)}"><span class="visually-hidden">${esc(updated.label)}</span><span class="im-link-time-text" aria-hidden="true">${esc(updated.short)}</span></time>`);
    }
    const infoHTML = metaSegs.join('<span class="im-link-sep" aria-hidden="true">·</span>');
    const tags = linkTags(n.options, false);
    const meta = infoHTML || tags
      ? `<span class="im-link-meta${tags ? " has-tags" : ""}">${tags && infoHTML ? `<span class="im-link-info">${infoHTML}</span>` : infoHTML}${tags}</span>`
      : "";
    return `<span class="im-link-ico" data-accent="${accent}">${ico}</span><span class="im-link-body"><strong class="im-link-title">${title}</strong>${meta}</span>${url ? extIco : ""}`;
  }

  function renderLinkCard(n) {
    const url = httpURL(n.url);
    const inner = linkCardBody(n);
    return url ? external(url, inner, "im-link-card") : `<span class="im-link-card">${inner}</span>`;
  }

  const containers = {
    group: ["div", "im-group"], columns: ["div", "im-columns"], fields: ["div", "im-fields"],
    actions: ["div", "im-actions"], note: ["div", "im-note"], paragraph: ["p", ""],
    quote: ["blockquote", ""], code: ["code", ""], heading: ["h4", ""],
    list: ["ul", ""], ordered: ["ol", ""], item: ["li", ""],
    row: ["tr", ""], cell: ["td", ""],
  };

  function cardColor(value) {
    const match = /^(red|orange|yellow|green|lime|turquoise|cyan|blue|wathet|indigo|purple|violet|carmine|grey|gray|neutral)(?:-\d{2,3})?$/.exec(value || "");
    if (!match) return "";
    const aliases = { lime: "green", cyan: "turquoise", wathet: "blue", violet: "purple", carmine: "red", gray: "grey", neutral: "grey" };
    return aliases[match[1]] || match[1];
  }

  function panelAttrs(n) {
    const background = cardColor(n.background);
    const border = n.border && (cardColor(n.border) || "grey");
    const layout = /^(stretch|flow|auto|weighted|horizontal|left|follow_text)$/.test(n.layout) ? n.layout : "";
    const style = [
      background && `--im-background:var(--im-color-${background})`,
      border && `--im-border:var(--im-color-${border})`,
      Number.isInteger(n.weight) && n.weight > 0 && n.weight <= 20 && `--im-weight:${n.weight}`,
    ].filter(Boolean).join(";");
    return (background ? ' data-im-background' : "") + (border ? ' data-im-border' : "") +
      (layout ? ` data-im-layout="${layout}"` : "") + (style ? ` style="${style}"` : "");
  }

  const controlNote = (control) => `<span class="im-disabled-control">${control}<small>${tx("im.useFeishu", "需在飞书中操作")}</small></span>`;

  function confirmAttrs(n) {
    return n.confirm_title || n.confirm_text
      ? ` data-im-confirm-title="${esc(n.confirm_title || tx("im.confirmAction", "确认操作"))}" data-im-confirm-text="${esc(n.confirm_text)}"`
      : "";
  }

  function actionAttrs(n, kind = "card") {
    if (!n.action || !n.sig || n.disabled) return "";
    return ` data-im-act="${esc(kind)}" data-im-id="${esc(n.action)}" data-im-sig="${esc(n.sig)}"` +
      (n.name ? ` data-im-name="${esc(n.name)}"` : "") +
      (n.value ? ` data-im-val="${esc(n.value)}"` : "") + confirmAttrs(n);
  }

  function renderSelect(n) {
    const opts = Array.isArray(n.options) ? n.options : [];
    const ph = esc(n.placeholder || (n.tone === "person" ? tx("im.pickMember", "选择成员") : tx("im.pickOption", "请选择")));
    const act = actionAttrs(n);
    const disabled = n.disabled || (!act && !n.name) ? " disabled" : "";
    const nameAttr = n.name ? ` name="${esc(n.name)}"` : "";
    const cur = String(n.value || "");
    const hasCur = cur && opts.some((o) => String(o?.value ?? "") === cur);
    const items = [
      `<option value=""${hasCur ? "" : " selected"} disabled>${ph}</option>`,
      ...opts.map((o) => {
        const v = String(o?.value ?? ""), l = esc(o?.text || v);
        return `<option value="${esc(v)}"${v === cur && hasCur ? " selected" : ""}${o?.disabled ? " disabled" : ""}>${l}</option>`;
      }),
    ].join("");
    const title = n.tone === "person" ? ` title="${esc(tx("im.pickMemberFeishu", "选人组件请在飞书中使用"))}"` : "";
    const select = `<select class="im-select"${act}${nameAttr}${disabled}${title} aria-label="${ph}">${items}</select>`;
    return disabled ? controlNote(select) : select;
  }

  function renderOverflow(n) {
    const opts = (Array.isArray(n.options) ? n.options : []).filter((o) => o && (o.text || o.value));
    if (!opts.length) return "";
    const anyLive = !n.disabled && opts.some((o) => !o.disabled && (httpURL(o.url) || (o.action && o.sig)));
    const items = [
      `<option value="" selected disabled>${tx("im.moreActions", "更多操作…")}</option>`,
      ...opts.map((o, i) => {
        const u = httpURL(o.url);
        const label = esc(o.text || o.value);
        if (!o.disabled && u) return `<option value="${i}" data-url="${esc(u)}">${label}</option>`;
        if (!o.disabled && o.action && o.sig) {
          return `<option value="${i}" data-im-id="${esc(o.action)}" data-im-sig="${esc(o.sig)}" data-im-val="${esc(o.value || "")}">${label}</option>`;
        }
        return `<option value="${i}" disabled>${label}</option>`;
      }),
    ].join("");
    const menu = `<select class="im-select im-overflow"${anyLive ? confirmAttrs(n) : " disabled"} aria-label="${esc(tx("im.moreActionsAria", "更多操作"))}">${items}</select>`;
    return anyLive ? menu : controlNote(menu);
  }

  function renderPicker(n) {
    const type = n.kind === "time" ? "time" : n.kind === "datetime" ? "datetime-local" : "date";
    const act = actionAttrs(n);
    const disabled = n.disabled || (!act && !n.name) ? " disabled" : "";
    const nameAttr = n.name ? ` name="${esc(n.name)}"` : "";
    const val = n.kind === "datetime" ? String(n.value || "").replace(" ", "T").slice(0, 16) : String(n.value || "");
    const ph = esc(n.placeholder || (type === "time" ? tx("im.pickTime", "选择时间") : type === "datetime-local" ? tx("im.pickDateTime", "选择日期时间") : tx("im.pickDate", "选择日期")));
    return `<input type="${type}" class="im-picker" value="${esc(val)}"${act}${nameAttr}${disabled} aria-label="${ph}"${disabled ? ` title="${esc(tx("im.useInFeishu", "在飞书中使用此操作"))}"` : ""}>`;
  }

  function mention(label, self) {
    const body = self ? tx("im.atYou", "@你") : (label.startsWith("@") ? "" : "@") + label;
    return `<span class="im-mention"${self ? ' data-self' : ""}>${body}</span>`;
  }

  function hasNestedControls(values, depth = 0, linkify = false) {
    if (depth > 20) return true;
    return (Array.isArray(values) ? values : []).slice(0, 400).some((n) => n && (
      ["link", "link-card", "button", "select", "overflow", "date", "time", "datetime", "input", "form", "disclosure", "panel", "file"].includes(n.kind) ||
      (n.kind === "markdown" && (/https?:\/\//i.test(n.text || "") || /\]\([^)]+\)/.test(n.text || ""))) ||
      (linkify && n.kind === "text" && /https?:\/\//i.test(n.text || "")) ||
      hasNestedControls(n.children, depth + 1, linkify)
    ));
  }

  function* visibleTextChunks(values, depth = 0) {
    if (depth > 20) return;
    for (const n of (Array.isArray(values) ? values : []).slice(0, 400)) {
      if (!n || ["image", "file"].includes(n.kind)) continue;
      const own = n.kind === "markdown" ? String(n.text || "")
        .replace(/!\[([^\]]*)\]\([^)]+\)/g, "$1").replace(/\[([^\]]+)\]\([^)]+\)/g, "$1") : n.text || "";
      yield `${own} `;
      yield* visibleTextChunks(n.children, depth + 1);
      yield " ";
    }
  }

  function hasPanelText(values, depth) {
    for (const chunk of visibleTextChunks(values, depth)) {
      if (chunk.trim()) return true;
    }
    return false;
  }

  function nodes(values, depth = 0, linkify = false, lark, allowPanelActions = false) {
    if (!Array.isArray(values) || depth > 20) return "";
    return values.slice(0, 400).map((n) => {
      if (!n || typeof n.kind !== "string") return "";
      const value = n.text;
      const text = esc(value);
      const linkChildren = linkify && !["link", "code", "button"].includes(n.kind);
      const children = nodes(n.children, depth + 1, linkChildren, ["link", "code", "button"].includes(n.kind) ? undefined : lark, allowPanelActions);
      const inner = (n.kind === "text" ? window.duomuInboxEmoji.text(value, lark, linkify ? plainText : esc) : text) + children;
      if (Object.hasOwn(containers, n.kind)) {
        const [tag, cls] = containers[n.kind];
        const attrs = n.kind === "group" || n.kind === "columns" ? panelAttrs(n) : "";
        return `<${tag}${cls ? ` class="${cls}"` : ""}${attrs}>${inner}</${tag}>`;
      }
      switch (n.kind) {
        case "text":
          return String(n.tone || "").split(" ").reduce((body, mark) =>
            Object.hasOwn(marks, mark) ? `<${marks[mark]}>${body}</${marks[mark]}>` : body, inner);
        case "mention": return mention(inner, n.tone === "self");
        case "emoji": return window.duomuInboxEmoji.icon(value || tx("im.emoji", "表情"), n.url, lark);
        case "markdown": return `<div class="im-markdown">${markdown(n.text)}</div>`;
        case "field": return `<div class="im-field${n.tone === "short" ? " short" : ""}">${inner}</div>`;
        case "table": return `<div class="im-table"><table><tbody>${inner}</tbody></table></div>`;
        case "code-block": return `<pre><code>${text}</code></pre>`;
        case "rule": return "<hr>";
        case "link": return renderRichLink(n, inner);
        case "link-card": return renderLinkCard(n);
        case "disclosure": {
          const icon = window.duomuIcons.svg("chevron-down");
          const title = text || tx("im.details", "详情");
          const labels = n.expanded_title
            ? `<span class="im-collapsed-title">${title}</span><span class="im-expanded-title">${esc(n.expanded_title)}</span>`
            : `<span>${title}</span>`;
          return `<details class="im-disclosure"${panelAttrs(n)}${n.expanded ? " open" : ""}>
            <summary>${labels}${icon}</summary><div class="im-disclosure-body">${children}</div></details>`;
        }
        case "panel": {
          const url = httpURL(n.url), act = allowPanelActions ? actionAttrs(n) : "";
          const hasText = hasPanelText(n.children, depth + 1);
          // A whole-card overlay would swallow text selection and hide the
          // body from assistive tech. Reserve it for image-only panels; text
          // panels keep their content and use the explicit link/action below.
          if ((url || act) && !n.disabled && !hasText && !hasNestedControls(n.children, depth + 1, linkify)) {
            const label = tx(url ? "im.openLink" : "im.runAction", url ? "打开链接" : "执行操作");
            const target = url
              ? `<a class="im-panel-target" href="${esc(url)}" target="_blank" rel="noopener noreferrer" aria-label="${esc(label)}"></a>`
              : `<button type="button" class="im-panel-target"${act} aria-label="${esc(label)}"></button>`;
            return `<div class="im-panel"${panelAttrs(n)}><div class="im-panel-content" aria-hidden="true">${inner}</div>${target}</div>`;
          }
          const link = url && !n.disabled ? external(url, tx("im.openLink", "打开链接"), "im-panel-link") : "";
          const button = act ? `<button type="button" class="btn small im-action"${act}>${tx("im.runAction", "执行操作")}</button>` : "";
          return `<div class="im-panel"${panelAttrs(n)}>${inner}${link || button}</div>`;
        }
        case "image-grid": {
          const cols = /^(triple|trisect)$/.test(n.tone) ? 3 : 2;
          return `<div class="im-image-grid" data-columns="${cols}">${inner}</div>`;
        }
        case "button": {
          const url = httpURL(n.url), label = inner || tx("common.open", "打开");
          const tone = /^primary(?:_|$)/.test(n.tone) ? " primary" : /^danger(?:_|$)/.test(n.tone) ? " danger" : "";
          const cls = `btn small im-action${tone}${n.layout === "fill" ? " im-action-fill" : ""}`;
          if (url && !n.disabled) return external(url, label, cls);
          const act = actionAttrs(n);
          if (act) {
            const btype = n.name === "submit" ? "submit" : "button";
            return `<button type="${btype}" class="${cls}"${act}>${label}</button>`;
          }
          return controlNote(`<button type="button" class="${cls}" disabled>${label}</button>`);
        }
        case "select": return renderSelect(n);
        case "overflow": return renderOverflow(n);
        case "date":
        case "time":
        case "datetime": return renderPicker(n);
        case "input": {
          const ph = esc(n.placeholder || ""), val = esc(n.value || "");
          const nameAttr = n.name ? ` name="${esc(n.name)}"` : "";
          const lab = text ? `<span>${text}</span>` : "";
          return `<label class="im-field-input">${lab}<input type="text" class="im-input"${nameAttr} value="${val}" placeholder="${ph}"${n.disabled ? " disabled" : ""}></label>`;
        }
        case "form": return `<form class="im-form" data-im-form>${children}</form>`;
        case "image":
        case "video":
        case "audio":
        case "file": return media(n);
        default: return inner;
      }
    }).join("");
  }

  function eventTime(view) {
    if (!view.start) return "";
    const format = (value, allDay, withWeekday) => {
      if (allDay && /^\d{4}-\d{2}-\d{2}/.test(value)) return value.slice(0, 10);
      const date = new Date(value);
      if (!Number.isFinite(+date)) return "";
      const opts = withWeekday
        ? { month: "numeric", day: "numeric", weekday: "short", hour: "2-digit", minute: "2-digit", hourCycle: "h23" }
        : { month: "numeric", day: "numeric", hour: "2-digit", minute: "2-digit", hourCycle: "h23" };
      return getDateFmt(loc(), withWeekday ? "evWd" : "evPlain", opts).format(date);
    };
    const start = format(view.start, view.all_day, true);
    if (!start) return "";
    const sDate = new Date(view.start), eDate = view.end ? new Date(view.end) : null;
    const sameDay = eDate && Number.isFinite(+sDate) && Number.isFinite(+eDate) &&
      sDate.getFullYear() === eDate.getFullYear() && sDate.getMonth() === eDate.getMonth() && sDate.getDate() === eDate.getDate();
    const end = view.end
      ? (sameDay && !view.all_day
        ? getDateFmt(loc(), "evHHMM", { hour: "2-digit", minute: "2-digit", hourCycle: "h23" }).format(eDate)
        : format(view.end, view.all_day, false))
      : "";
    const clock = window.duomuIcons?.svg ? window.duomuIcons.svg("clock") : "";
    const conflict = view.conflict ? `<span class="im-conflict">${tx("im.conflict", "与已有日程冲突")}</span>` : "";
    return `<div class="im-event-row"><span class="im-event-time">${clock}<time datetime="${esc(view.start)}">${esc(start)}</time>${end && end !== start
      ? ` – <time datetime="${esc(view.end)}">${esc(end)}</time>` : ""}${view.all_day ? tx("im.allDay", " · 全天") : ""}</span>${conflict}</div>`;
  }

  const rsvpOpts = () => [["accept", tx("im.rsvpAccept", "接受")], ["decline", tx("im.rsvpDecline", "拒绝")], ["tentative", tx("im.rsvpTentative", "待定")]];

  function calendarFooter(view) {
    const st = String(view.status || "");
    if (st === "cancelled" || st === "removed") {
      return `<div class="im-cal-foot"><span class="im-note">${tx("im.eventCancelled", "日程已取消")}</span></div>`;
    }
    const interactive = !!(view.action && view.sig);
    const optsList = rsvpOpts(), rsvpLabels = Object.fromEntries(optsList);
    if (Object.hasOwn(rsvpLabels, st)) {
      if (!interactive) {
        return `<div class="im-cal-foot"><span class="im-rsvp-lab">${tx("im.rsvpDone", "已回复")}</span><span class="im-rsvp-val">${rsvpLabels[st]}</span></div>`;
      }
      const opts = optsList.map(([v, l]) => `<option value="${v}"${v === st ? " selected" : ""}>${l}</option>`).join("");
      return `<div class="im-cal-foot"><span class="im-rsvp-lab">${tx("im.rsvpDone", "已回复")}</span><select class="im-select im-rsvp-select" data-pick="compact" data-im-act="calendar" data-im-id="${esc(view.action)}" data-im-sig="${esc(view.sig)}" aria-label="${esc(tx("im.rsvpChangeAria", "修改日程回复"))}">${opts}</select></div>`;
    }
    if (!interactive) return "";
    const btns = optsList.map(([v, l]) =>
      `<button type="button" class="btn small im-action${v === "accept" ? " primary" : ""}" data-im-act="calendar" data-im-id="${esc(view.action)}" data-im-sig="${esc(view.sig)}" data-im-val="${v}">${l}</button>`
    ).join("");
    return `<div class="im-cal-foot"><div class="im-actions">${btns}</div></div>`;
  }

  function forwardOrigin(entry, prefix = tx("im.forwardedFrom", "转发自 ")) {
    const name = entry?.sender_name || "";
    const url = typeof entry?.sender_avatar === "string" && entry.sender_avatar.startsWith("/api/inbox/avatar?") ? entry.sender_avatar : "";
    const avatar = esc([...name][0] || "") + (url ? `<img class="inbox-pic" src="${esc(url)}" alt="">` : "");
    return name || url ? `<span class="im-forward-origin"><span class="im-forward-avatar" aria-hidden="true">${avatar}</span><span>${prefix}<b>${esc(name || tx("im.origAuthor", "原作者"))}</b></span></span>` : "";
  }

  function forwardView(view, detail = false, lark) {
    const { type, count, entries } = view.forward;
    const topic = type === "topic", records = type === "messages";
    const items = entries || [];
    const first = items[0];
    const compact = (s) => s.replace(/\s+/g, " ");
    const excerpt = (s) => compact(String(s || "")).trim();
    const summaryHTML = (s) => window.duomuInboxEmoji.text(String(s || "").trim(), lark, (chunk) => esc(compact(chunk)));
    const introLine = String(first?.text || "").split(/\r?\n/).map(excerpt).find(Boolean) || "";
    const intro = [...introLine.replace(/^[，,：:]+\s*/, "")];
    const topicTitle = intro.length > 28 ? intro.slice(0, 28).join("") + "…" : intro.join("");
    const title = view.title || (topic ? topicTitle : view.subtitle);
    const label = topic ? tx("lark.topicFallback", "话题") : records ? tx("im.fwdHistory", "消息记录") : tx("im.fwdMerged", "合并转发");
    const action = topic ? tx("im.fwdViewTopic", "查看话题详情") : records ? tx("im.fwdViewHistory", "查看消息记录") : tx("im.fwdViewDetail", "查看转发详情");
    const total = Math.max(count || 0, items.length);
    const amount = tx("im.fwdCount", "{n} 条内容", { n: total });
    const origin = topic ? forwardOrigin(first) : "";
    const heading = title ? `<strong class="im-forward-title">${window.duomuInboxEmoji.text(title, lark)}</strong>` : "";
    if (detail) {
      return `<header class="im-forward-head"><h2>${topic ? tx("lark.topicDetailAria", "话题详情") : records ? tx("im.fwdHistoryTitle", "合并转发记录") : tx("lark.forwardDetailAria", "合并转发详情")}</h2>
        <button type="button" class="icon-btn" data-lark-forward-close aria-label="${esc(tx("im.closeDetail", "关闭详情"))}" data-tip="${esc(tx("im.closeDetail", "关闭详情"))}">${window.duomuIcons.svg("x")}</button></header>
        <div class="im-forward-detail-body">${origin}<p class="im-forward-meta">${view.subtitle ? window.duomuInboxEmoji.text(view.subtitle, lark) + " · " : ""}${amount}</p>
          ${items.map((item, index) => `<article class="im-forward-entry">${topic && !index ? heading : forwardOrigin(item, "")}
            <small>${topic && !index ? tx("im.topicFirst", "话题首条") : tx("im.msgIndex", "消息 {n}", { n: index + 1 })}</small>${item.view ? render(item.view, { lark }) : `<p>${window.duomuInboxEmoji.text(item.text, lark)}</p>`}</article>`).join("")}
          ${total > items.length ? `<p class="im-forward-meta">${tx("im.shownCount", "已显示 {n} 条内容", { n: items.length })}</p>` : ""}</div>`;
    }
    return `<button type="button" class="im-forward" data-lark-forward-view aria-haspopup="dialog">
      <span class="im-forward-body"><span class="im-forward-label"><strong>${label}</strong><span>${amount}</span></span>
        ${origin}${heading}<span class="im-forward-summary">${items.slice(0, 3).map((item) =>
          `<span>${!topic && item.sender_name ? esc(item.sender_name) + "：" : ""}${summaryHTML(item.text)}</span>`).join("")}</span>
      </span><span class="im-forward-foot"><span>${action}</span><span aria-hidden="true">›</span></span>
    </button>`;
  }

  function render(view, ctx = {}) {
    if (view.kind === "forward" && view.forward) return forwardView(view, false, ctx.lark);
    const body = nodes(view.nodes, 0, view.kind === "post", ctx.lark, view.kind === "card" && !!(ctx.convId && ctx.msgId));
    if (view.kind === "system") return `<div class="im-system">${body}</div>`;
    if (view.kind === "media") return `<div class="im-content im-attachments">${body}</div>`;
    const isCard = view.kind === "card", isEvent = view.kind === "calendar";
    const tone = cardColor(view.tone) || "blue";
    const title = window.duomuInboxEmoji.text(view.title || (isEvent ? tx("im.event", "日程") : isCard && !body ? tx("im.feishuCard", "飞书卡片") : ""), ctx.lark);
    const url = httpURL(view.url);
    const header = title || view.subtitle ? `<header class="im-heading"><strong>${url && title ? external(url, title) : title}</strong>${
      view.subtitle ? `<span>${esc(view.subtitle)}</span>` : ""}</header>` : "";
    const time = isEvent ? eventTime(view) : "";
    const foot = isEvent ? calendarFooter(view) : "";
    const cls = isCard ? "im-card" : isEvent ? "im-card im-calendar" : "im-post";
    const attrs = (isCard || isEvent) && ctx.convId && ctx.msgId
      ? ` data-im-conv="${esc(ctx.convId)}" data-im-msg="${esc(ctx.msgId)}"` : "";
    return `<div class="im-content ${cls}" data-tone="${tone}"${attrs}>${header}${body || time || foot
      ? `<div class="im-body">${time}${body}${foot}</div>` : ""}</div>`;
  }

  // Older hub rows may contain a serialized payload clipped halfway through.
  const legacyPreview = (text) => String(text || "").replace(
    /^(.*?\[(?:日历|分享日程|卡片|飞书消息)\])\s+[\[{].*$/s, "$1",
  );
  window.duomuInboxMessage = { render, plainText, legacyPreview, forwardView, mention, linkCardBody, isPosterFailed, markPosterFailed, clearTransientPosterFailures };
})();
