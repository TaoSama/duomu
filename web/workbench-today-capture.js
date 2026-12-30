// Inline quick-capture for the Today page ("就地长高" / inline grow).
// Reuses the live main-chat message pipeline (sendSuper / submitSuperSay /
// pendingSays / entries / uploads / reply-opts / draftStorage).
(() => {
  const tx = (k, zh, vars) => globalThis.DuomuI18n?.t(k, vars, zh) ?? (vars ? String(zh).replace(/\{(\w+)\}/g, (_, n) => vars[n] ?? "") : zh);
  // Uses `draft-` prefix (matches app-account.js isKept without colliding with legacy `duomu.draft.` migration).
  const DRAFT_KEY = "duomu.draft-wb-capture";
  const TURN_KEY = "duomu.wbTodayCaptureTurn";
  const CLAMP_THRESHOLD_PX = 118; // ~5 lines at 14px * 1.6 line-height
  const IME_POST_GUARD_MS = 40;

  function splitAttachmentText(raw) {
    const text = String(raw || "");
    const marker = "\n\n附件：\n";
    const idx = text.lastIndexOf(marker);
    if (idx >= 0) {
      const paths = text.slice(idx + marker.length).split("\n").map((s) => s.trim()).filter(Boolean);
      return { body: text.slice(0, idx), paths };
    }
    if (text.startsWith("附件：\n")) {
      const paths = text.slice("附件：\n".length).split("\n").map((s) => s.trim()).filter(Boolean);
      return { body: "", paths };
    }
    return { body: text, paths: [] };
  }

  function fileNameFromPath(p) {
    return String(p || "").split("/").pop().replace(/^[0-9a-f]{6}-/, "") || "file";
  }

  function fmtTime(iso, tz) {
    if (!iso) return "";
    const d = new Date(iso);
    if (!Number.isFinite(d.getTime())) return "";
    try {
      const locale = globalThis.DuomuI18n?.locale?.() || "zh-CN";
      return new Intl.DateTimeFormat(locale, { hour: "2-digit", minute: "2-digit", hourCycle: "h23" }).format(d);
    } catch {
      return `${String(d.getHours()).padStart(2, "0")}:${String(d.getMinutes()).padStart(2, "0")}`;
    }
  }

  function fmtSize(bytes) {
    const n = Number(bytes) || 0;
    if (n < 1024) return `${n} B`;
    if (n < 1024 * 1024) return `${Math.round(n / 1024)} KB`;
    return `${(n / (1024 * 1024)).toFixed(1)} MB`;
  }

  // Find the user message for our active inline capture across confirmed entries
  // and optimistic/failed pendingSays (matched by entryId or client_id).
  function resolveRootEntry(turn, entries, pendingSays) {
    if (!turn) return null;
    const list = Array.isArray(entries) ? entries : [];
    const pending = Array.isArray(pendingSays) ? pendingSays : [];
    const isConfirmed = (e) => e && !e.removed && !e.pending && e.receipt?.state !== "failed" && e.receipt?.state !== "unknown";
    if (turn.entryId) {
      const confirmed = list.find((e) => isConfirmed(e) && e.id === turn.entryId);
      if (confirmed) return { entry: confirmed, pending: null };
    }
    if (turn.clientId) {
      const confirmed = list.find((e) => isConfirmed(e) && e.id && e.client_id === turn.clientId);
      if (confirmed) return { entry: confirmed, pending: null };
      const p = pending.find((e) => e && e.client_id === turn.clientId);
      if (p) return { entry: p, pending: p };
    }
    if (turn.entryId) {
      const p = pending.find((e) => e && e.id === turn.entryId);
      if (p) return { entry: p, pending: p };
    }
    return null;
  }

  // Strictly match replies belonging to our sent user message (and follow-up
  // option picks chained to those replies). Checks explicit `re.entry` first,
  // then falls back to backend-attributed `turn_reply_to` (only when `re` is absent).
  // Never pulls in unrelated concurrent replies or proactive/timer broadcasts.
  // Also reports `hasNewerUnattributedReply` so legacy hubs / old data stop spinning.
  function matchExchangeReplies(entries, rootId, pendingSays, optSettledLocal) {
    const replies = [];
    const settledMap = new Map(); // replyId -> { choice, entry }
    let hasNewerUnattributedReply = false;
    if (!rootId) return { replies, settledMap, hasNewerUnattributedReply };

    const list = Array.isArray(entries) ? entries : [];
    const pending = Array.isArray(pendingSays) ? pendingSays : [];
    const chain = new Set([rootId]);
    const userAnswersByTarget = new Map();

    const recordUserAnswer = (item) => {
      const targetId = item?.re?.entry;
      if (!targetId || item.role !== "user" || item.removed || item.receipt?.state === "failed") return;
      let arr = userAnswersByTarget.get(targetId);
      if (!arr) userAnswersByTarget.set(targetId, arr = []);
      arr.push(item);
    };

    let sawRoot = false;
    for (let i = 0; i < list.length; i++) {
      const e = list[i];
      if (!e || e.removed) continue;
      if (e.id === rootId) sawRoot = true;
      recordUserAnswer(e);
      if (e.role === "collie") {
        const reEntry = e.re?.entry || "";
        const attributedTarget = e.re ? reEntry : (e.turn_reply_to || "");
        if (attributedTarget && chain.has(attributedTarget)) {
          replies.push(e);
          if (e.id) chain.add(e.id);
        } else if (sawRoot && !e.re && !e.turn_reply_to && !e.inbox_reminder) {
          hasNewerUnattributedReply = true;
        }
      } else if (e.role === "user" && e.re?.entry && chain.has(e.re.entry)) {
        if (e.id) chain.add(e.id);
      }
    }

    for (let i = 0; i < pending.length; i++) {
      const p = pending[i];
      if (!p || p.removed || p.role !== "user" || p.receipt?.state === "failed") continue;
      if (!p.pending && p.receipt?.state !== "unknown") continue;
      recordUserAnswer(p);
    }

    for (const r of replies) {
      if (!r.id) continue;
      const opts = Array.isArray(r.options) ? r.options.map((o) => String(o || "").trim()).filter(Boolean) : [];
      if (!opts.length && !r.check) continue;
      const localSettled = optSettledLocal?.get?.(r.id);
      if (localSettled) {
        settledMap.set(r.id, { choice: localSettled.choice || localSettled.text || "", entry: null });
        continue;
      }
      if (r.auto_pick?.state === "picked" && r.auto_pick.choice) {
        settledMap.set(r.id, { choice: r.auto_pick.choice, entry: null });
        continue;
      }
      const answers = userAnswersByTarget.get(r.id) || [];
      for (const ans of answers) {
        const clean = String(ans.text || "").trim();
        if (ans.answer || !opts.length || opts.includes(clean)) {
          settledMap.set(r.id, { choice: clean, entry: ans });
          break;
        }
      }
    }

    return { replies, settledMap, hasNewerUnattributedReply };
  }

  function isSettledOption(replyEntry, settledMap, pendingSet) {
    if (!replyEntry?.id) return false;
    if (settledMap.has(replyEntry.id)) return true;
    const opts = Array.isArray(replyEntry.options) ? replyEntry.options.filter((o) => typeof o === "string" && o.trim()) : [];
    if (!opts.length && !replyEntry.check) return false;
    // If the hub pending list is populated and no longer includes this entry, treat as settled.
    if (pendingSet && !pendingSet.has(replyEntry.id)) {
      if (replyEntry.auto_pick?.state === "picked") return true;
    }
    return false;
  }

  function readStorage(storage, key) {
    try {
      const raw = storage?.getItem?.(key);
      return raw ? JSON.parse(raw) : null;
    } catch { return null; }
  }

  function writeStorage(storage, key, value) {
    try {
      if (value == null) storage?.removeItem?.(key);
      else storage?.setItem?.(key, JSON.stringify(value));
    } catch {}
  }

  function mount(deps) {
    const {
      esc, ico, toast,
      sendSuper, submitSuperSay, pendingSays, chatEntries,
      createFileBox, withFiles, getUploadTarget,
      optBusy, optSettledLocal, markJustSettled,
      cancelAutoPickOnDraft, dismissPending, renderMarkdown,
      draftStorage: draftStorageDirect, getDraftStorage, getDraftSession,
      onUpdate, onCompositionEnd,
    } = deps;

    const getStorage = () => (typeof getDraftStorage === "function" ? getDraftStorage() : draftStorageDirect) || globalThis.duomuShareStorage || null;
    const savedDraft = readStorage(globalThis.localStorage, DRAFT_KEY);
    const savedTurn = readStorage(globalThis.sessionStorage, TURN_KEY);
    const getIdbKey = () => getStorage()?.draftKey?.("wb-today-capture", "", "") || "";
    const makeId = () => {
      const st = getStorage();
      return typeof st?.newID === "function" ? st.newID() : `f${++fileSeq}`;
    };

    let fileSeq = 0;
    let draft = typeof savedDraft?.text === "string" ? savedDraft.text : "";
    const fileDraft = {
      machine: "",
      hub: null,
      files: Array.isArray(savedDraft?.files)
        ? savedDraft.files.filter((f) => f && f.path).map((f) => ({
            id: String(f.id || makeId()),
            stamp: String(f.stamp || makeId()),
            file: null,
            name: String(f.name || fileNameFromPath(f.path)),
            size: Number(f.size) || 0,
            path: String(f.path),
            uploadedAt: Number(f.uploadedAt) || 0,
            restored: Boolean(f.path),
            verifyErr: false,
            progress: 100,
            err: "",
            abort: null,
            thumb: "",
          }))
        : [],
    };
    let fileBox = null;
    function syncUploadTarget() {
      const t = typeof getUploadTarget === "function" ? getUploadTarget() : null;
      if (!t) return;
      fileDraft.machine = t.machine || "";
      fileDraft.hub = t.hub || null;
      for (const f of fileDraft.files) {
        if (f.machine === undefined) f.machine = fileDraft.machine;
        if (f.hub === undefined) f.hub = fileDraft.hub;
      }
    }
    function ensureFileBox() {
      if (fileBox) return fileBox;
      if (typeof createFileBox === "function") {
        fileBox = createFileBox(
          () => { syncUploadTarget(); return fileDraft; },
          () => renderFilesList(),
          () => persistDraft(),
        );
      }
      return fileBox;
    }
    let mode = savedTurn?.expanded ? "expanded" : ((draft || fileDraft.files.length) ? "editing" : "idle");
    let activeTurn = savedTurn?.expanded && (savedTurn.clientId || savedTurn.entryId)
      ? {
          clientId: savedTurn.clientId || "",
          entryId: savedTurn.entryId || "",
          text: savedTurn.text || "",
          at: savedTurn.at || "",
          attachments: Array.isArray(savedTurn.attachments) ? savedTurn.attachments : [],
        }
      : null;

    let expandedReplies = new Set(); // reply ids manually expanded via "展开全文"
    let writingOptEntryId = "";
    let customOptDraft = "";
    let submitting = false;
    let composing = false;
    let deferredReplyRender = false;
    let lastCompEnd = 0;
    let lastReplySig = "";
    let lastShellMode = "";
    let lastLang = "";
    let savedFocus = null;
    let savedBodyScrollTop = 0;
    let latestState = null;
    let latestTz = "";
    let draftEdited = false;
    let idbWriting = Promise.resolve();
    let idbBaseline = { text: "", reply: null, files: [], quotes: [], pastes: [] };

    let root = null;
    let fileInput = null;
    let vpResizeBound = false;

    function snapshotIdbDraft() {
      const st = getStorage();
      const empty = st?.emptyDraft ? st.emptyDraft() : { text: "", reply: null, files: [], quotes: [], pastes: [] };
      return {
        ...empty,
        text: draft,
        files: fileDraft.files.filter((f) => !f.err && (f.path || f.file)).map((f) => ({
          id: String(f.id),
          stamp: String(f.stamp || f.id),
          file: f.file instanceof Blob ? f.file : new Blob([], { type: "application/octet-stream" }),
          name: f.name,
          size: f.size,
          path: f.path || "",
          uploadedAt: Number(f.uploadedAt) || 0,
        })),
      };
    }

    function persistDraft() {
      draftEdited = true;
      const readyFiles = fileDraft.files
        .filter((f) => f.path && !f.err)
        .map((f) => ({ id: f.id, stamp: f.stamp, name: f.name, size: f.size, path: f.path, uploadedAt: Number(f.uploadedAt) || 0 }));
      if (draft || readyFiles.length) {
        writeStorage(globalThis.localStorage, DRAFT_KEY, { text: draft, files: readyFiles });
      } else {
        writeStorage(globalThis.localStorage, DRAFT_KEY, null);
      }
      const st = getStorage();
      const idbKey = getIdbKey();
      if (st?.writeDraft && idbKey && typeof getDraftSession === "function") {
        idbWriting = idbWriting.then(() => idbRestorePromise).then(async () => {
          const session = await getDraftSession();
          if (session == null) return;
          const nextSnap = snapshotIdbDraft();
          const prevSnap = idbBaseline;
          const filesChanged = st.draftFilesDiffer ? st.draftFilesDiffer(prevSnap.files, nextSnap.files) : true;
          const rec = await st.writeDraft(idbKey, session, prevSnap, nextSnap, filesChanged);
          if (rec) idbBaseline = nextSnap;
        }).catch(() => {});
      }
    }

    let idbRestoreStarted = false;
    let idbRestorePromise = Promise.resolve();
    function restoreIdbDraftOnce() {
      if (idbRestoreStarted) return idbRestorePromise;
      idbRestoreStarted = true;
      const st = getStorage();
      const idbKey = getIdbKey();
      if (!st?.getDraft || !idbKey || typeof getDraftSession !== "function") return idbRestorePromise;
      idbRestorePromise = Promise.resolve(getDraftSession()).then(async (session) => {
        if (session == null) return;
        const record = await st.getDraft(idbKey, session);
        if (!record) return;
        idbBaseline = {
          ...(st.emptyDraft ? st.emptyDraft() : { text: "", reply: null, files: [], quotes: [], pastes: [] }),
          ...record,
          files: Array.isArray(record.files) ? record.files : [],
        };
        let changed = false;
        if (!draftEdited && !draft && record.text) {
          draft = record.text;
          changed = true;
        }
        const recFiles = Array.isArray(record.files) ? record.files : [];
        if (recFiles.length) {
          syncUploadTarget();
          const byId = new Map(fileDraft.files.map((f) => [String(f.id), f]));
          const byPath = new Map(fileDraft.files.filter((f) => f.path).map((f) => [f.path, f]));
          for (const rf of recFiles) {
            const existing = byId.get(String(rf.id)) || (rf.path ? byPath.get(rf.path) : null);
            if (existing) {
              if (rf.file instanceof Blob && (!existing.file || existing.file.size === 0)) {
                existing.file = rf.file;
                if (!existing.thumb && rf.file.type?.startsWith("image/") && typeof URL?.createObjectURL === "function") {
                  try { existing.thumb = URL.createObjectURL(rf.file); changed = true; } catch {}
                }
              }
              const rfAt = Number(rf.uploadedAt) || 0;
              if (rfAt > 0 && (!existing.uploadedAt || rfAt < existing.uploadedAt)) {
                existing.uploadedAt = rfAt;
              }
              if (existing.path) existing.restored = true;
              continue;
            }
            if (draftEdited) continue;
            const item = {
              id: String(rf.id || makeId()),
              stamp: String(rf.stamp || makeId()),
              file: rf.file instanceof Blob ? rf.file : null,
              name: rf.name || fileNameFromPath(rf.path),
              size: Number(rf.size) || rf.file?.size || 0,
              path: rf.path || "",
              uploadedAt: Number(rf.uploadedAt) || 0,
              restored: Boolean(rf.path),
              verifyErr: false,
              progress: rf.path ? 100 : 0,
              err: "",
              abort: null,
              thumb: "",
              machine: fileDraft.machine,
              hub: fileDraft.hub,
            };
            if (item.file?.type?.startsWith("image/") && item.file.size > 0 && typeof URL?.createObjectURL === "function") {
              try { item.thumb = URL.createObjectURL(item.file); } catch {}
            }
            fileDraft.files.push(item);
            changed = true;
            if (!item.path && item.file) {
              const fb = ensureFileBox();
              if (fb) void fb.ready([item], fileDraft);
            }
          }
        }
        if (changed) {
          if (mode === "idle" && (draft || fileDraft.files.length)) mode = "editing";
          if (root?.isConnected) {
            if (lastShellMode !== mode) renderShell(false);
            else {
              const ta = root.querySelector("[data-wb-cap-input]");
              if (ta && !ta.value && draft) { ta.value = draft; autoSizeTextarea(ta); }
              renderFilesList();
            }
          }
        }
      }).catch(() => {});
      return idbRestorePromise;
    }

    function persistTurn() {
      if (mode === "expanded" && activeTurn) {
        const atts = Array.isArray(activeTurn.attachments)
          ? activeTurn.attachments.map(({ name, size, path, uploadedAt }) => ({ name, size, path, uploadedAt }))
          : [];
        writeStorage(globalThis.sessionStorage, TURN_KEY, {
          clientId: activeTurn.clientId || "",
          entryId: activeTurn.entryId || "",
          text: activeTurn.text || "",
          at: activeTurn.at || "",
          attachments: atts,
          expanded: true,
        });
      } else {
        writeStorage(globalThis.sessionStorage, TURN_KEY, null);
      }
    }

    function currentEntries(state) {
      const fromChat = typeof chatEntries === "function" ? chatEntries() : null;
      if (Array.isArray(fromChat) && fromChat.length) return fromChat;
      return Array.isArray(state?.entries) ? state.entries : [];
    }

    function currentPendingSays() {
      const list = typeof pendingSays === "function" ? pendingSays() : [];
      return Array.isArray(list) ? list : [];
    }

    function ensureVisibleAboveKeyboard() {
      if (!root || !root.isConnected) return;
      const active = document.activeElement;
      if (!active || !root.contains(active) || !active.matches("textarea, input")) return;
      if (typeof root.scrollIntoView === "function") {
        root.scrollIntoView({ block: "nearest", inline: "nearest" });
      }
    }

    function bindViewportListener() {
      if (vpResizeBound || typeof window === "undefined") return;
      vpResizeBound = true;
      window.visualViewport?.addEventListener?.("resize", ensureVisibleAboveKeyboard);
    }

    function autoSizeTextarea(ta) {
      if (!ta) return;
      ta.style.height = "auto";
      const h = Math.max(21, Math.min(96, ta.scrollHeight || 21));
      ta.style.height = h + "px";
      ta.closest(".wb-cap-bar")?.classList.toggle("is-multiline", h > 28 || ta.value.includes("\n"));
    }

    function syncSendButton() {
      if (!root) return;
      const btn = root.querySelector("[data-wb-cap-send]");
      if (!btn) return;
      const hasReady = draft.trim().length > 0 || fileDraft.files.some((f) => (f.path && !f.err) || f.verifyErr);
      const uploading = fileDraft.files.some((f) => !f.path && !f.err);
      btn.disabled = submitting || uploading || !hasReady;
    }

    function renderFilesList() {
      if (!root) return;
      const host = root.querySelector("[data-wb-cap-files]");
      if (!host) return;
      if (!fileDraft.files.length) {
        host.hidden = true;
        host.innerHTML = "";
        syncSendButton();
        return;
      }
      host.hidden = false;
      const rmAria = esc(tx("wb.capRemoveFileAria", "移除附件"));
      const retryAria = esc(tx("wb.capRetryUploadAria", "重传附件"));
      host.innerHTML = fileDraft.files.map((f) => {
        const status = f.err
          ? tx("wb.capUploadFailed", "上传失败")
          : f.path
            ? fmtSize(f.size)
            : (f.progress > 0 && f.progress < 100 ? `${f.progress}%` : tx("wb.capUploading", "上传中"));
        const iconPart = f.thumb
          ? `<img src="${esc(f.thumb)}" alt="">`
          : ico("file-text");
        return `<span class="file ${f.err ? "err" : f.path ? "" : "busy"}" title="${esc(f.err || f.name)}">
          ${iconPart}
          <span class="fn">${esc(f.name)}</span>
          <span class="fs">${esc(status)}</span>
          ${f.err ? `<button type="button" data-wb-cap-file-retry="${esc(f.id)}" aria-label="${retryAria}">${ico("rotate-cw")}</button>` : ""}
          <button type="button" data-wb-cap-file-rm="${esc(f.id)}" aria-label="${rmAria}">${ico("x")}</button>
        </span>`;
      }).join("");
      syncSendButton();
    }

    function addSelectedFiles(fileList) {
      const incoming = Array.from(fileList || []);
      if (!incoming.length) return;
      if (mode === "idle") {
        mode = "editing";
        renderShell(true);
      }
      syncUploadTarget();
      const fb = ensureFileBox();
      if (fb) {
        fb.add(incoming, fileDraft);
        return;
      }
      for (const file of incoming) {
        fileDraft.files.push({
          id: makeId(),
          stamp: makeId(),
          file,
          name: file.name || "file",
          size: file.size || 0,
          path: "",
          uploadedAt: 0,
          restored: false,
          verifyErr: false,
          progress: 0,
          err: tx("wb.capUploadFailed", "上传失败"),
          abort: null,
          thumb: "",
        });
      }
      renderFilesList();
      persistDraft();
    }

    function clearFiles() {
      const fb = ensureFileBox();
      for (const f of fileDraft.files) {
        if (fb) {
          fb.release(f);
        } else {
          f.abort?.abort();
          if (f.thumb && typeof URL?.revokeObjectURL === "function") {
            try { URL.revokeObjectURL(f.thumb); } catch {}
          }
        }
      }
      fileDraft.files = [];
    }

    function renderReplyContentHTML(text) {
      if (typeof renderMarkdown === "function") {
        try {
          return `<div class="wb-cap-md md">${renderMarkdown(text || "")}</div>`;
        } catch {}
      }
      return `<p class="wb-cap-reply-text">${esc(text || "")}</p>`;
    }

    function replyOptionsHTML(reply, settledMap, pendingSet) {
      if (!reply?.id) return "";
      const opts = Array.isArray(reply.options) ? reply.options.map((o) => String(o || "").trim()).filter(Boolean) : [];
      if (!opts.length && !reply.check) return "";

      const settled = settledMap.get(reply.id);
      if (settled || isSettledOption(reply, settledMap, pendingSet)) {
        const label = settled?.choice
          ? tx("wb.capSettled", "已选：{choice}", { choice: settled.choice })
          : tx("wb.capSettledDone", "已处理");
        return `<div class="wb-cap-settled">${ico("check")}<span>${esc(label)}</span></div>`;
      }

      const busy = !!optBusy?.has?.(reply.id);
      const dis = busy ? " disabled" : "";

      if (opts.length) {
        const buttons = opts.map((o) =>
          `<button type="button" class="reply-opt" data-wb-cap-opt="${esc(o)}" data-entry="${esc(reply.id)}"${dis}>${esc(o)}</button>`
        ).join("");
        const writeOpen = writingOptEntryId === reply.id;
        const writeLabel = tx("chat.writeOwn", "自己写");
        const writeBtn = `<button type="button" class="reply-opt-write" data-wb-cap-write="${esc(reply.id)}" aria-expanded="${writeOpen ? "true" : "false"}"${dis}>${ico("pencil")}<span>${esc(writeLabel)}</span></button>`;
        const customBox = writeOpen
          ? `<form class="wb-cap-custom-form" data-wb-cap-custom-form="${esc(reply.id)}">
              <div class="wb-cap-bar wb-cap-bar-nested">
                <div class="wb-cap-bar-row">
                  <textarea class="wb-cap-input" data-wb-cap-custom-input rows="1" placeholder="${esc(tx("wb.capCustomPlaceholder", "输入回复…"))}">${esc(customOptDraft)}</textarea>
                  <button type="submit" class="send has-circle" data-wb-cap-custom-send${customOptDraft.trim() ? "" : " disabled"} aria-label="${esc(tx("wb.capSendAria", "发送"))}"><span class="send-circle">${ico("arrow-up")}</span></button>
                </div>
              </div>
            </form>`
          : "";
        return `<div class="reply-opts wb-cap-opts" data-entry="${esc(reply.id)}"${busy ? ' data-busy="1"' : ""}>${buttons}${writeBtn}</div>${customBox}`;
      }

      if (reply.check) {
        return `<div class="reply-opts reply-check wb-cap-opts" data-entry="${esc(reply.id)}">
          <button type="button" class="reply-ack" data-wb-cap-ack="${esc(reply.id)}"${dis}>${ico("check")}<span>${esc(tx("chat.ack", "已看"))}</span></button>
        </div>`;
      }
      return "";
    }

    function applyLongReplyClamps() {
      if (!root) return;
      const blocks = root.querySelectorAll("[data-wb-cap-reply-block]");
      for (const block of blocks) {
        const id = block.dataset.wbCapReplyBlock;
        const textWrap = block.querySelector("[data-wb-cap-reply-body]");
        const btn = block.querySelector("[data-wb-cap-expand]");
        if (!textWrap || !btn) continue;
        const isOpen = expandedReplies.has(id);
        textWrap.classList.remove("is-clamped");
        const tall = textWrap.scrollHeight > CLAMP_THRESHOLD_PX;
        if (!tall) {
          btn.hidden = true;
          continue;
        }
        textWrap.classList.toggle("is-clamped", !isOpen);
        btn.hidden = false;
        btn.textContent = isOpen
          ? tx("wb.capCollapseText", "收起全文")
          : tx("wb.capExpand", "展开全文");
        btn.setAttribute("aria-expanded", String(isOpen));
      }
    }

    function renderReplyRegion(state, tz) {
      if (!root || mode !== "expanded" || !activeTurn) return;
      if (composing) {
        deferredReplyRender = true;
        return;
      }
      deferredReplyRender = false;
      const region = root.querySelector("[data-wb-cap-reply-region]");
      if (!region) return;

      const entries = currentEntries(state);
      const pendingList = currentPendingSays();
      const resolved = resolveRootEntry(activeTurn, entries, pendingList);
      if (resolved?.entry?.id && resolved.entry.id !== activeTurn.entryId) {
        activeTurn.entryId = resolved.entry.id;
        persistTurn();
      }
      // If a turn is no longer in entries or in-memory pendingSays after reload (and not actively submitting),
      // surface it as delivery-unconfirmed (`unknown`) so the user can idempotently retry instead of spinning forever.
      const fallbackState = submitting ? "sending" : (activeTurn.entryId ? "delivered" : "unknown");
      const rootEntry = resolved?.entry || {
        id: activeTurn.entryId,
        client_id: activeTurn.clientId,
        text: activeTurn.text,
        at: activeTurn.at,
        receipt: { state: fallbackState },
      };

      const pendingSet = new Set((state?.pending || []).map((p) => p?.id).filter(Boolean));
      const { replies, settledMap, hasNewerUnattributedReply } = matchExchangeReplies(entries, rootEntry.id, pendingList, optSettledLocal);
      const rState = rootEntry.receipt?.state || (resolved?.pending?.pending ? "sending" : "");
      const lang = globalThis.DuomuI18n?.getLang?.() || "zh";

      const sig = JSON.stringify([
        lang,
        rootEntry.id || "",
        rootEntry.client_id || "",
        rootEntry.text || "",
        rState,
        rootEntry.receipt?.reason || "",
        hasNewerUnattributedReply,
        replies.map((r) => [
          r.id, r.text, r.at, r.options, r.check,
          r.auto_pick?.state || "",
          settledMap.get(r.id)?.choice || "",
          !!optBusy?.has?.(r.id),
        ]),
        [...expandedReplies].sort(),
        writingOptEntryId,
      ]);

      if (sig === lastReplySig) return;
      lastReplySig = sig;

      const prevBody = region.querySelector("[data-wb-cap-body]");
      const prevScrollTop = (prevBody && prevBody.scrollTop > 0) ? prevBody.scrollTop : savedBodyScrollTop;

      const parsed = splitAttachmentText(rootEntry.text || activeTurn.text || "");
      const attNames = parsed.paths.map((p) => {
        const hit = (activeTurn.attachments || []).find((a) => a.path === p);
        return hit?.name || fileNameFromPath(p);
      });
      const cleanBody = parsed.body.trim();
      const displayPrompt = cleanBody
        ? (attNames.length ? `${cleanBody} · ${tx("wb.capAttachedCount", "含 {n} 个附件", { n: attNames.length })}` : cleanBody)
        : (attNames.length ? attNames.join("、") : String(rootEntry.text || ""));
      const timeStr = fmtTime(rootEntry.at || activeTurn.at, tz);

      let bodyInner = `<div class="wb-cap-prompt-line">
        <span class="wb-cap-prompt-txt">${esc(displayPrompt)}</span>
        ${timeStr ? `<time class="wb-cap-time">${esc(timeStr)}</time>` : ""}
      </div>`;

      if (replies.length) {
        bodyInner += replies.map((r, idx) => {
          const isLatest = idx === replies.length - 1;
          return `<div class="wb-cap-reply-item${isLatest ? " is-latest" : ""}" data-wb-cap-reply-block="${esc(r.id || String(idx))}">
            <div class="wb-cap-reply-body" data-wb-cap-reply-body>${renderReplyContentHTML(r.text)}</div>
            <button type="button" class="wb-cap-expand-btn" data-wb-cap-expand="${esc(r.id || String(idx))}" aria-expanded="false" hidden>${esc(tx("wb.capExpand", "展开全文"))}</button>
            ${replyOptionsHTML(r, settledMap, pendingSet)}
          </div>`;
        }).join("");
      } else if (rState === "failed" || rState === "unknown") {
        const pillLabel = rState === "failed" ? tx("wb.capFailed", "发送失败") : tx("wb.capUnknown", "未确认送达");
        const reason = rootEntry.receipt?.reason || "";
        // Only explicit `failed` rejections may edit & re-send with a new client_id;
        // `unknown` (lost response) must only retry with the original client_id to prevent duplicates.
        const canEdit = rState === "failed" && !rootEntry.id;
        bodyInner += `<div class="wb-cap-status-row">
          <span class="pill bad">${esc(pillLabel)}</span>
          ${reason ? `<span>${esc(reason)}</span>` : ""}
        </div>
        <div class="wb-cap-err-acts">
          <button type="button" class="btn small" data-wb-cap-retry>${esc(tx("wb.capRetry", "重试"))}</button>
          ${canEdit ? `<button type="button" class="btn small ghost" data-wb-cap-edit>${esc(tx("wb.capEdit", "改字"))}</button>` : ""}
        </div>`;
      } else if (rState !== "sending" && hasNewerUnattributedReply) {
        bodyInner += `<div class="wb-cap-status-row" data-wb-cap-legacy-hint>
          <span class="wb-cap-legacy-hint">${esc(tx("wb.capLegacyHint", "主对话已有新回复"))}</span>
        </div>`;
      } else {
        const statusLabel = rState === "sending"
          ? tx("wb.capSending", "发送中")
          : tx("wb.capProcessing", "处理中");
        bodyInner += `<div class="wb-cap-status-row">
          <span class="pill info busy">${esc(statusLabel)}</span>
        </div>`;
      }

      const openHref = rootEntry.id
        ? `#/collie?entry=${encodeURIComponent(rootEntry.id)}`
        : "#/collie";

      region.innerHTML = `<div class="wb-cap-body" data-wb-cap-body>${bodyInner}</div>
        <div class="wb-cap-foot">
          <a class="wb-cap-link" href="${esc(openHref)}" data-wb-cap-open-chat>${esc(tx("wb.capOpenChat", "在对话里看"))}${ico("arrow-up-right")}</a>
          <button type="button" class="wb-cap-quiet-btn" data-wb-cap-collapse>${esc(tx("wb.capCollapse", "收起"))}</button>
        </div>`;

      applyLongReplyClamps();
      if (prevScrollTop > 0) {
        const nextBody = region.querySelector("[data-wb-cap-body]");
        if (nextBody) nextBody.scrollTop = prevScrollTop;
      }
      if (writingOptEntryId) {
        const cta = region.querySelector("[data-wb-cap-custom-input]");
        if (cta) {
          autoSizeTextarea(cta);
          cta.focus({ preventScroll: true });
        }
      }
    }

    function editorHTML(placeholder) {
      const hasReady = draft.trim().length > 0 || fileDraft.files.some((f) => (f.path && !f.err) || f.verifyErr);
      const uploading = fileDraft.files.some((f) => !f.path && !f.err);
      return `<form class="wb-cap-bar" data-wb-cap-form>
        <div class="wb-cap-files" data-wb-cap-files hidden></div>
        <div class="wb-cap-bar-row">
          <button type="button" class="wb-cap-plus" data-wb-cap-attach aria-label="${esc(tx("wb.capAttachAria", "添加附件"))}" title="${esc(tx("wb.capAttachAria", "添加附件"))}">${ico("plus")}</button>
          <textarea class="wb-cap-input" data-wb-cap-input rows="1" placeholder="${esc(placeholder)}" aria-label="${esc(tx("wb.captureText", "记一笔、加个待办，或者问 Duomu"))}"></textarea>
          <button type="submit" class="send has-circle" data-wb-cap-send${!submitting && !uploading && hasReady ? "" : " disabled"} aria-label="${esc(tx("wb.capSendAria", "发送"))}"><span class="send-circle">${ico("arrow-up")}</span></button>
        </div>
      </form>`;
    }

    function renderShell(focusInput = false) {
      if (!root) return;
      const lang = globalThis.DuomuI18n?.getLang?.() || "zh";
      const prevTa = root.querySelector("[data-wb-cap-input]");
      const keepFocus = focusInput || (prevTa && document.activeElement === prevTa);
      const selStart = prevTa ? prevTa.selectionStart : null;
      const selEnd = prevTa ? prevTa.selectionEnd : null;

      // Replacing DOM nodes drops any active browser composition without firing compositionend.
      composing = false;
      deferredReplyRender = false;
      lastShellMode = mode;
      lastLang = lang;
      lastReplySig = "";

      if (mode === "idle") {
        root.className = "wb-cap-wrap";
        root.dataset.capMode = "idle";
        root.innerHTML = `<button type="button" class="wb-agenda-capture" data-wb-cap-open aria-label="${esc(tx("wb.captureAria", "打开 Duomu 对话"))}">${ico("plus")}<span>${esc(tx("wb.captureText", "记一笔、加个待办，或者问 Duomu"))}</span></button>`;
        return;
      }

      if (mode === "editing") {
        root.className = "wb-cap-wrap";
        root.dataset.capMode = "editing";
        root.innerHTML = editorHTML(tx("wb.captureText", "记一笔、加个待办，或者问 Duomu"));
      } else {
        root.className = "wb-cap-wrap";
        root.dataset.capMode = "expanded";
        root.innerHTML = `<div class="wb-cap-expanded">
          ${editorHTML(tx("wb.capFollowPlaceholder", "继续补充，或再问一句"))}
          <div class="wb-cap-reply-region" data-wb-cap-reply-region></div>
        </div>`;
      }

      const ta = root.querySelector("[data-wb-cap-input]");
      if (ta) {
        ta.value = draft;
        autoSizeTextarea(ta);
        if (keepFocus) {
          ta.focus({ preventScroll: true });
          if (selStart !== null && selEnd !== null && !focusInput) {
            try { ta.setSelectionRange(selStart, selEnd); } catch {}
          }
          ensureVisibleAboveKeyboard();
        }
      }
      renderFilesList();
      if (mode === "expanded") {
        renderReplyRegion(latestState, latestTz);
      }
    }

    async function doSend() {
      if (submitting) return;
      if (!draft.trim() && !fileDraft.files.length) return;

      submitting = true;
      syncSendButton();
      // Wait for initial IndexedDB hydration so restored attachments carry their local File blobs
      // into main chat's HEAD verify + transparent 404 re-upload pipeline (withFiles / bindFiles.ready).
      try { await idbRestorePromise; } catch {}

      const cleanText = draft.trim();
      if (!cleanText && !fileDraft.files.length) {
        submitting = false;
        syncSendButton();
        return;
      }

      let finalText = cleanText;
      let sentAttachments = [];
      if (fileDraft.files.length) {
        syncUploadTarget();
        const fb = ensureFileBox();
        if (fb && typeof withFiles === "function") {
          try {
            finalText = await withFiles(fb, fileDraft.files, cleanText, fileDraft);
          } catch (err) {
            submitting = false;
            renderFilesList();
            toast?.(err?.message || tx("pane.filesFailed", "有文件没传上去，点 ↻ 重传或移除后再发"), "attn");
            return;
          }
        } else {
          const uploading = fileDraft.files.some((f) => !f.path && !f.err);
          if (uploading) {
            submitting = false;
            syncSendButton();
            toast?.(tx("wb.capWaitUpload", "等待附件上传完成…"), "info");
            return;
          }
          if (fileDraft.files.some((f) => f.err || !f.path)) {
            submitting = false;
            renderFilesList();
            toast?.(tx("pane.filesFailed", "有文件没传上去，点 ↻ 重传或移除后再发"), "attn");
            return;
          }
          finalText = `${cleanText ? cleanText + "\n\n" : ""}附件：\n${fileDraft.files.map((f) => f.path).join("\n")}`;
        }
        sentAttachments = fileDraft.files.map((f) => ({
          name: f.name,
          size: f.size,
          path: f.path,
          uploadedAt: Number(f.uploadedAt) || Date.now(),
          file: f.file instanceof Blob ? f.file : null,
        }));
      }

      draft = "";
      clearFiles();
      persistDraft();
      expandedReplies.clear();
      writingOptEntryId = "";
      customOptDraft = "";

      const prevTurn = activeTurn;
      const wasExpanded = mode === "expanded" && lastShellMode === "expanded" && !!root?.querySelector("[data-wb-cap-reply-region]");
      // Switch immediately to expanded view (only latest turn expanded; previous stays in main chat).
      mode = "expanded";
      activeTurn = { clientId: "", entryId: "", text: finalText, at: new Date().toISOString(), attachments: sentAttachments };
      persistTurn();
      if (wasExpanded) {
        const ta = root.querySelector("[data-wb-cap-input]");
        if (ta) { ta.value = ""; autoSizeTextarea(ta); }
        renderFilesList();
        lastReplySig = "";
        renderReplyRegion(latestState, latestTz);
      } else {
        renderShell(false);
      }

      let preSendAborted = false;
      try {
        const prevLen = currentPendingSays().length;
        const sendPromise = sendSuper(finalText, null, finalText, null, { mentions: false });
        // sendSuper pushes the optimistic entry synchronously with its client_id before awaiting network.
        const pendingNow = currentPendingSays();
        if (pendingNow.length > prevLen) {
          const optimistic = pendingNow[pendingNow.length - 1];
          if (optimistic?.client_id) {
            activeTurn.clientId = optimistic.client_id;
            activeTurn.at = optimistic.at || activeTurn.at;
            persistTurn();
          }
        }
        const sent = await sendPromise;
        if (sent) {
          activeTurn = {
            clientId: sent.client_id || activeTurn.clientId || "",
            entryId: sent.id || "",
            text: sent.text || finalText,
            at: sent.at || activeTurn.at || new Date().toISOString(),
            attachments: sentAttachments,
          };
          persistTurn();
        }
      } catch (err) {
        // Restore draft & attachments on pre-send throw so user never loses them.
        if (!activeTurn?.clientId) {
          preSendAborted = true;
          draft = draft.trim() && cleanText ? `${cleanText}\n${draft.trim()}` : (cleanText || draft);
          syncUploadTarget();
          for (const att of sentAttachments) {
            if (!fileDraft.files.some((f) => f.path === att.path)) {
              fileDraft.files.push({
                id: makeId(),
                stamp: makeId(),
                file: att.file instanceof Blob ? att.file : null,
                name: att.name,
                size: att.size,
                path: att.path,
                uploadedAt: Number(att.uploadedAt) || 0,
                restored: Boolean(att.path),
                verifyErr: false,
                progress: 100,
                err: "",
                abort: null,
                thumb: "",
                machine: fileDraft.machine,
                hub: fileDraft.hub,
              });
            }
          }
          persistDraft();
          activeTurn = prevTurn;
          mode = prevTurn ? "expanded" : "editing";
          persistTurn();
          toast?.(err?.message || tx("wb.capFailed", "发送失败"), "attn");
        }
      } finally {
        submitting = false;
        if (preSendAborted) {
          renderShell(false);
        } else {
          // Never rebuild the input DOM here: the user may be mid-IME composition on the next message!
          syncSendButton();
          lastReplySig = "";
          renderReplyRegion(latestState, latestTz);
        }
        onUpdate?.();
      }
    }

    async function handleOptionClick(entryId, optText, isAnswer) {
      if (!entryId || !optText || optBusy?.has?.(entryId)) return;
      optBusy?.add?.(entryId);
      lastReplySig = "";
      renderReplyRegion(latestState, latestTz);
      const entries = currentEntries(latestState);
      const target = entries.find((x) => x?.id === entryId);
      markJustSettled?.(entryId);
      try {
        const sent = await sendSuper(
          optText,
          { entry: entryId, who: "Duomu", text: target?.text || "", ...(target?.topic ? { topic: target.topic } : {}) },
          optText,
          null,
          { answer: !!isAnswer, pick: !isAnswer }
        );
        if (sent?.receipt?.state === "queued" || sent?.id) {
          optSettledLocal?.set?.(entryId, { id: entryId, status: "done", choice: optText });
        }
      } catch (err) {
        toast?.(err?.message || tx("wb.capFailed", "发送失败"), "attn");
      } finally {
        optBusy?.delete?.(entryId);
        writingOptEntryId = "";
        customOptDraft = "";
        lastReplySig = "";
        renderReplyRegion(latestState, latestTz);
        onUpdate?.();
      }
    }

    async function handleRetry() {
      if (!activeTurn || typeof submitSuperSay !== "function") return;
      const pendingList = currentPendingSays();
      const resolved = resolveRootEntry(activeTurn, currentEntries(latestState), pendingList);
      let targetPending = resolved?.pending || null;
      // Post-reload recovery: recreate the pending record reusing the EXACT original client_id.
      if (!targetPending && !resolved?.entry?.id && activeTurn.clientId) {
        targetPending = {
          id: "",
          client_id: activeTurn.clientId,
          role: "user",
          text: activeTurn.text || "",
          at: activeTurn.at || new Date().toISOString(),
          pending: true,
          re: null,
          body: { re: "" },
          receipt: { state: "sending" },
        };
        pendingList.push(targetPending);
      }
      if (!targetPending) return;
      submitting = true;
      lastReplySig = "";
      renderReplyRegion(latestState, latestTz);
      try {
        await submitSuperSay(targetPending);
        if (targetPending.id) {
          activeTurn.entryId = targetPending.id;
          persistTurn();
        }
      } finally {
        submitting = false;
        lastReplySig = "";
        renderReplyRegion(latestState, latestTz);
        onUpdate?.();
      }
    }

    function handleEditFailed() {
      if (!activeTurn) return;
      const list = currentPendingSays();
      const resolved = resolveRootEntry(activeTurn, currentEntries(latestState), list);
      if (resolved?.entry?.receipt?.state !== "failed" || resolved?.entry?.id) return;
      const idx = list.findIndex((p) => p && p.client_id === activeTurn.clientId);
      const item = idx >= 0 ? list[idx] : null;
      const rawText = item?.text || activeTurn.text || "";
      if (idx >= 0) list.splice(idx, 1);

      const { body, paths } = splitAttachmentText(rawText);
      const oldText = body.trim();
      const curDraft = draft.trim();
      draft = oldText && curDraft ? `${oldText}\n${curDraft}` : (oldText || draft);

      // Restore failed turn's attachments without losing any newly attached files.
      syncUploadTarget();
      const savedAtts = Array.isArray(activeTurn.attachments) && activeTurn.attachments.length
        ? activeTurn.attachments
        : paths.map((p) => ({ name: fileNameFromPath(p), size: 0, path: p, uploadedAt: 0 }));
      const restored = [];
      for (const att of savedAtts) {
        if (!att?.path || fileDraft.files.some((f) => f.path === att.path) || restored.some((f) => f.path === att.path)) continue;
        restored.push({
          id: makeId(),
          stamp: makeId(),
          file: att.file instanceof Blob ? att.file : null,
          name: att.name || fileNameFromPath(att.path),
          size: Number(att.size) || 0,
          path: att.path,
          uploadedAt: Number(att.uploadedAt) || 0,
          restored: Boolean(att.path),
          verifyErr: false,
          progress: 100,
          err: "",
          abort: null,
          thumb: "",
          machine: fileDraft.machine,
          hub: fileDraft.hub,
        });
      }
      if (restored.length) fileDraft.files = [...restored, ...fileDraft.files];

      persistDraft();
      activeTurn = null;
      mode = "editing";
      persistTurn();
      renderShell(true);
      onUpdate?.();
    }

    function createRoot() {
      if (root) return root;
      root = document.createElement("div");
      root.className = "wb-cap-wrap";

      fileInput = document.createElement("input");
      fileInput.type = "file";
      fileInput.multiple = true;
      fileInput.hidden = true;
      fileInput.addEventListener("change", () => {
        if (fileInput.files?.length) addSelectedFiles(fileInput.files);
        fileInput.value = "";
      });

      root.addEventListener("compositionstart", (e) => {
        if (e.target?.matches?.("textarea")) composing = true;
      });
      root.addEventListener("compositionend", (e) => {
        if (e.target?.matches?.("textarea")) {
          composing = false;
          lastCompEnd = Date.now();
          if (deferredReplyRender) {
            deferredReplyRender = false;
            renderReplyRegion(latestState, latestTz);
          }
          onCompositionEnd?.();
        }
      });

      root.addEventListener("focusout", (e) => {
        if (e.target?.matches?.("textarea") && composing) {
          composing = false;
          if (deferredReplyRender) {
            deferredReplyRender = false;
            renderReplyRegion(latestState, latestTz);
          }
          onCompositionEnd?.();
        }
      });

      root.addEventListener("focusin", (e) => {
        if (e.target?.matches?.("textarea")) {
          ensureVisibleAboveKeyboard();
        }
      });

      root.addEventListener("input", (e) => {
        const ta = e.target;
        if (ta?.matches?.("[data-wb-cap-input]")) {
          draft = ta.value;
          persistDraft();
          autoSizeTextarea(ta);
          syncSendButton();
        } else if (ta?.matches?.("[data-wb-cap-custom-input]")) {
          customOptDraft = ta.value;
          autoSizeTextarea(ta);
          const btn = ta.closest("form")?.querySelector("[data-wb-cap-custom-send]");
          if (btn) btn.disabled = !customOptDraft.trim();
        }
      });

      root.addEventListener("keydown", (e) => {
        const ta = e.target;
        if (!ta?.matches?.("textarea")) return;
        if (e.key === "Escape" && mode === "editing" && !draft.trim() && !fileDraft.files.length) {
          e.preventDefault();
          mode = "idle";
          renderShell(false);
          return;
        }
        if (e.key === "Enter" && !e.shiftKey) {
          if (e.isComposing || e.keyCode === 229 || composing || (Date.now() - lastCompEnd) < IME_POST_GUARD_MS) {
            return;
          }
          e.preventDefault();
          ta.closest("form")?.requestSubmit?.();
        }
      });

      root.addEventListener("submit", (e) => {
        const form = e.target;
        if (form?.matches?.("[data-wb-cap-form]")) {
          e.preventDefault();
          void doSend();
        } else if (form?.matches?.("[data-wb-cap-custom-form]")) {
          e.preventDefault();
          const entryId = form.dataset.wbCapCustomForm;
          const val = customOptDraft.trim();
          if (entryId && val) void handleOptionClick(entryId, val, true);
        }
      });

      root.addEventListener("click", (e) => {
        if (e.target.closest("[data-wb-cap-open]")) {
          e.stopPropagation();
          mode = "editing";
          renderShell(true);
          return;
        }
        if (e.target.closest("[data-wb-cap-attach]")) {
          fileInput.click();
          return;
        }
        const rmBtn = e.target.closest("[data-wb-cap-file-rm]");
        if (rmBtn) {
          const id = String(rmBtn.dataset.wbCapFileRm || "");
          const idx = fileDraft.files.findIndex((f) => String(f.id) === id);
          if (idx >= 0) {
            const [f] = fileDraft.files.splice(idx, 1);
            const fb = ensureFileBox();
            if (fb) {
              fb.release(f);
            } else {
              f.abort?.abort();
              if (f.thumb && typeof URL?.revokeObjectURL === "function") {
                try { URL.revokeObjectURL(f.thumb); } catch {}
              }
            }
            renderFilesList();
            persistDraft();
          }
          return;
        }
        const retryFileBtn = e.target.closest("[data-wb-cap-file-retry]");
        if (retryFileBtn) {
          const id = String(retryFileBtn.dataset.wbCapFileRetry || "");
          const f = fileDraft.files.find((x) => String(x.id) === id);
          if (f) {
            syncUploadTarget();
            const fb = ensureFileBox();
            if (fb) void fb.ready([f], fileDraft);
          }
          return;
        }
        if (e.target.closest("[data-wb-cap-collapse]")) {
          // Collapse back to pure idle bar (or editing if user has unsent draft).
          // Later replies will NOT auto-expand or steal focus.
          activeTurn = null;
          writingOptEntryId = "";
          customOptDraft = "";
          expandedReplies.clear();
          mode = draft.trim() || fileDraft.files.length ? "editing" : "idle";
          persistTurn();
          renderShell(false);
          return;
        }
        const expandBtn = e.target.closest("[data-wb-cap-expand]");
        if (expandBtn) {
          const id = expandBtn.dataset.wbCapExpand;
          if (!expandedReplies.delete(id)) expandedReplies.add(id);
          applyLongReplyClamps();
          return;
        }
        const optBtn = e.target.closest("[data-wb-cap-opt]");
        if (optBtn) {
          void handleOptionClick(optBtn.dataset.entry, optBtn.dataset.wbCapOpt, false);
          return;
        }
        const writeBtn = e.target.closest("[data-wb-cap-write]");
        if (writeBtn) {
          const id = writeBtn.dataset.wbCapWrite;
          if (!id || optBusy?.has?.(id)) return;
          if (writingOptEntryId === id) {
            writingOptEntryId = "";
            lastReplySig = "";
            renderReplyRegion(latestState, latestTz);
            return;
          }
          Promise.resolve(cancelAutoPickOnDraft ? cancelAutoPickOnDraft(id) : true).then((ok) => {
            if (!ok) return;
            writingOptEntryId = id;
            customOptDraft = "";
            lastReplySig = "";
            renderReplyRegion(latestState, latestTz);
          });
          return;
        }
        const ackBtn = e.target.closest("[data-wb-cap-ack]");
        if (ackBtn) {
          const id = ackBtn.dataset.wbCapAck;
          if (id) {
            dismissPending?.(id);
            optSettledLocal?.set?.(id, { id, status: "done", choice: tx("chat.ack", "已看") });
            lastReplySig = "";
            renderReplyRegion(latestState, latestTz);
          }
          return;
        }
        if (e.target.closest("[data-wb-cap-retry]")) {
          void handleRetry();
          return;
        }
        if (e.target.closest("[data-wb-cap-edit]")) {
          e.stopPropagation();
          handleEditFailed();
          return;
        }
      });

      // Collapse an empty editing bar when tapping outside it.
      document.addEventListener("click", (e) => {
        if (mode !== "editing" || !root?.isConnected) return;
        if (draft.trim() || fileDraft.files.length || composing) return;
        if (root.contains(e.target) || e.composedPath?.().includes(root) || e.target === fileInput) return;
        mode = "idle";
        renderShell(false);
      });

      bindViewportListener();
      restoreIdbDraftOnce();
      renderShell(false);
      return root;
    }

    function beforeRepaint() {
      if (!root) { savedFocus = null; savedBodyScrollTop = 0; return; }
      const bodyEl = root.querySelector("[data-wb-cap-body]");
      savedBodyScrollTop = bodyEl ? bodyEl.scrollTop : 0;
      const active = document.activeElement;
      if (active && root.contains(active)) {
        const isMain = active.matches?.("[data-wb-cap-input]");
        const isCustom = active.matches?.("[data-wb-cap-custom-input]");
        savedFocus = {
          selector: isMain ? "[data-wb-cap-input]" : isCustom ? "[data-wb-cap-custom-input]" : null,
          start: active.selectionStart ?? null,
          end: active.selectionEnd ?? null,
        };
      } else {
        savedFocus = null;
      }
    }

    function attach(slot, state, tz) {
      latestState = state;
      latestTz = tz || latestTz;
      if (!slot) return;
      const el = createRoot();
      const lang = globalThis.DuomuI18n?.getLang?.() || "zh";
      if (lastShellMode !== mode || lastLang !== lang) {
        renderShell(false);
      }
      slot.replaceWith(el);
      if (mode === "expanded") {
        renderReplyRegion(state, tz);
        if (savedBodyScrollTop > 0) {
          const bodyEl = el.querySelector("[data-wb-cap-body]");
          if (bodyEl) bodyEl.scrollTop = savedBodyScrollTop;
        }
      }
      savedBodyScrollTop = 0;
      if (savedFocus?.selector) {
        const ta = el.querySelector(savedFocus.selector);
        if (ta) {
          ta.focus({ preventScroll: true });
          if (savedFocus.start !== null && savedFocus.end !== null) {
            try { ta.setSelectionRange(savedFocus.start, savedFocus.end); } catch {}
          }
        }
      }
      savedFocus = null;
    }

    function sync(state, tz) {
      latestState = state;
      latestTz = tz || latestTz;
      if (!root || !root.isConnected) return;
      const lang = globalThis.DuomuI18n?.getLang?.() || "zh";
      if (lastLang !== lang) {
        renderShell(false);
        return;
      }
      // Never auto-expand when collapsed/idle! Only update when currently expanded.
      if (mode === "expanded") {
        renderReplyRegion(state, tz);
      }
    }

    function detach() {
      savedFocus = null;
    }

    function reset() {
      clearFiles();
      draft = "";
      activeTurn = null;
      mode = "idle";
      expandedReplies.clear();
      writingOptEntryId = "";
      customOptDraft = "";
      composing = false;
      lastReplySig = "";
      persistDraft();
      persistTurn();
      if (root) renderShell(false);
    }

    return {
      beforeRepaint,
      attach,
      sync,
      detach,
      reset,
      isComposing: () => Boolean(composing && root?.isConnected && document.activeElement && root.contains(document.activeElement)),
      isExpanded: () => mode === "expanded",
      hasDraft: () => Boolean(draft.trim() || fileDraft.files.length),
    };
  }

  window.duomuWorkbenchTodayCapture = {
    mount,
    matchExchangeReplies,
    resolveRootEntry,
    isSettledOption,
  };
})();
