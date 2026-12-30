duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get updateFeedbackVersion() { return updateFeedbackVersion; },
    get thumbKey() { return thumbKey; },
    get thumbs() { return thumbs; },
    get thumbMeta() { return thumbMeta; },
    get thumbBtn() { return thumbBtn; },
    get withImages() { return withImages; },
    get IMG_CACHE() { return IMG_CACHE; },
    get IMG_FIXED() { return IMG_FIXED; },
    get showThumb() { return showThumb; },
    get loadThumbs() { return loadThumbs; },
    get seedImage() { return seedImage; },
    get quoteLine() { return quoteLine; },
    get ICON_QUOTE() { return ICON_QUOTE; },
    get shareCardAct() { return shareCardAct; },
    get sideMsgActs() { return sideMsgActs; },
    get talkHTML() { return talkHTML; },
    get copyText() { return copyText; },
    get syncExpandedMsgActs() { return syncExpandedMsgActs; },
    get clearExpandedMsgActs() { return clearExpandedMsgActs; },
  };

  function updateFeedbackVersion(file, latest) {
    const key = shared.fileQuotes.fileKey(file);
    let notify = false;
    for (const { form, draft } of (0, shared.quoteDrafts)()) {
      let updated = false;
      for (const q of draft.quotes) {
        if (q.kind || shared.fileQuotes.fileKey(q) !== key || (q.latest || q.version) === latest) continue;
        q.latest = latest;
        updated = true;
      }
      if (updated && form._refreshQuotes(draft) && form.getClientRects().length) {
        notify ||= draft.quotes.some((q) => shared.fileQuotes.fileKey(q) === key && q.version !== latest);
      }
    }
    if (notify) (0, shared.toast)(globalThis.DuomuI18n?.t("qt.fileUpdated", { name: file.path.split("/").pop() }) ?? `${file.path.split("/").pop()} 在你引用后更新了，引用里仍是你看到的那版`, "attn");
  }
  let feedbackChecking = false;
  async function refreshFeedback() {
    if (feedbackChecking || document.hidden || (0, shared.$)("#app").hidden) return;
    const files = new Map();
    for (const { draft } of (0, shared.quoteDrafts)()) {
      for (const q of draft.quotes) if (!q.kind) files.set(shared.fileQuotes.fileKey(q), q); // files only
    }
    feedbackChecking = true;
    try {
      await Promise.all([...files.values()].map(async (q) => {
        try {
          const result = await (0, shared.fetchFile)(q.path, q.machine, { signal: AbortSignal.timeout(5000), versionOnly: true });
          if (result) updateFeedbackVersion(q, result.version);
        } catch (err) { console.debug("检查引用版本：", err.message); }
      }));
    } finally { feedbackChecking = false; }
  }
  setInterval(refreshFeedback, 15000);
  document.addEventListener("visibilitychange", refreshFeedback);
  addEventListener("resize", shared.drawFeedback);

  (0, shared.$)("#fv-dl")?.addEventListener("click", () => (0, shared.downloadCurFile)(shared.fvCur));
  (0, shared.$)("#rv-dl")?.addEventListener("click", () => (0, shared.downloadCurFile)(shared.rvCur));
  (0, shared.$)("#rv-home")?.addEventListener("click", (ev) => {
    if (ev.button !== 0 || ev.metaKey || ev.ctrlKey || ev.shiftKey || ev.altKey) return;
    if (shared.navCur > 0) {
      ev.preventDefault();
      (0, shared.goBack)();
    }
  });
  // Images a message carries ("[image:~/.duomu/images/….png]", legacy
  // "[image:~/.collie/images/….png]", or custom DUOMU_HOME/COLLIE_HOME
  // ".../images/<hash>.<ext>" saved from the agent's transcript on its
  // computer) show as thumbnails; tap for the lightbox.
  const IMG_TOKEN = /\[image:((?:~\/|\/)(?:[^\[\]\r\n<>"'&]*\/)?images\/[0-9a-f]+\.(?:png|jpe?g|gif|webp|svg))\]\n?/gi;
  // File preview images belong to one machine. Chat paths keep their existing lookup.
  const thumbKey = (path, machine) => machine === undefined ? path : JSON.stringify([machine, path]);
  const thumbs = new Map();    // key -> object URL, kept so redraws don't refetch
  const thumbMeta = new Map(); // key -> { size, machine, path, thumb }
  const IMG_RUN = /(?:\[image:(?:~\/|\/)(?:[^\[\]\r\n<>"'&]*\/)?images\/[0-9a-f]+\.(?:png|jpe?g|gif|webp|svg)\]\n?)+/gi;
  const thumbBtn = (p) => `<button type="button" class="thumb" data-img="${(0, shared.esc)(p)}" aria-label="${(0, shared.esc)(globalThis.DuomuI18n?.t("reader.viewImage", { name: p.split("/").pop() || (globalThis.DuomuI18n?.t("msg.imageFallback") ?? "图片") }) ?? ("查看大图 " + (p.split("/").pop() || "图片")))}"><img alt=""${thumbs.get(p) ? ` src="${thumbs.get(p)}"` : ""}></button>`;
  const withImages = (html) => html.includes("[image:") ? html.replace(IMG_RUN, (run) => `<span class="thumbs">${run.replace(IMG_TOKEN, (_, p) => thumbBtn(p))}</span>`) : html;
  // Thumbnails are also kept in Cache Storage, so a reopened app shows them
  // without asking any computer. Files Duomu names itself (pictures saved from
  // a transcript, uploads) never change; any other path is asked again after
  // the kept copy shows. Signing out drops the cache with the other collie-*.
  const IMG_CACHE = "duomu-img", IMG_CACHE_MAX = 400, IMG_KEEP_MAX = 5 << 20, IMG_TRIM_EVERY = 20;
  let imgPuts = IMG_TRIM_EVERY - 1; // trim on the first put, then every 20th
  const IMG_FIXED = /\/(?:\.duomu|\.collie)\/(?:images|uploads)\//;
  const imgKey = (p) => "/__img?p=" + encodeURIComponent(p);
  const imgCache = () => (window.caches ? caches.open(IMG_CACHE) : Promise.reject(new Error("no Cache Storage")));
  async function keptImage(path, key) {
    try {
      const res = await (await imgCache()).match(imgKey(key));
      if (!res) return null;
      const h = res.headers;
      return { blob: await res.blob(), size: +h.get("X-File-Size") || 0, machine: h.get("X-File-Machine") || "",
        path: h.get("X-File-Path") || path, thumb: h.get("X-File-Thumb") === "1" };
    } catch (err) { console.warn("kept image:", err); return null; }
  }
  async function keepImage(key, f) {
    if (f.blob.size > IMG_KEEP_MAX) return;
    try {
      const c = await imgCache();
      await c.put(imgKey(key), new Response(f.blob, { headers: { "Content-Type": (0, shared.imgMime)(f.path), "X-File-Size": String(f.size),
        "X-File-Machine": f.machine || "", "X-File-Path": f.path || "", "X-File-Thumb": f.thumb ? "1" : "" } }));
      if (++imgPuts % IMG_TRIM_EVERY) return;
      const ks = await c.keys();
      for (const k of ks.slice(0, Math.max(0, ks.length - IMG_CACHE_MAX))) await c.delete(k);
    } catch (err) { console.warn("keep image:", err); }
  }
  const sameBlob = async (a, b) => {
    if (a.size !== b.size) return false;
    const [x, y] = await Promise.all([a.arrayBuffer(), b.arrayBuffer()]).then((v) => v.map((u) => new Uint8Array(u)));
    return x.every((v, i) => v === y[i]);
  };
  // Show the image in every matching thumbnail on the page.
  function showThumb(p, f, machine) {
    const key = thumbKey(p, machine);
    const u = URL.createObjectURL(new Blob([f.blob], { type: (0, shared.imgMime)(p) })), old = thumbs.get(key);
    if (old && shared.lbImg.getAttribute("src") !== old) URL.revokeObjectURL(old);
    thumbs.set(key, u);
    thumbMeta.set(key, { size: f.size, machine: f.machine, path: f.path, thumb: f.thumb });
    for (const el of document.querySelectorAll(".thumb[data-img] img")) {
      const button = el.parentElement;
      if (thumbKey(button.dataset.img, button.dataset.imgMachine) === key) {
        el.src = u;
        button.classList.remove("broken");
      }
    }
    return u;
  }
  async function loadThumb(img) {
    const { img: p, imgMachine: machine } = img.parentElement.dataset;
    const key = thumbKey(p, machine);
    // File previews reuse thumbnails until a page reload revalidates the cached file.
    if (thumbs.get(key)) { img.src = thumbs.get(key); return; }
    if (p.startsWith(shared.LOCAL_PATH)) return; // a file of a message being sent, not on any computer
    if (thumbs.has(key)) return; // on its way; it fills every copy when it lands
    thumbs.set(key, "");
    const kept = await keptImage(p, key);
    if (kept) showThumb(p, kept, machine);
    if (kept && IMG_FIXED.test(p)) return;
    try {
      const f = machine === undefined
        ? await (0, shared.findFile)(p, (0, shared.fileTries)(), { thumb: true })
        : await (0, shared.fetchFile)(p, machine, { thumb: true, sameMachine: true });
      if (!f || f.kind !== "image") throw new Error(globalThis.DuomuI18n?.t("msg.imageUnreadable") ?? "图片读不到");
      if (kept && await sameBlob(kept.blob, f.blob)) return;
      if (thumbMeta.get(key)?.thumb === false) return; // the lightbox brought the original meanwhile
      showThumb(p, f, machine);
      keepImage(key, f);
    } catch (err) {
      if (kept || thumbs.get(key)) return;
      thumbs.delete(key);
      img.parentElement.classList.add("broken");
    }
  }
  // A picture you attach shows from your own copy once it is uploaded.
  function seedImage(p, file, machine) {
    if (!shared.IMG_EXT.test(p) || !file.type.startsWith("image/")) return;
    const f = { blob: file, size: file.size, machine: machine || "", path: p, thumb: false };
    showThumb(p, f);
    keepImage(p, f);
  }
  // Under each Duomu message, on hover: copy, quote, pin, export image, feedback, and when it was said.
  const ICON_COPY = `<svg viewBox="0 0 24 24" aria-hidden="true"><rect x="8" y="8" width="12" height="12" rx="2"/><path d="M16 8V6a2 2 0 0 0-2-2H6a2 2 0 0 0-2 2v8a2 2 0 0 0 2 2h2"/></svg>`;
  const ICON_QUOTE = `<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M16 3a2 2 0 0 0-2 2v6a2 2 0 0 0 2 2 1 1 0 0 1 1 1v1a2 2 0 0 1-2 2 1 1 0 0 0-1 1v2a1 1 0 0 0 1 1 6 6 0 0 0 6-6V5a2 2 0 0 0-2-2z"/><path d="M5 3a2 2 0 0 0-2 2v6a2 2 0 0 0 2 2 1 1 0 0 1 1 1v1a2 2 0 0 1-2 2 1 1 0 0 0-1 1v2a1 1 0 0 0 1 1 6 6 0 0 0 6-6V5a2 2 0 0 0-2-2z"/></svg>`;
  const ICON_SHARE_CARD = `<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M4 12v8a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2v-8"/><polyline points="16 6 12 2 8 6"/><line x1="12" y1="2" x2="12" y2="15"/></svg>`;
  const copyAct = (id) => {
    const label = globalThis.DuomuI18n?.t("common.copy") ?? "复制";
    return `<button type="button" data-copy="${(0, shared.esc)(id)}" data-tip="${(0, shared.esc)(label)}" aria-label="${(0, shared.esc)(label)}">${ICON_COPY}</button>`;
  };
  const pinActBtn = (id, pinned) => {
    const label = pinned ? (globalThis.DuomuI18n?.t("msg.unpin") ?? "取消钉住") : (globalThis.DuomuI18n?.t("msg.pin") ?? "钉住");
    return `<button type="button" class="pin-btn${pinned ? " on" : ""}" data-pin="${(0, shared.esc)(id)}" aria-pressed="${pinned}" data-tip="${(0, shared.esc)(label)}" aria-label="${(0, shared.esc)(label)}">${shared.ICON_PIN}</button>`;
  };
  const replyAct = (e) => {
    const label = globalThis.DuomuI18n?.t("msg.quoteReply") ?? "引用回复";
    return `<button type="button" class="re-btn" data-re="${(0, shared.esc)(e.id)}" data-tip="${(0, shared.esc)(label)}" aria-label="${(0, shared.esc)(label)}">${ICON_QUOTE}</button>`;
  };
  const quoteToMainAct = (id, done = false) => {
    const label = globalThis.DuomuI18n?.t("msg.quoteToMain") ?? "引用到主会话";
    const icon = done ? shared.ico("check") : ICON_QUOTE;
    const badge = done ? "" : `<span class="re-dest" aria-hidden="true">${shared.ico("arrow-up-right")}</span>`;
    const tipAttr = done ? "" : ` data-tip="${(0, shared.esc)(label)}"`;
    return `<button type="button" class="re-btn re-to-main${done ? " done" : ""}" data-quote-main="${(0, shared.esc)(id)}"${tipAttr} aria-label="${(0, shared.esc)(label)}">${icon}${badge}<span class="re-dest-label">${(0, shared.esc)(label)}</span></button>`;
  };
  const shareCardAct = (e) => {
    const label = globalThis.DuomuI18n?.t("shareCard.btnTitle", null, "生成分享图");
    return `<button type="button" class="share-card-btn" data-share-card="${(0, shared.esc)(e.id)}" data-i18n-tip="shareCard.btnTitle" data-i18n-aria="shareCard.btnTitle" data-tip="${(0, shared.esc)(label)}" aria-label="${(0, shared.esc)(label)}">${ICON_SHARE_CARD}</button>`;
  };
  const feedbackAct = (e) => {
    const label = globalThis.DuomuI18n?.t("feedback.title") ?? "反馈问题";
    return `<button type="button" class="feedback-btn" data-feedback-entry="${(0, shared.esc)(e.id)}" data-tip="${(0, shared.esc)(label)}" aria-label="${(0, shared.esc)(label)}">${shared.ico("message-square-warning")}</button>`;
  };
  const promptMessageActs = (text) => text?.trim() && window.duomuPromptButtons
    ? window.duomuPromptButtons.buttons(window.duomuPromptButtons.messageActions(text), "message") : "";
  const msgTime = (at) => {
    if (!at) return "";
    const full = typeof shared.fullTime === "function" ? (0, shared.fullTime)(at) : "";
    return `<span class="t"${full ? ` title="${(0, shared.esc)(full)}"` : ""}>${(0, shared.esc)((0, shared.sepTime)(at))}</span>`;
  };
  const msgActs = (e, at, pinned = false) => (e.id ? `<div class="msg-acts" title="">
      ${copyAct(e.id)}
      ${replyAct(e)}
      ${pinActBtn(e.id, pinned)}
      ${typeof shared.bookmarkActBtn === "function" ? shared.bookmarkActBtn(e.id) : ""}
      ${shareCardAct(e)}
      ${feedbackAct(e)}
      ${promptMessageActs(e.text)}
      ${msgTime(at)}</div>` : "");
  // Side-session messages (worker, external, history) reuse the same buttons without pin.
  const sideMsgActs = (id, { user = false, at = 0, done = false, text = "" } = {}) => {
    if (!id) return "";
    const time = msgTime(at);
    if (user) return `<div class="msg-acts" title="">${time}${copyAct(id)}${quoteToMainAct(id, done)}</div>`;
    const ref = { id };
    return `<div class="msg-acts" title="">${copyAct(id)}${quoteToMainAct(id, done)}${shareCardAct(ref)}${feedbackAct(ref)}${promptMessageActs(text)}${time}</div>`;
  };
  // Under your own message, at its right edge.
  const mineActs = (e, at, pinned = false, selectable = false) => (e.id ? `<div class="msg-acts" title="">${msgTime(at)}
      ${copyAct(e.id)}
      ${selectable ? replyAct(e) : ""}${pinActBtn(e.id, pinned)}${typeof shared.bookmarkActBtn === "function" ? shared.bookmarkActBtn(e.id) : ""}</div>` : "");
  // What a message answers, as a quiet line above it; attr makes it a link.
  const quoteLine = (q, attr = "") => {
    const who = globalThis.duomuActor ? globalThis.duomuActor.display(q.who) : (/^(?:collie|router|duomu)$/i.test(String(q.who || "").trim()) ? "Duomu" : String(q.who || "").trim());
    return `<${attr ? "a" : "div"} class="re" ${attr} title="${(0, shared.esc)(q.text)}"><span class="re-who">${(0, shared.esc)(who)}</span>${(0, shared.esc)((0, shared.plainLine)(q.text))}</${attr ? "a" : "div"}>`;
  };
  // One of your messages or Duomu's, in the chat or in a run beside it.
  function inboxReminderHTML(entry, marks) {
    const reminder = entry.inbox_reminder;
    if (!reminder || !(0, shared.inboxLink)(reminder.href)) return "";
    const href = reminder.draft ? reminder.href + "?draft=" + entry.id : reminder.href;
    const rawLabel = reminder.draft ? "打开收件箱草稿" : "打开收件箱";
    if (!(0, shared.inboxLink)(href)) return "";
    const linked = entry.text.endsWith(`[${rawLabel}](${href})`);
    const label = reminder.draft ? (globalThis.DuomuI18n?.t("msg.openInboxDraft") ?? rawLabel) : (globalThis.DuomuI18n?.t("msg.openInbox") ?? rawLabel);
    const link = linked ? "" : `<a href="${(0, shared.esc)(href)}">${label}</a>`;
    if (reminder.draft && typeof shared.draftSendHTML === "function") return (0, shared.draftSendHTML)(entry, link, marks);
    return link && `<p>${link}</p>`;
  }
  const REPLY_CODE_EXT = /^(js|ts|go|py|rs|sh|css|json|yaml|toml)$/i;
  // A Feishu link attached with `reply --file`: the file card, opened by the
  // Feishu reader (app-lark-artifact-chat.js) or, without larkx, as a link.
  const replyLinkHTML = (file) => globalThis.duomuLarkCore?.linkCardHTML(file, shared.tx) || "";
  function replyFilesHTML(files) {
    if (!files?.length) return "";
    const { esc, ico, IMG_EXT } = shared;
    return `<ul class="reply-files" role="list">${files.map((file) => {
      if (file.url) return replyLinkHTML(file);
      const { name, path, machine, fallback } = file;
      const image = IMG_EXT.test(path);
      const ext = String(name || "").match(/[^./\\]\.([a-z0-9]{1,8})$/i)?.[1] || "";
      const kind = image ? "image" : /^(html?|xhtml)$/i.test(ext) ? "globe" :
        REPLY_CODE_EXT.test(ext) ? "file-code" : "file-text";
      return `<li><a class="fpath reply-file${image ? " img-link" : ""}" href="#" data-path="${esc(path)}" data-file-machine="${esc(machine)}"${fallback ? ` data-file-fallback="1"` : ""} title="${esc(path)}">
        ${ico(kind)}<span class="reply-file-name">${esc(name)}</span>
        ${ext ? `<span class="reply-file-meta" aria-hidden="true"><span class="reply-file-machine">${esc(machine ? shared.machineName(machine) : "hub")} ·</span>${ext.toUpperCase()}</span>` : ""}
        ${ico("arrow-up-right", "reply-file-open")}
      </a></li>`;
    }).join("")}</ul>`;
  }
  function talkHTML(e, { quote = "", cont = false, pinned = false, opts = "", more = "", receipt = "", workers = [], selectable = false, mentionEcho = false, attached = "" }) {
    const at = +new Date(e.at) || 0, tip = at ? ` title="${(0, shared.esc)((0, shared.fullTime)(at))}"` : "";
    const fileCwd = e.cwd ? ` data-file-cwd="${(0, shared.esc)(e.cwd)}"` : "";
    const fileOrigin = e.machine ? ` data-file-origin="${(0, shared.esc)(e.machine)}"` : "";
    const pinBadge = pinned ? `<div class="pin-ind">${shared.ICON_PIN}<span>${globalThis.DuomuI18n?.t("msg.pinned") ?? "已钉住"}</span></div>` : "";
    if (e.role === "user") {
      const actions = mineActs(e, at, pinned, selectable);
      const footer = receipt ? `<div class="mine-footer">${actions}${receipt}</div>` : actions;
      return `<div class="mine${pinned ? " is-pinned" : ""}${receipt ? " has-receipt" : ""}">${pinBadge}<div class="msg user${e.receipt?.state === "sending" ? " sending" : ""}" data-id="${(0, shared.esc)(e.id)}"${tip}>${quote}${(0, shared.userText)(e.text, selectable, mentionEcho)}</div>${attached}${more}${footer}</div>`;
    }
    const iconSrc = typeof document !== "undefined" && document.documentElement?.dataset?.theme === "dark" ? "/icon-dark.svg" : "/icon.svg";
    const recallPill = e.auto_recall?.hits?.length && typeof shared.autoRecallPillHTML === "function"
      ? `<div class="msg-recall-row">${shared.autoRecallPillHTML(e)}</div>`
      : "";
    const displayText = e.tone === "error" && globalThis.DuomuI18n?.localizeEventText
      ? globalThis.DuomuI18n.localizeEventText(e.text)
      : e.inbox_reminder?.draft_id ? shared.noticeText?.(e.text) ?? e.text : e.text;
    // The buttons of a waiting draft share the row that sends it.
    const marks = e.inbox_reminder?.draft && e.check && !e.options?.length && !e.retry_trigger && typeof shared.draftSendHTML === "function" ? opts : "";
    return `<div class="say${cont ? " cont" : ""}${pinned ? " is-pinned" : ""}"><span class="avatar">${cont ? "" : `<img src="${iconSrc}" alt="">`}</span><div class="msg assistant" data-id="${(0, shared.esc)(e.id)}"${fileOrigin}${fileCwd}${tip}>${pinBadge}${quote}${selectable ? '<div class="chat-quote-body">' : ""}${(0, shared.md)(displayText, { rich: true, copyCode: true, shareBlocks: true, cwd: e.cwd, workers })}${selectable ? "</div>" : ""}${(0, shared.imagesIn)(e.text)}${replyFilesHTML(e.files)}${inboxReminderHTML(e, marks)}${recallPill}${marks ? "" : opts}${more}${msgActs(e, at, pinned)}</div></div>`;
  }
  async function copyText(t, container = document.body) {
    if (navigator.clipboard && window.isSecureContext) {
      try { await navigator.clipboard.writeText(t); return true; } catch {}
    }
    // Plain-HTTP LAN addresses have no Async Clipboard API: synchronous textarea fallback.
    const ta = Object.assign(document.createElement("textarea"), { value: t });
    ta.setAttribute("readonly", "");
    ta.style.cssText = "position:fixed;inset-block-start:0;opacity:0";
    container.append(ta);
    ta.select();
    try { return document.execCommand("copy"); } catch { return false; } finally { ta.remove(); }
  }
  const copyTimers = new WeakMap();
  let lastCopyMsg = "";
  function reportCopy(button, ok) {
    const tip = button.nextElementSibling;
    clearTimeout(copyTimers.get(button));
    button.removeAttribute("data-copied");
    button.removeAttribute("data-failed");
    let msg = ok ? (globalThis.DuomuI18n?.t("common.copied") ?? "已复制") : (globalThis.DuomuI18n?.t("dev.copyFail") ?? "复制失败");
    if (msg === lastCopyMsg) msg += "\u00A0";
    lastCopyMsg = msg;
    if (tip) tip.textContent = "";
    void button.offsetWidth;
    button.setAttribute(ok ? "data-copied" : "data-failed", "");
    if (tip) requestAnimationFrame(() => { tip.textContent = msg; });
    copyTimers.set(button, setTimeout(() => {
      button.removeAttribute("data-copied");
      button.removeAttribute("data-failed");
      if (tip) tip.textContent = "";
    }, 1500));
  }
  async function invokeCopy(button, target) {
    const cur = target?.id === "fv-code-src" ? shared.fvCur : target?.id === "rv-code-src" ? shared.rvCur : null;
    if (cur) {
      if (cur.diffOn && cur.diffState) {
        if (cur.diffState.truncated || !cur.diffState.patch) {
          reportCopy(button, false);
          return;
        }
        reportCopy(button, await copyText(cur.diffState.patch));
        return;
      }
      if (cur.truncated) {
        if (cur.size > shared.FILE_COPY_MAX) {
          reportCopy(button, false);
          (0, shared.toast)(globalThis.DuomuI18n?.t("reader.copyTooLarge") ?? "文件超过 20 MB，请点下载按钮获取完整原件", "attn");
          return;
        }
        try {
          const full = await (0, shared.fetchFullTextForCopy)(cur);
          const ok = await copyText(full);
          reportCopy(button, ok);
          if (!ok) (0, shared.toast)(globalThis.DuomuI18n?.t("reader.copyRetry") ?? "完整全文已加载，再点一次即可复制");
        } catch (err) {
          reportCopy(button, false);
          (0, shared.toast)(err.message || (globalThis.DuomuI18n?.t("dev.copyFail") ?? "复制失败"), "attn");
        }
        return;
      }
      if (!cur.rawText) return;
      reportCopy(button, await copyText(cur.rawText));
      return;
    }
    const text = target?.textContent || "";
    if (!text) return;
    reportCopy(button, await copyText(text));
  }
  if ("CommandEvent" in window) {
    document.addEventListener("command", (ev) => {
      if (ev.command === "--copy") invokeCopy(ev.source, ev.target);
    }, true);
  } else {
    document.addEventListener("click", (ev) => {
      const btn = ev.target.closest('button[command="--copy"]');
      if (!btn) return;
      const target = document.getElementById(btn.getAttribute("commandfor"));
      if (target) invokeCopy(btn, target);
    });
  }
  function resolveShareCardContext(entryId, msgEl) {
    if (shared.nonMainShare?.isVirtualId?.(entryId)) {
      return shared.nonMainShare.contextFor(entryId, msgEl);
    }
    const entries = shared.drawn?.allEntries?.length
      ? shared.drawn.allEntries
      : (typeof shared.chatEntries === "function" ? (0, shared.chatEntries)() : []);
    const target = entries.find((x) => x.id === entryId);
    if (!target) return null;
    let thread = null;
    const rootKey = shared.runs?.member?.get?.((0, shared.talkKey)(target));
    const runThread = rootKey && shared.runs?.threads?.get?.(rootKey);
    if (runThread) {
      const list = [runThread.root, ...runThread.items].filter((x) => x && !x.stub && x.id);
      thread = {
        title: (runThread.root?.stub ? (0, shared.plainLine)(runThread.root.text) : (0, shared.clientPinSummary)?.(runThread.root)) || "",
        list,
      };
    }
    const effTopics = globalThis.duomuTopics?.effectiveTopics?.(entries);
    const topic = target.topic || effTopics?.get?.(entryId) || "";
    return {
      target,
      entries,
      thread,
      topic,
      assistantName: "Duomu",
      userLabel: globalThis.DuomuI18n?.t("shareCard.userSelf") ?? "我",
      msgEl: msgEl || null,
    };
  }
  const shareCardBridge = {
    getContext: resolveShareCardContext,
    getThumbUrl: (path) => thumbs.get(thumbKey(path)) || "",
    toast: (msg, kind) => (0, shared.toast)(msg, kind),
  };

  // Share-card assets stay out of the first-paint payload and load on first
  // use. The cached promise dedupes concurrent clicks; a failed attempt resets
  // so the next click can retry.
  let shareCardReady;
  // Resolve asset URLs against the current document base so the same code works
  // when served from a sub-path (the static demo lives under /demo/).
  const shareAssetURL = (name) => new URL(name, document.baseURI).href;
  // Assets that already loaded successfully, so a retry after a later failure
  // does not inject a duplicate <link>/<script>.
  const loadedShareAssets = new Set();
  function loadShareAsset(tagName, name) {
    const url = shareAssetURL(name);
    if (loadedShareAssets.has(url)) return Promise.resolve();
    return new Promise((resolve, reject) => {
      const el = document.createElement(tagName);
      if (tagName === "link") el.rel = "stylesheet";
      el[tagName === "link" ? "href" : "src"] = url;
      el.onload = () => { loadedShareAssets.add(url); resolve(el); };
      el.onerror = () => { el.remove(); reject(new Error("failed to load " + url)); };
      document.head.appendChild(el);
    });
  }
  function ensureShareCardLoaded() {
    if (globalThis.duomuShareCard) return Promise.resolve(globalThis.duomuShareCard);
    if (!shareCardReady) {
      shareCardReady = loadShareAsset("link", "share-card.css")
        .then(() => loadShareAsset("script", "i18n-share-card.js"))
        .then(() => loadShareAsset("script", "share-card.js"))
        .then(() => {
          const api = globalThis.duomuShareCard;
          if (!api) throw new Error("share card api missing");
          api.init(shareCardBridge);
          // The lazy dictionary only registers its keys on load; re-translate
          // the DOM so buttons and the dialog show real copy, not key names.
          globalThis.DuomuI18n?.applyDOM?.(document);
          return api;
        })
        .catch((err) => { shareCardReady = null; throw err; });
    }
    return shareCardReady;
  }
  let shareCardErrorToastShown = false;
  function shareCardLoadFailed() {
    // Concurrent clicks share one loader; surface a single failure toast per
    // failed attempt instead of one toast per click.
    if (shareCardErrorToastShown) return;
    shareCardErrorToastShown = true;
    (0, shared.toast)(globalThis.DuomuI18n?.t("shareCard.loadFail", null, "分享组件加载失败，请重试"), "attn");
    setTimeout(() => { shareCardErrorToastShown = false; }, 1500);
  }
  const shareBlockSelectors = {
    mermaid: 'figure[data-rich-card="mermaid"]',
    table: ".rich-table",
    code: ".md-code",
  };
  // Nested rich blocks belong to their parent in the export parser.
  const shareBlockNestedSelector = ".rich-details, .rich-callout";
  function resolveShareBlock(button) {
    const msgEl = button.closest(".msg[data-id]");
    const kind = button.dataset.shareBlock;
    const selector = shareBlockSelectors[kind];
    if (!msgEl || !selector) return null;
    const container = button.closest(selector);
    if (!container || container.closest(shareBlockNestedSelector)) return null;
    const index = Array.from(msgEl.querySelectorAll(selector))
      .filter((el) => !el.closest(shareBlockNestedSelector))
      .indexOf(container);
    if (index < 0) return null;
    const frame = kind === "mermaid" ? container.querySelector("iframe.rich-diagram") : null;
    const title = kind === "mermaid" ? container.querySelector("figcaption > span")?.textContent.trim()
      : kind === "code" ? container.querySelector(".md-code-lang")?.textContent.trim() : "";
    return {
      entryId: msgEl.dataset.id,
      msgEl,
      block: {
        kind, index, title: title || "",
        width: Number(frame?.diagramWidth) || 0,
        height: Number(frame?.diagramHeight) || 0,
      },
    };
  }
  // Mark the clicked entry busy while assets load so slow networks give
  // immediate feedback; always restore it, including on failure.
  async function openShareCard(button, open) {
    if (!button || button.disabled) return;
    button.disabled = true;
    (0, shared.busy)(button, true);
    try {
      const api = await ensureShareCardLoaded();
      open(api);
    } catch {
      shareCardLoadFailed();
    } finally {
      button.disabled = false;
      (0, shared.busy)(button, false);
    }
  }
  document.addEventListener("click", async (ev) => {
    const blockButton = ev.target.closest("[data-share-block]");
    if (blockButton) {
      const target = resolveShareBlock(blockButton);
      if (!target || blockButton.disabled) return;
      ev.preventDefault();
      await openShareCard(blockButton, (api) => api.open(target.entryId, target.msgEl, { block: target.block }));
      return;
    }
    const sc = ev.target.closest(".share-card-btn[data-share-card]");
    if (sc) {
      ev.preventDefault();
      const msgEl = sc.closest(".msg") || sc.closest(".ext-msg-wrap")?.querySelector(".msg");
      await openShareCard(sc, (api) => api.open(sc.dataset.shareCard, msgEl));
      return;
    }
    const qm = ev.target.closest(".re-to-main[data-quote-main]");
    if (qm) {
      ev.preventDefault();
      const found = shared.nonMainShare?.messageFor?.(qm.dataset.quoteMain, qm);
      if (found?.msg && typeof shared.quoteMessageToMain === "function") {
        (0, shared.quoteMessageToMain)(found.msg, found.session, qm, qm.dataset.quoteMain);
      }
      return;
    }
    const pb = ev.target.closest(".pin-btn[data-pin]");
    if (pb) { ev.preventDefault(); (0, shared.togglePin)(pb.dataset.pin); return; }
    const b = ev.target.closest("[data-copy]");
    if (!b) return;
    const copyId = b.dataset.copy;
    let text = "", richSource = null;
    if (shared.nonMainShare?.isVirtualId?.(copyId)) {
      const found = shared.nonMainShare.messageFor?.(copyId, b);
      if (!found?.msg) return;
      text = String(found.msg.text || "");
      if (found.msg.kind === "assistant") {
        richSource = () => (0, shared.md)(text, { session: true, rich: true });
      }
    } else {
      const e = (0, shared.chatEntries)().find((x) => x.id === copyId);
      if (!e) return;
      text = e.text;
      richSource = () => {
        const resolveWorkerLinks = (0, shared.chatWorkerLinks)?.();
        const workers = resolveWorkerLinks ? resolveWorkerLinks(e) : [];
        return (0, shared.md)(e.text, { rich: true, copyCode: true, shareBlocks: true, cwd: e.cwd, workers });
      };
    }
    const richClipboard = globalThis.duomuClipboard;
    if (!richClipboard?.copyRich || !richSource) {
      (0, shared.toast)(await copyText(text) ? (globalThis.DuomuI18n?.t("common.copied") ?? "已复制") : (globalThis.DuomuI18n?.t("dev.copyFail") ?? "复制失败"), "");
      return;
    }
    let ok = false;
    try {
      ok = await richClipboard.copyRich(text, richSource());
    } catch (err) {
      console.warn("rich message copy failed, falling back to plain text:", err);
      ok = await copyText(text);
    }
    (0, shared.toast)(ok ? (globalThis.DuomuI18n?.t("common.copied") ?? "已复制") : (globalThis.DuomuI18n?.t("dev.copyFail") ?? "复制失败"), "");
  });
  // A reply's quote of your message: take you to it.
  document.addEventListener("click", (e) => {
    const a = e.target.closest("a.re[data-goto]");
    if (!a) return;
    e.preventDefault();
    (0, shared.jumpToEntry)(a.dataset.goto);
  });
  function revealMessageActions(msg) {
    const scroller = msg.closest("#thread") || msg.closest(".viewer");
    const actions = scroller && msg.closest(".say, .mine, .ext-msg-wrap")?.querySelector(".msg-acts");
    if (!actions) return;
    const boxes = Array.from(actions.children, (el) => el.getBoundingClientRect())
      .filter((box) => box.width && box.height);
    if (!boxes.length) return;
    const bounds = scroller.getBoundingClientRect();
    const top = Math.min(...boxes.map((box) => box.top));
    const bottom = Math.max(...boxes.map((box) => box.bottom));
    const inset = 8;
    let delta = 0;
    if (bottom > bounds.bottom) delta = bottom - bounds.bottom + inset;
    else if (top < bounds.top) delta = top - bounds.top - inset;
    const jump = msg.closest("#v-duomu") && (0, shared.$)("#super-jump:not([hidden])")?.getBoundingClientRect();
    // Test the controls at their destination, where the jump button may cover the time.
    if (jump?.width && boxes.some((box) => box.left < jump.right && box.right > jump.left
        && box.top - delta < jump.bottom && box.bottom - delta > jump.top)) {
      delta = bottom - jump.top + inset;
    }
    if (!delta) return;
    (0, shared.markProgrammaticScroll)();
    scroller.scrollTop += delta;
  }
  // Persist the mobile tap-to-reveal (.show-time) target across DOM re-renders
  // in main chat, reply/topic drawers, and non-main sessions until the user
  // taps elsewhere, taps another message, closes the drawer, or switches session.
  let expandedMsg = null;
  function msgThreadEl(msg) {
    return msg?.closest?.("#super-thread, #run-thread, #thread, #x-thread") || null;
  }
  function threadSessionKey(threadId) {
    if (threadId === "thread") return "p:" + (typeof shared.current !== "undefined" ? (shared.current || "") : "");
    if (threadId === "x-thread") return "x:" + (typeof shared.extCur !== "undefined" ? (shared.extCur || "") : "");
    return "";
  }
  function captureExpandedMsg(msg) {
    const thread = msgThreadEl(msg);
    const threadId = thread?.id || "";
    const id = msg?.dataset?.id || "";
    if (!threadId || !id) return null;
    const state = {
      threadId,
      id,
      sessionKey: threadSessionKey(threadId),
      msgIndex: -1,
      kind: "",
      text: "",
      at: "",
    };
    if (threadId === "thread" || threadId === "x-thread") {
      const msgs = thread._renderedMsgs;
      if (Array.isArray(msgs)) {
        let idx = -1;
        if (msg.dataset.xMsg != null && msg.dataset.xMsg !== "") {
          const parsed = Number(msg.dataset.xMsg);
          if (Number.isInteger(parsed) && parsed >= 0 && parsed < msgs.length) idx = parsed;
        }
        if (idx < 0 && typeof shared.nonMainShare?.virtualId === "function") {
          idx = msgs.findIndex((item) => item && shared.nonMainShare.virtualId(item) === id);
        }
        if (idx >= 0 && msgs[idx]) {
          state.msgIndex = idx;
          state.kind = msgs[idx].kind || "";
          state.text = String(msgs[idx].text || "");
          state.at = msgs[idx].at ?? "";
        }
      }
    }
    return state;
  }
  function clearExpandedMsgActs(threadId = "") {
    if (!expandedMsg) return;
    if (threadId && expandedMsg.threadId !== threadId) return;
    expandedMsg = null;
  }
  function sameSideMsg(candidate, state) {
    if (!candidate || candidate.kind !== state.kind) return false;
    if (state.at !== "" && candidate.at !== state.at) return false;
    const text = String(candidate.text || "");
    if (text === state.text) return true;
    return state.kind === "assistant" && state.text.length > 0 && text.startsWith(state.text);
  }
  function queryMsgById(thread, id) {
    if (!thread || !id) return null;
    const escId = typeof CSS !== "undefined" && typeof CSS.escape === "function"
      ? CSS.escape(id)
      : String(id).replace(/["\\]/g, "\\$&");
    return thread.querySelector?.(`.msg[data-id="${escId}"]`) || null;
  }
  function syncExpandedMsgActs(thread, opts = {}) {
    if (!expandedMsg || !thread || thread.id !== expandedMsg.threadId) return null;
    if (typeof matchMedia === "function" && !matchMedia("(hover: none)").matches) {
      expandedMsg = null;
      return null;
    }
    const isSide = expandedMsg.threadId === "thread" || expandedMsg.threadId === "x-thread";
    if (isSide) {
      const curKey = threadSessionKey(expandedMsg.threadId);
      if (expandedMsg.sessionKey && curKey && curKey !== expandedMsg.sessionKey) {
        expandedMsg = null;
        return null;
      }
    }
    const msgs = Array.isArray(opts.msgs) ? opts.msgs : thread._renderedMsgs;
    const shift = Number(opts.shift) || 0;
    let hit = queryMsgById(thread, expandedMsg.id);
    if (hit) {
      if (isSide && expandedMsg.msgIndex >= 0 && shift) expandedMsg.msgIndex += shift;
    } else if (isSide && Array.isArray(msgs) && expandedMsg.kind) {
      // Full snapshots, reconnects, and streaming append_text create fresh
      // message objects with new virtualIds; re-match by shifted index/content.
      const expected = expandedMsg.msgIndex >= 0 ? expandedMsg.msgIndex + shift : -1;
      let matchedIdx = -1;
      if (expected >= 0 && expected < msgs.length && sameSideMsg(msgs[expected], expandedMsg)) {
        matchedIdx = expected;
      } else {
        let bestDist = Infinity;
        let tie = false;
        for (let i = 0; i < msgs.length; i++) {
          if (!sameSideMsg(msgs[i], expandedMsg)) continue;
          const dist = expected >= 0 ? Math.abs(i - expected) : 0;
          if (dist < bestDist) { bestDist = dist; matchedIdx = i; tie = false; }
          else if (dist === bestDist) tie = true;
        }
        if (expected < 0 && tie) matchedIdx = -1;
      }
      if (matchedIdx >= 0) {
        const nextMsg = msgs[matchedIdx];
        const nextId = typeof shared.nonMainShare?.virtualId === "function" ? shared.nonMainShare.virtualId(nextMsg) : "";
        hit = (nextId && queryMsgById(thread, nextId))
          || thread.querySelector?.(`.msg[data-x-msg="${matchedIdx}"]`)
          || null;
        if (hit) {
          expandedMsg.id = hit.dataset?.id || nextId || expandedMsg.id;
          expandedMsg.msgIndex = matchedIdx;
          expandedMsg.text = String(nextMsg.text || "");
          expandedMsg.at = nextMsg.at ?? "";
        }
      }
    }
    if (hit) {
      hit.classList.add("show-time");
    } else if (isSide ? (Array.isArray(msgs) && msgs.length > 0) : (thread.children?.length > 0)) {
      // Target message disappeared from the rendered thread: drop stale state
      // so a future message with identical text cannot resurrect expansion.
      expandedMsg = null;
    }
    return hit;
  }
  // Resolve the tap before other click handlers can move the message or open a drawer.
  document.addEventListener("click", (e) => {
    if (e.defaultPrevented || !matchMedia("(hover: none)").matches) return;
    if (window.getSelection?.()?.toString()) return;
    const target = e.target;
    if (!target?.closest) return;
    const m = target.closest(":is(#v-duomu, #run-view) :is(.msg[data-time], .say .msg, .mine .msg)")
      || target.closest(":is(#thread, #x-thread) .ext-msg-wrap.is-user")?.querySelector(":scope > .msg")
      || (0, shared.chatRowMessage)(target);
    if (m && target.closest(shared.MSG_ACTION_IGNORE)) return;
    for (const x of document.querySelectorAll(":is(#v-duomu, #run-view, #thread, #x-thread) .msg.show-time")) if (x !== m) x.classList.remove("show-time");
    if (m?.classList.toggle("show-time")) {
      expandedMsg = captureExpandedMsg(m);
      revealMessageActions(m);
    } else {
      expandedMsg = null;
    }
  }, true);
  // Pictures of a tab drawn ahead of time wait until it is opened.
  function loadThumbs() {
    for (const img of document.querySelectorAll(".thumb img:not([src])")) {
      if (img.dataset.asked || img.closest("[data-parked]")) continue;
      img.dataset.asked = 1;
      loadThumb(img);
    }
  }
  new MutationObserver(loadThumbs).observe(document.body, { childList: true, subtree: true });

});
