duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get typeIntoPane() { return typeIntoPane; },
    get sendChain() { return sendChain; }, set sendChain(value) { sendChain = value; },
    get sendKeys() { return sendKeys; },
    get isAgyKind() { return isAgyKind; },
    get queueSendKeys() { return queueSendKeys; },
    get sendQueued() { return sendQueued; },
    get bindComposerLinkPreview() { return bindComposerLinkPreview; },
    get grow() { return grow; },
    get attachOpen() { return attachOpen; }, set attachOpen(value) { attachOpen = value; },
    get positionAttach() { return positionAttach; },
    get closeAttach() { return closeAttach; },
    get fmtSize() { return fmtSize; },
    get shrinkImage() { return shrinkImage; },
    get bindFiles() { return bindFiles; },
    get LOCAL_PATH() { return LOCAL_PATH; },
    get notePaneTarget() { return notePaneTarget; },
    get paneExpect() { return paneExpect; },
    get paneChangedError() { return paneChangedError; },
    get postPaneChecked() { return postPaneChecked; },
  };

  // ───────────────────────────── write targets
  // A write names what this page showed in the pane, so the pane's own
  // server can refuse it once the pane has changed hands (an agent that
  // exited, /clear or /resume, a relaunch). Each open view records its own:
  // the conversation its agent and session, the screen the program on it.
  const paneTargets = new Map();
  // Keys typed on until the next frame all fail alike: say it once a target.
  const refused = new Map();
  // A conversation view takes the first target its stream names, and later
  // ones only when they fill that one in or nothing has been typed yet: a
  // draft written to session A must not quietly go to the B that replaced
  // it, and a conversation's composer never turns into a shell's.
  function notePaneTarget(id, src, target, stream) {
    if (!id || !target) return;
    const rec = paneTargets.get(id) || {};
    const prev = rec[src]?.stream === stream ? rec[src].target : null;
    if (src === "chat" && prev && !fillsIn(prev, target) &&
      (prev.kind && !target.kind || composerHasDraft(id))) return;
    if (JSON.stringify(prev) !== JSON.stringify(target)) refused.delete(id);
    rec[src] = { target, stream };
    paneTargets.set(id, rec);
  }
  const fillsIn = (prev, next) => prev.kind === next.kind &&
    (!prev.gen || prev.gen === next.gen) && (!prev.session || prev.session === next.session);
  function composerHasDraft(id) {
    const input = (0, shared.$)("#input");
    if (id !== shared.current || !input) return false;
    return !!input.value.trim() || !!input.form?._draftInfo?.(id, (0, shared.paneDraftMachine)(id))?.any;
  }
  // terminal: keys typed on the live screen name only the program there.
  // The person sees a command start or a session change there; what they
  // can't see is the agent being gone, and the kind says that.
  function paneExpect(id, terminal = false) {
    const rec = paneTargets.get(id) || {};
    const live = (src) => rec[src] && rec[src].stream === shared.stream ? rec[src].target : null;
    let t = terminal ? live("screen") || live("chat") : live("chat") || live("screen");
    if (!t) {
      for (const [other, r] of paneTargets) {
        if (Object.values(r).every((x) => x.stream !== shared.stream)) { paneTargets.delete(other); refused.delete(other); }
      }
      const v = (0, shared.find)(id);
      if (!v) return undefined;
      t = { kind: v.is_agent ? v.kind || "" : "", session: v.session, gen: v.gen };
    }
    const out = { kind: t.kind || "" };
    if (terminal) return out;
    if (t.session) out.session = t.session;
    if (t.gen) out.gen = t.gen;
    return out;
  }
  const CHANGED_WHY = {
    shell: ["pane.changedShell", "这个窗格里的 Agent 已经退出，现在是 shell"],
    kind: ["pane.changedKind", "这个窗格里已经换成了另一个程序"],
    process: ["pane.changedProcess", "这个窗格里的程序已经重新启动"],
    session: ["pane.changedSession", "这个窗格里已经换成了另一个会话"],
    gone: ["pane.changedGone", "这个窗格已经不在了"],
  };
  const CHANGED_OUTCOME = {
    draft: ["pane.changedDraftKept", "消息没有发出，草稿已保留"],
    keys: ["pane.changedKeysDropped", "这次输入没有发出"],
    close: ["pane.changedNotClosed", "没有关闭"],
    sent: ["pane.changedNotSent", "没有发出"],
  };
  const tr = (...args) => (0, shared.tx)(...args);
  // Reopening the view starts a new stream, whose first target is taken.
  // An agent that left a shell behind has no conversation to show.
  function showCurrentPane(id, reason) {
    if (shared.view !== "pane" || shared.current !== id) { location.hash = "#/p/" + encodeURIComponent(id); return; }
    (0, shared.setMode)(reason === "shell" ? "screen" : (0, shared.curMode)());
  }
  // paneChangedError turns a refused write into the message to show, with a
  // way to the pane's current session; null for any other error.
  function paneChangedError(err, id, outcome) {
    if (err?.code !== "pane_changed") return null;
    const reason = err.data?.reason;
    const why = tr(...(CHANGED_WHY[reason] || CHANGED_WHY.gone));
    const out = tr(...(CHANGED_OUTCOME[outcome] || CHANGED_OUTCOME.sent));
    const e = new Error(tr("pane.changedNotice", "{why}，{outcome}", { why, outcome: out }), { cause: err });
    e.code = err.code;
    if (reason !== "gone") e.toastOpts = { action: { label: tr("pane.showCurrent", "切到当前会话"), onClick: () => showCurrentPane(id, reason) } };
    return e;
  }
  // postPaneChecked posts body to url naming pane id's current target, and
  // turns a refusal into paneChangedError's message.
  async function postPaneChecked(id, url, body, outcome) {
    try {
      return await (0, shared.api)(url, { method: "POST", body: { ...body, expect: paneExpect(id) } });
    } catch (err) {
      throw paneChangedError(err, id, outcome) || err;
    }
  }

  // ───────────────────────────── input
  // Keys herdr has names for (0.9.5 has none for Home, End, Delete or the
  // page keys: those go as text, the whole sequence in one send).
  const SEQ = {
    "\r": "enter", "\x7f": "backspace", "\b": "backspace", "\t": "tab", "\x1b": "esc",
    "\x1b[A": "up", "\x1b[B": "down", "\x1b[C": "right", "\x1b[D": "left", "\x1b[Z": "shift+tab",
    "\x1bOA": "up", "\x1bOB": "down", "\x1bOC": "right", "\x1bOD": "left",
  };
  function typeIntoPane(data) {
    if (!shared.current) return;
    returnToLive();
    if (SEQ[data]) return sendKeys([SEQ[data]]);
    if (data.length === 1 && data.charCodeAt(0) < 27) return sendKeys(["ctrl+" + String.fromCharCode(data.charCodeAt(0) + 96)]);
    sendText(data);
  }
  // Keystrokes go out one request at a time, in order; text or keys typed
  // while one is on its way ride along in the next (a request a round trip
  // each would trail far behind fast typing on a slow link).
  const MAX_KEYS = 64; // the server's limit (sendKeys)
  let sendChain = Promise.resolve(), sendTail = null;
  function sendToPane(kind, body) {
    if (!shared.current) return;
    const url = (0, shared.paneURL)(shared.current, kind);
    const terminal = (0, shared.curMode)() === "screen";
    if (sendTail && sendTail.url === url && sendTail.terminal === terminal && !sendTail.started) {
      if (kind === "text") { sendTail.body.text += body.text; return sendTail.done; }
      if (sendTail.body.keys.length + body.keys.length <= MAX_KEYS) { sendTail.body.keys.push(...body.keys); return sendTail.done; }
    }
    const op = { url, terminal, body: { ...body, expect: paneExpect(shared.current, terminal) }, started: false }, id = shared.current;
    op.done = sendChain = sendChain.then(() => {
      op.started = true;
      if (sendTail === op) sendTail = null;
      return (0, shared.postPane)(id, kind, op.body);
    }).catch((e) => {
      const changed = paneChangedError(e, id, "keys");
      if (!changed) return (0, shared.toast)(e.message);
      const seen = JSON.stringify(op.body.expect);
      if (refused.get(id) === seen) return;
      refused.set(id, seen);
      (0, shared.toast)(changed.message, "attn", changed.toastOpts);
    });
    sendTail = op;
    return op.done;
  }
  const sendKeys = (keys) => sendToPane("keys", { keys });
  const sendText = (text) => sendToPane("text", { text });

  const isAgyKind = (kind) => kind === "agy" || kind === "antigravity";
  function queueSendKeys(kind) {
    // The Claude chord also works when the PTY sends Ctrl+Enter as Enter.
    if (kind === "claude") return ["ctrl+x", "ctrl+s"];
    if (isAgyKind(kind)) return ["alt+m"];
    return null;
  }
  function returnToLive() {
    if (shared.screenWheel && (0, shared.curMode)() === "screen") {
      (0, shared.cancelScreenScrollTimers)();
      shared.screenCache.returnToLive();
      (0, shared.updateScreenScrollbar)();
    }
  }
  function sendQueued() {
    const keys = queueSendKeys((0, shared.find)(shared.current)?.kind);
    if (!keys) return false;
    returnToLive();
    sendKeys(keys);
    return true;
  }
  (0, shared.$)("#keys").addEventListener("click", (e) => {
    const b = e.target.closest("button");
    if (!b || !shared.current) return;
    if (b.hasAttribute("data-queue-send")) {
      sendQueued();
      return;
    }
    returnToLive();
    if (b.dataset.k) sendKeys([b.dataset.k]); else if (b.dataset.t) sendText(b.dataset.t);
  });
  (0, shared.$)("#keys").addEventListener("mousedown", (e) => e.preventDefault());

  function bindComposerLinkPreview(input) {
    const editor = input.parentElement;
    const preview = (0, shared.$)(".composer-link-preview", editor);
    const maxPreviewLength = 20_000;
    let frame = 0, previous, width, composing = false;
    const draw = () => {
      frame = 0;
      if (composing) return;
      if (input.value !== previous) {
        previous = input.value;
        let hasLink = false, hasMention = false;
        const plain = (value) => (0, shared.replaceBareURLs)((0, shared.esc)(value), (url) => {
          hasLink = true;
          return `<span>${(0, shared.esc)(url)}</span>`;
        });
        let html = "";
        if (previous.length <= maxPreviewLength) {
          const rendered = input.id === "super-input" ? shared.mentionPreview?.(previous, plain) : null;
          if (rendered) {
            html = rendered.html;
            hasMention = rendered.found;
          } else html = plain(previous);
        }
        preview.hidden = !hasLink && !hasMention;
        preview.innerHTML = preview.hidden ? "" : html + (previous.endsWith("\n") ? "\u200b" : "");
      }
      editor.classList.remove("is-composing");
      if (preview.hidden) return;
      if (input.clientWidth !== width) {
        width = input.clientWidth;
        preview.style.width = width + "px";
      }
      preview.scrollTop = input.scrollTop;
      preview.scrollLeft = input.scrollLeft;
    };
    const schedule = input._drawLinkPreview = () => {
      if (!composing && !frame) frame = requestAnimationFrame(draw);
    };
    input.addEventListener("scroll", schedule);
    input.addEventListener("compositionstart", () => {
      composing = true;
      editor.classList.add("is-composing");
    });
    const endComposition = () => {
      if (!composing) return;
      composing = false;
      schedule();
    };
    input.addEventListener("compositionend", endComposition);
    input.addEventListener("blur", endComposition);
    // A quote takes the shortcuts' row in the main chat, and the space above and below the text
    // changes with it. The height set for the old space would cut a line or leave a gap.
    let space;
    const refit = () => {
      const { paddingTop, paddingBottom } = getComputedStyle(input);
      const now = parseFloat(paddingTop) + parseFloat(paddingBottom);
      if (space !== undefined && now !== space) {
        // At its full height the box cannot take the new space: a reader at the end stays at the end.
        const atEnd = input.scrollTop + input.clientHeight + Math.max(0, now - space) >= input.scrollHeight - 1;
        requestAnimationFrame(() => {
          input._len = Infinity;
          grow(input);
          if (atEnd) input.scrollTop = input.scrollHeight;
        });
      }
      space = now;
    };
    new ResizeObserver(() => {
      // ResizeObserver runs before paint, after this frame's animation callbacks.
      cancelAnimationFrame(frame);
      draw();
      if (input.id === "super-input") refit();
    }).observe(input);
  }

  // Sizing a box from scratch (height auto, then measure) lays out the whole
  // page around it. Typing that stays within the lines it has, or grows
  // past the cap, needs none of that; only text that overflows or went away.
  function grow(el) {
    el._drawLinkPreview?.();
    if (!el.value && !el._len) { el._len = 0; return; } // still empty: nothing to fit
    const max = (window.visualViewport?.height || innerHeight) * (shared.shortMQ.matches ? 0.25 : 0.4), len = el.value.length, longer = len >= (el._len ?? 0);
    el._len = len;
    if (longer && (el.scrollHeight <= el.clientHeight || el.offsetHeight >= Math.floor(max))) return;
    el.style.height = "auto";
    el.style.height = Math.min(el.scrollHeight, max) + "px";
  }
  // The "+" menu of a message box.
  const attachPop = document.createElement("div");
  attachPop.className = "pick-pop ctx-menu attach-menu"; attachPop.hidden = true; attachPop.setAttribute("role", "menu");
  const ATTACH_ITEMS = [
    ["camera", "pane.attachCamera", "拍照", '<svg viewBox="0 0 24 24"><path d="M4 8.5A1.5 1.5 0 0 1 5.5 7h2l1.5-2h6l1.5 2h2A1.5 1.5 0 0 1 20 8.5v9a1.5 1.5 0 0 1-1.5 1.5h-13A1.5 1.5 0 0 1 4 17.5z"/><circle cx="12" cy="12.5" r="3.5"/></svg>'],
    ["photos", "pane.attachPhotos", "上传照片", '<svg viewBox="0 0 24 24"><rect x="3.5" y="5" width="17" height="14" rx="2.5"/><circle cx="9" cy="10" r="1.6"/><path d="M20.5 15.5l-5-5-8.5 8.5"/></svg>'],
    ["files", "pane.attachFiles", "上传文件", '<svg viewBox="0 0 24 24"><path d="M14 3H7a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h10a2 2 0 0 0 2-2V8z"/><path d="M14 3v5h5"/></svg>'],
    ["prompts", "prompt.menu", "常用提示词", '<svg viewBox="0 0 24 24"><path d="m16 6 4 14"/><path d="M12 6v14"/><path d="M8 8v12"/><path d="M4 4v16"/></svg>'],
  ];
  attachPop.innerHTML = ATTACH_ITEMS.map(([act, key, zh, icon]) => `<button type="button" class="po" role="menuitem" data-attach="${act}"><span class="pi">${icon}</span><span class="pl"><span>${globalThis.DuomuI18n?.t(key) ?? zh}</span></span></button>`).join("");
  globalThis.DuomuI18n?.onChange?.(() => {
    for (const [act, key, zh] of ATTACH_ITEMS) {
      const span = attachPop.querySelector(`[data-attach="${act}"] .pl span`);
      if (span) span.textContent = globalThis.DuomuI18n.t(key) ?? zh;
    }
  });
  document.body.append(attachPop);
  // A computer with no camera can't take a photo (a phone's file input asks the system).
  const camItem = (0, shared.$)('[data-attach="camera"]', attachPop);
  const checkCamera = () => {
    if (shared.touchMQ.matches) { camItem.disabled = false; return; }
    camItem.disabled = true;
    navigator.mediaDevices?.enumerateDevices().then((ds) => { camItem.disabled = !ds.some((d) => d.kind === "videoinput"); }, () => {});
  };
  checkCamera();
  navigator.mediaDevices?.addEventListener?.("devicechange", checkCamera);
  shared.touchMQ.addEventListener("change", checkCamera);
  let attachOpen = null; // { btn, pickers }
  function positionAttach() {
    if (!attachOpen) return;
    const { btn } = attachOpen;
    if (!btn.isConnected || !btn.offsetParent) { closeAttach(); return; }
    const r = btn.getBoundingClientRect(), w = attachPop.offsetWidth, h = attachPop.offsetHeight;
    const v = window.visualViewport, topMin = v ? Math.max(0, v.offsetTop) : 0, botMax = topMin + (v ? v.height : innerHeight);
    attachPop.style.left = Math.min(Math.max(8, r.left), innerWidth - w - 8) + "px";
    // above the box, or below the button when there is no room above it
    attachPop.style.top = (r.top - h - 6 >= topMin + 8 ? r.top - h - 6 : Math.min(r.bottom + 6, botMax - h - 8)) + "px";
  }
  function openAttach(btn, pickers) {
    if (attachOpen?.btn === btn) { closeAttach(true); return; }
    closeAttach();
    (0, shared.closePick)();
    (0, shared.closeCtx)();
    attachOpen = { btn, pickers };
    (0, shared.$)('[data-attach="prompts"]', attachPop).hidden = !pickers.prompts;
    attachPop.hidden = false;
    shared.trackOverlay(attachPop, null, () => closeAttach(true));
    btn.setAttribute("aria-expanded", "true");
    positionAttach();
    (0, shared.$)(".po:not([disabled]):not([hidden])", attachPop)?.focus({ preventScroll: true });
  }
  function closeAttach(refocus) {
    if (!attachOpen) return;
    const { btn } = attachOpen;
    attachOpen = null;
    attachPop.hidden = true;
    shared.untrackOverlay(attachPop);
    btn.setAttribute("aria-expanded", "false");
    if (refocus) btn.focus({ preventScroll: true });
  }
  attachPop.addEventListener("click", (e) => {
    const b = e.target.closest("[data-attach]");
    if (!b || !attachOpen) return;
    const pick = attachOpen.pickers[b.dataset.attach];
    if (!pick) return;
    closeAttach(true);
    pick(); // still inside the tap: a file picker only opens from one
  });
  attachPop.addEventListener("keydown", (e) => {
    const items = (0, shared.$$)(".po:not([disabled]):not([hidden])", attachPop), i = items.indexOf(document.activeElement);
    if (e.key === "ArrowDown" || e.key === "ArrowUp") { e.preventDefault(); items[(i + (e.key === "ArrowDown" ? 1 : -1) + items.length) % items.length]?.focus(); }
    else if (e.key === "Escape" || e.key === "Tab") { e.preventDefault(); e.stopPropagation(); closeAttach(true); }
  });
  document.addEventListener("pointerdown", (e) => { if (attachOpen && !attachPop.contains(e.target) && !attachOpen.btn.contains(e.target)) closeAttach(); });
  // Only close when an ancestor containing the button scrolls: blurring the
  // textarea on a landscape phone re-shows .d-head and auto-scrolls the sibling
  // message list, which must not dismiss the menu right after it opens.
  document.addEventListener("scroll", (e) => { if (attachOpen && e.target instanceof Element && e.target.contains(attachOpen.btn)) closeAttach(); }, true);
  // A photo from a computer's camera: its picture live, 拍照 keeps a frame.
  const camDlg = (0, shared.$)("#cam"), camVideo = (0, shared.$)("#cam video");
  let camDone = null;
  async function takePhoto() {
    if (camDone) return null;
    let stream;
    camDone = () => {};
    try {
      stream = await navigator.mediaDevices.getUserMedia({ video: true, audio: false });
    } catch (err) {
      camDone = null;
      (0, shared.toast)(err.name === "NotAllowedError" ? (globalThis.DuomuI18n?.t("pane.camDenied") ?? "浏览器没允许使用摄像头") : (globalThis.DuomuI18n?.t("pane.camError", { msg: err.message }) ?? ("打不开摄像头：" + err.message)), "attn");
      return null;
    }
    try {
      camVideo.srcObject = stream;
      const shot = await new Promise((done) => { camDone = done; camDlg.showModal(); });
      return shot && new File([shot], globalThis.DuomuI18n?.t("pane.photoFilename") ?? "照片.jpg", { type: "image/jpeg" });
    } finally {
      camDone = null;
      stream.getTracks().forEach((t) => t.stop());
      camVideo.srcObject = null;
    }
  }
  camDlg.addEventListener("close", () => camDone?.(null));
  (0, shared.$)('[data-cam="cancel"]', camDlg).addEventListener("click", () => camDlg.close());
  (0, shared.$)('[data-cam="shoot"]', camDlg).addEventListener("click", () => {
    if (!camVideo.videoWidth) return; // no picture yet
    const c = document.createElement("canvas");
    c.width = camVideo.videoWidth; c.height = camVideo.videoHeight;
    c.getContext("2d").drawImage(camVideo, 0, 0);
    c.toBlob((b) => { const done = camDone; camDone = null; done?.(b); camDlg.close(); }, "image/jpeg", 0.92);
  });

  // Files go to the machine where the agent runs, then their paths ride
  // along in the message (agents read images and files by path).
  const RETRY_SVG = `<svg viewBox="0 0 24 24"><path d="M20 12a8 8 0 1 1-2.34-5.66"/><path d="M20 4v5h-5"/></svg>`;
  const fmtSize = (n) => n < 1024 ? n + " B" : n < 1 << 20 ? Math.round(n / 1024) + " KB" : (n / 1048576).toFixed(1) + " MB";
  // Compress still images before upload, including an editor's exported image.
  // Small images and formats such as GIF and SVG go as they are.
  const SHRINK_TYPES = /^image\/(png|jpeg|bmp|webp)$/, SHRINK_MIN_BYTES = 96 << 10;
  const SHRINK_EDGE = 2048, SHRINK_QUALITY = 0.8;
  async function shrinkImage(file, name) {
    if (!SHRINK_TYPES.test(file.type) || !window.createImageBitmap) return file;
    try {
      if (file.type === "image/webp") {
        // VP8X carries the animation flag. Canvas would keep only the first frame.
        const header = new DataView(await file.slice(12, 21).arrayBuffer());
        if (header.byteLength === 9 && header.getUint32(0) === 0x56503858 && (header.getUint8(8) & 2)) return file;
      }
      const bm = await createImageBitmap(file);
      const scale = Math.min(1, SHRINK_EDGE / Math.max(bm.width, bm.height));
      if (scale === 1 && file.size < SHRINK_MIN_BYTES) { bm.close(); return file; }
      const c = Object.assign(document.createElement("canvas"), { width: Math.max(1, Math.round(bm.width * scale)), height: Math.max(1, Math.round(bm.height * scale)) });
      const g = c.getContext("2d");
      g.imageSmoothingQuality = "high";
      g.drawImage(bm, 0, 0, c.width, c.height);
      bm.close();
      const encode = (type) => new Promise((done) => c.toBlob(done, type, SHRINK_QUALITY));
      let b = await encode("image/webp");
      if (b?.type !== "image/webp") {
        // JPEG has no transparency: what was see-through turns white
        g.globalCompositeOperation = "destination-over";
        g.fillStyle = "#fff";
        g.fillRect(0, 0, c.width, c.height);
        b = await encode("image/jpeg");
      }
      if (!b || (scale === 1 && b.size >= file.size)) return file;
      const ext = b.type === "image/webp" ? ".webp" : ".jpg";
      return new File([b], name.replace(/\.[^./]*$/, "") + ext, { type: b.type });
    } catch (err) {
      console.warn("image not shrunk", file.name, err);
      return file;
    }
  }
  function bindFiles(form, selectDraft, visibleFiles, onDraw, saveFiles = () => {}) {
    const box = (0, shared.$)(".files", form), picker = (0, shared.$)('input[type="file"]', form);
    const draw = () => {
      const files = visibleFiles();
      box.hidden = !files.length;
      box.innerHTML = files.map((f, i) => {
        const previewLbl = (0, shared.esc)(globalThis.DuomuI18n?.t("pane.preview") ?? "预览");
        const retryLbl = (0, shared.esc)(globalThis.DuomuI18n?.t("pane.reupload") ?? "重新上传");
        const rmLbl = (0, shared.esc)(globalThis.DuomuI18n?.t("pane.remove") ?? "移除");
        const statusText = f.err
          ? (globalThis.DuomuI18n?.t("chat.wstate.failed") ?? "失败")
          : f.path
            ? fmtSize(f.size)
            : f.retrying
              ? ((globalThis.DuomuI18n?.t("pane.reconnectingShort") ?? "续传中") + (f.progress > 0 ? " " + f.progress + "%" : ""))
              : (f.progress > 0 && f.progress < 100 ? `${f.progress}%` : (globalThis.DuomuI18n?.t("pane.uploadingShort") ?? "上传中"));
        return `<span class="file ${f.err ? "err" : f.path ? "" : "busy"}" title="${(0, shared.esc)(f.err || f.path || (globalThis.DuomuI18n?.t("pane.uploading") ?? "上传中…"))}">
        ${f.thumb ? `<button type="button" class="fthumb" data-view="${i}" aria-label="${(0, shared.esc)(globalThis.DuomuI18n?.t("pane.previewName", { name: f.name }) ?? ("预览 " + f.name))}" data-tip="${previewLbl}" title=""><img src="${f.thumb}" alt=""></button>` : `<svg viewBox="0 0 24 24"><path d="M14 3H7a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h10a2 2 0 0 0 2-2V8z"/><path d="M14 3v5h5"/></svg>`}
        <span class="fn">${(0, shared.esc)(f.name)}</span><span class="fs">${(0, shared.esc)(statusText)}</span>
        ${f.err ? `<button type="button" data-retry="${i}" aria-label="${retryLbl}" data-tip="${retryLbl}" title="">${RETRY_SVG}</button>` : ""}<button type="button" data-rm="${i}" aria-label="${rmLbl}" data-tip="${rmLbl}" title="">×</button></span>`;
      }).join("");
      onDraw?.(files);
    };
    const cancelUpload = (f) => {
      const ctl = f.abort;
      f.abort = null;
      ctl?.abort();
    };
    const upload = (f, draft) => {
      f.err = "";
      f.verifyErr = false;
      f.path = "";
      f.verifiedAt = 0;
      f.progress = 0;
      f.retrying = false;
      // An edit starts a new upload for the same destination.
      cancelUpload(f);
      const ctl = f.abort = new AbortController(), { file, name, machine } = f;
      f.done = shrinkImage(file, name).then(async (body) => {
        if ((0, shared.hubSuffix)(machine) && !(0, shared.hubOf)(machine)) await shared.hubsLoaded;
        if (ctl.signal.aborted) return null;
        const hub = (0, shared.hubOf)(machine) || f.hub;
        if (!hub && (0, shared.hubSuffix)(machine)) throw new Error(globalThis.DuomuI18n?.t("pane.hubDisconnected") ?? "该 hub 尚未连接");
        const up = (0, shared.routeReq)("/api/uploads", undefined, hub);
        const uploadName = body === file ? name : body.name;
        const node = hub ? (0, shared.untag)(machine, hub) : machine;
        const headers = up.hub ? { Authorization: "Bearer " + up.hub.token } : {};
        const credentials = up.hub ? "omit" : "same-origin";
        if (globalThis.duomuXfer?.uploadFile) {
          return globalThis.duomuXfer.uploadFile(body, {
            baseURL: up.hub ? up.hub.url : "",
            name: uploadName,
            machine: node || "",
            headers,
            credentials,
            signal: ctl.signal,
            onProgress: ({ percent, retrying }) => {
              if (f.abort !== ctl) return;
              const p = Number(percent) || 0, r = Boolean(retrying);
              if (p !== f.progress || r !== f.retrying) {
                f.progress = p;
                f.retrying = r;
                draw();
              }
            },
          });
        }
        const query = new URLSearchParams({ name: uploadName });
        if (node) query.set("machine", node);
        const res = await fetch(up.url + "?" + query, {
          method: "POST", body, signal: ctl.signal, credentials, headers,
        });
        const d = await res.json().catch(() => ({}));
        if (!res.ok) throw new Error(d.error || res.statusText);
        return d;
      }).then((d) => {
        if (!d) return;
        if (typeof d.path !== "string" || !d.path) throw new Error(globalThis.DuomuI18n?.t("pane.noAttachPath") ?? "电脑没有返回附件路径");
        if (f.abort === ctl) {
          f.path = d.path;
          f.progress = 100;
          f.retrying = false;
          f.uploadedAt = Date.now();
          f.verifiedAt = f.uploadedAt;
          f.restored = false;
          f.verifyErr = false;
          (0, shared.seedImage)(d.path, file, machine);
        }
      }).catch((err) => { if (f.abort !== ctl) return; f.retrying = false; f.err = typeof shared.refusedToast === "function" ? (0, shared.refusedToast)(err.message).text : err.message; (0, shared.toast)(`${f.name}：${f.err}`, "attn"); }).finally(() => {
        if (draft?.files.includes(f)) { f.stamp = duomuShareStorage.newID(); saveFiles(draft); }
        draw();
      });
    };
    // Draft files stored in IndexedDB can outlive the hub's orphan GC grace
    // window (24h). Before sending a restored or aged upload path, probe it
    // with a zero-body HEAD request and transparently re-upload from the local
    // File blob if the server cleaned it up (404). Non-OK responses or network
    // failures fail closed (blocking send with retry) rather than sending an
    // unverified path, and successful HEAD keeps the real uploadedAt timestamp
    // separate from verifiedAt so aged files are still re-checked on retry.
    const UPLOAD_RECHECK_MS = 12 * 3600 * 1000;
    const needsVerify = (f) => Boolean(
      f.path && f.file && (
        f.verifyErr ||
        (!f.err && (f.restored || !f.uploadedAt || Date.now() - f.uploadedAt >= UPLOAD_RECHECK_MS))
      )
    );
    const verifyUpload = async (f, draft) => {
      if (!needsVerify(f)) return;
      f.err = "";
      f.verifyErr = false;
      const failVerify = (msg) => {
        f.err = msg;
        f.verifyErr = true;
        (0, shared.toast)(`${f.name}：${msg}`, "attn");
        draw();
      };
      const machine = f.machine;
      if ((0, shared.hubSuffix)(machine) && !(0, shared.hubOf)(machine)) await shared.hubsLoaded;
      const hub = (0, shared.hubOf)(machine) || f.hub;
      if (!hub && (0, shared.hubSuffix)(machine)) {
        failVerify(globalThis.DuomuI18n?.t("pane.hubDisconnected") ?? "该 hub 尚未连接");
        return;
      }
      const probe = (0, shared.routeReq)("/api/file", undefined, hub);
      const query = new URLSearchParams({ path: f.path, uploads: "1" });
      const node = hub ? (0, shared.untag)(machine, hub) : machine;
      if (node) query.set("machine", node);
      try {
        const res = await fetch(probe.url + "?" + query, {
          method: "HEAD",
          credentials: probe.hub ? "omit" : "same-origin",
          headers: probe.hub ? { Authorization: "Bearer " + probe.hub.token } : {},
        });
        if (res.status === 404) {
          f.path = "";
          f.uploadedAt = 0;
          f.verifiedAt = 0;
          f.restored = false;
          f.verifyErr = false;
          upload(f, draft);
          return;
        }
        if (res.ok) {
          f.restored = false;
          f.verifiedAt = Date.now();
          return;
        }
        failVerify(res.statusText || `HTTP ${res.status}`);
      } catch (err) {
        failVerify(err?.message || (globalThis.DuomuI18n?.t("pane.verifyAttachFailed") ?? "校验附件失败"));
      }
    };
    // ready: every file in a message uploaded, the failed ones tried once
    // more; a retry clicked meanwhile is waited for too. Removed files stop waiting.
    const ready = async (files, draft) => {
      await Promise.all(files.filter(needsVerify).map((f) => verifyUpload(f, draft)));
      files.filter((f) => (!f.verifyErr && f.err) || (!f.path && !f.done && !f.verifyErr)).forEach((f) => upload(f, draft));
      do await Promise.all(files.map((f) => f.done));
      while (files.some((f) => f.abort && !f.path && !f.err));
    };
    const thumbnail = (file) => file.type.startsWith("image/") ? URL.createObjectURL(file) : "";
    const restore = (draft, saved, resume) => {
      const old = new Map(draft.files.map((f) => [f.id, f]));
      draft.files = saved.map((f) => {
        const previous = old.get(f.id);
        if (previous && previous.stamp === f.stamp) { old.delete(f.id); return previous; }
        return {
          ...f, machine: draft.machine, hub: draft.hub, restored: Boolean(f.path), thumb: thumbnail(f.file),
          orig: f.orig ? { ...f.orig, thumb: thumbnail(f.orig.file) } : undefined,
        };
      });
      for (const f of old.values()) release(f);
      if (resume) for (const f of draft.files) if (!f.path && !f.err && !f.done) upload(f, draft);
    };
    const add = (list, draft) => {
      const added = list.map((file) => ({
        id: duomuShareStorage.newID(), stamp: duomuShareStorage.newID(), file, name: file.name || (globalThis.DuomuI18n?.t("pane.pastedImg") ?? "粘贴的图片.png"), size: file.size, thumb: thumbnail(file),
        machine: draft.machine, hub: draft.hub,
      }));
      draft.files.push(...added);
      for (const f of added) upload(f, draft);
      const saved = saveFiles(draft);
      draw();
      return { added, saved };
    };
    // "+" opens a menu: a photo taken now, pictures from the gallery, any file.
    const bindPicker = (i) => {
      i.addEventListener("change", () => {
        const draft = i._draft || selectDraft();
        i._draft = null;
        add([...i.files], draft);
        i.value = "";
      });
      i.addEventListener("cancel", () => { i._draft = null; });
    };
    const input = (accept, capture) => {
      const i = Object.assign(document.createElement("input"), { type: "file", hidden: true, accept, multiple: !capture });
      if (capture) i.setAttribute("capture", capture);
      bindPicker(i);
      form.append(i);
      return i;
    };
    const pick = (i, draft) => { i._draft = draft; i.click(); };
    const camera = input("image/*", "environment"), photos = input("image/*");
    // Chrome on Android shows a box that takes any file as a chooser of
    // camera, camcorder and gallery. Its file picker API opens the system
    // file manager directly; without it (before Chrome 132), a generic binary
    // type, which is no media type, leaves out the camera apps.
    const android = /Android/.test(navigator.userAgent);
    if (android) picker.accept = "application/octet-stream";
    const pickFiles = (draft) => {
      if (!android || !window.showOpenFilePicker) { pick(picker, draft); return; }
      showOpenFilePicker({ multiple: true }).then((hs) => Promise.all(hs.map((h) => h.getFile()))).then((files) => add(files, draft), (err) => {
        if (err.name !== "AbortError") (0, shared.toast)(globalThis.DuomuI18n?.t("pane.filePickerErr", { msg: err.message }) ?? ("打不开文件管理器：" + err.message), "attn");
      });
    };
    bindPicker(picker);
    (0, shared.$)(".attach", form).addEventListener("click", (e) => {
      const draft = selectDraft();
      openAttach(e.currentTarget, {
        // The native file input opens a phone camera, the page handles desktops.
        camera: () => shared.touchMQ.matches ? pick(camera, draft) : takePhoto().then((f) => f && add([f], draft), (err) => (0, shared.toast)(globalThis.DuomuI18n?.t("pane.camError", { msg: err.message }) ?? ("打不开摄像头：" + err.message), "attn")),
        photos: () => pick(photos, draft),
        files: () => pickFiles(draft),
        ...(typeof shared.openPromptLibrary === "function" ? {
          prompts: () => (0, shared.openPromptLibrary)({ form, input: (0, shared.$)("textarea", form), owner: draft }),
        } : {}),
      });
    });
    // A picture opens in the preview, where it can be edited: the edited one
    // takes its place (and is uploaded in its place), its source and edits
    // kept so it opens again where the editing stopped.
    const edit = (f, draft) => window.duomuImageEditor.open(f.orig?.thumb || f.thumb, f.edits, (msg) => (0, shared.toast)(msg, "attn")).then((r) => {
        if (!r || !draft.files.includes(f)) return null;
        if (!r.blob && !f.orig) return null; // never edited, nothing done
        f.edits = r.state;
        f.stamp = duomuShareStorage.newID();
        f.orig ||= { file: f.file, name: f.name, size: f.size, thumb: f.thumb, path: f.path };
        if (f.thumb !== f.orig.thumb) URL.revokeObjectURL(f.thumb);
        if (r.blob) {
          const name = f.orig.name.replace(/\.[^./]*$/, "") + ".png";
          Object.assign(f, { file: new File([r.blob], name, { type: r.blob.type }), name, size: r.blob.size, thumb: URL.createObjectURL(r.blob) });
          upload(f, draft);
        } else {
          // all of it undone: the picture as it came
          const o = f.orig;
          Object.assign(f, { file: o.file, name: o.name, size: o.size, thumb: o.thumb });
          if (o.path) { cancelUpload(f); Object.assign(f, { path: o.path, err: "", done: Promise.resolve() }); } else upload(f, draft);
        }
        saveFiles(draft);
        draw();
        return { url: f.thumb, alt: f.name };
      });
    const release = (f) => {
      cancelUpload(f);
      if (f.thumb) URL.revokeObjectURL(f.thumb);
      if (f.orig && f.orig.thumb !== f.thumb) URL.revokeObjectURL(f.orig.thumb);
    };
    box.addEventListener("click", (e) => {
      const draft = selectDraft(), files = draft.files;
      const shown = files[e.target.closest("[data-view]")?.dataset.view];
      if (shown) {
        const pics = files.filter((f) => f.thumb);
        const items = pics.map((f) => ({ url: f.thumb, alt: f.name, edit: () => edit(f, draft) }));
        (0, shared.openLightbox)(items, pics.indexOf(shown));
        return;
      }
      const again = files[e.target.closest("[data-retry]")?.dataset.retry];
      if (again) { upload(again, draft); saveFiles(draft); draw(); return; }
      const i = e.target.closest("[data-rm]")?.dataset.rm;
      if (i == null) return;
      const [f] = files.splice(+i, 1);
      if (f) release(f);
      saveFiles(draft);
      draw();
    });
    const ta = (0, shared.$)("textarea", form);
    const clipboardFiles = (cd) => {
      const direct = [...(cd?.files || [])];
      if (direct.length) return direct;
      const out = [];
      for (const item of cd?.items || []) {
        if (item?.kind === "file") {
          const f = item.getAsFile?.();
          if (f) out.push(f);
        }
      }
      return out;
    };
    ta.addEventListener("paste", (e) => {
      const files = clipboardFiles(e.clipboardData);
      if (!files.length) return;
      e.preventDefault();
      add(files, selectDraft());
    });
    form.addEventListener("dragover", (e) => {
      if (!e.dataTransfer?.types?.includes("Files")) return;
      e.preventDefault();
      form.classList.add("drop");
    });
    form.addEventListener("dragleave", () => form.classList.remove("drop"));
    form.addEventListener("drop", (e) => {
      form.classList.remove("drop");
      if (!e.dataTransfer?.files?.length) return;
      e.preventDefault();
      add([...e.dataTransfer.files], selectDraft());
    });
    return { add, draw, ready, release, restore };
  }
  // Until its files are up, a message being sent shows them from the box's
  // own previews, under made-up paths only this page knows; forgetLocal
  // drops them once the message is out (or back in the box).
  const LOCAL_PATH = "/collie-local/";
});
