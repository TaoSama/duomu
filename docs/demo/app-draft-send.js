duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get draftSendHTML() { return draftSendHTML; },
    get draftSendSig() { return draftSendSig; },
    get waitingDraftHref() { return waitingDraftHref; },
    get syncWaitingDraft() { return syncWaitingDraft; },
    get draftSendState() { return (entry) => current(entry).send.state || ""; },
    get syncDraftSends() { return syncDraftSends; },
    get editReminderDraft() { return editReminderDraft; },
    get noteReminderDraft() { return noteReminderDraft; },
    get reminderDraftState() { return (id) => saved.get(id) || null; },
    get flushReminderDrafts() { return flushReminderDrafts; },
    get discardReminderDraft() { return discardReminderDraft; },
    get reminderClaim() { return reminderClaim; },
  };

  // A reply draft in the main chat, sent from there as the inbox would send it.
  // The hub claims the draft for each send. What went out and came back without a
  // word this page knows is never offered again, whatever a later reading says.
  const VIEW_STALE_MS = 20e3, VIEW_BATCH = 50, SAVE_DELAY_MS = 400;
  const views = new Map(); // entry id → { at, view, loading }, loading being the newest reading under way
  const confirmed = new Map(); // entry id → when the hub answered that it went out; holds until its record is read
  const problems = new Map(); // entry id → { kind: "unsent" or "uncertain", try }, try being the draft's last send before it
  const targets = new Map(); // entry id → where in Feishu the draft goes, asked for before the click
  const sending = new Set(), expanded = new Set(), wanted = new Set();
  let wantTimer = 0;
  const esc = (text) => (0, shared.esc)(text);
  const tx = (key, zh, vars) => (0, shared.tx)(key, zh, vars);
  const hasDraft = (entry) => !!entry?.id && !!entry.inbox_reminder?.draft;
  const closed = (state) => ["sent", "discarded", "replaced"].includes(state);
  const over = (state) => state === "uncertain" || closed(state); // never offered again as it is

  const answers = (send, problem) => send.state === "sent" || !!send.state && (send.try || 0) > problem.try;
  function current(entry) {
    const reminder = entry?.inbox_reminder || {}, view = views.get(entry?.id)?.view;
    const newest = view && (view.rev || 0) >= (reminder.rev || 0) ? view : reminder;
    const recorded = newest.send || {}, at = confirmed.get(entry?.id);
    const send = at && recorded.state !== "sent" ? { state: "sent", at } : recorded, problem = problems.get(entry?.id), unclear = problem?.kind === "uncertain" && !answers(send, problem);
    return { draft: newest.draft || "", send: unclear ? { state: "uncertain" } : send, view };
  }

  // The link that opens the newest draft your assistant wrote for the open conversation and nobody has sent.
  function waitingDraftHref() {
    const entry = shared.inboxCur && (shared.sup?.entries || []).findLast((e) => {
      if (!hasDraft(e) || !e.inbox_reminder.draft_id || e.removed || !["", "failed"].includes(current(e).send.state || "")) return false;
      const link = (0, shared.inboxLink)(e.inbox_reminder.href);
      return link && link.channel + ":" + link.id === shared.inboxCur;
    });
    return entry && shared.activeInboxLink?.draft !== entry.id ? entry.inbox_reminder.href + "?draft=" + entry.id : "";
  }
  // The draft comes with the main chat, maybe while its conversation is on screen.
  function syncWaitingDraft() {
    if (!shared.inboxCur || !(0, shared.inboxOpen)()) return;
    const shown = document.querySelector("#inbox-detail [data-draft-waiting] a")?.getAttribute("href") || "";
    if (shown !== waitingDraftHref()) (0, shared.drawAuto)(shared.autoData.inbox, null, true, true);
  }

  // ── What the hub knows beside the draft: where it goes and whether it can.
  function want(id, now = false) {
    const known = views.get(id);
    if (known?.loading || (!now && known && Date.now() - known.at < VIEW_STALE_MS)) return;
    wanted.add(id);
    wantTimer ||= setTimeout(loadViews);
  }
  async function loadViews() {
    wantTimer = 0;
    const ids = [...wanted].slice(0, VIEW_BATCH), reading = {};
    for (const id of ids) {
      wanted.delete(id);
      views.set(id, { ...views.get(id), loading: reading });
    }
    if (wanted.size) wantTimer = setTimeout(loadViews);
    let changed = false, drafts = null;
    try {
      ({ drafts } = await (0, shared.api)("/api/inbox/reminders?ids=" + ids.map(encodeURIComponent).join(","), { hub: false }));
    } catch (err) {
      console.debug("reading drafts:", err.message);
    }
    for (const id of ids) {
      if (views.get(id).loading !== reading) continue; // asked for again since: this one may be older
      const old = views.get(id).view;
      const view = drafts ? drafts.find((d) => d.id === id) || { id, sendable: false } : old;
      changed ||= JSON.stringify(view) !== JSON.stringify(old);
      views.set(id, { at: Date.now(), view });
      const problem = drafts && problems.get(id);
      if (problem && view.send?.state && (problem.kind === "unsent" || answers(view.send, problem))) changed = problems.delete(id);
    }
    if (changed) redraw();
  }
  function redraw() {
    if (shared.view === "collie") (0, shared.renderSuper)(); else shared.tabShell?.parkedStale("chat");
  }
  function refreshShown(now) {
    if (document.hidden) return;
    for (const card of visible) {
      if (card.isConnected) want(card.dataset.draftOpen, now); else visible.delete(card);
    }
  }
  setInterval(() => refreshShown(false), VIEW_STALE_MS);
  window.addEventListener("online", () => { void flushReminderDrafts(); refreshShown(true); });

  // ── The card.
  const mentionText = (text) => text.replace(/<at user_id="[^"]*">([^<]*)<\/at>/g, (_, name) => "@" + (0, shared.unesc)(name));
  const draftHTML = (text) => (0, shared.replaceBareLinks)(esc(mentionText(text)), (link) => link, true);
  function draftSendSig(entry) {
    if (!hasDraft(entry)) return "";
    const { draft, send, view } = current(entry);
    return JSON.stringify([draft, send, view, sending.has(entry.id), expanded.has(entry.id), problems.get(entry.id)]);
  }
  function targetHTML(view) {
    if (!view?.name) return "";
    const label = globalThis.DuomuI18n?.localizeExtLabel?.(view.channel, view.label) || view.label || "";
    const where = view.channel === "github"
      ? (view.login ? tx("draft.asGitHub", "以 {login} 的身份评论", { login: view.login }) : label)
      : label + " · " + (view.kind === "doc" ? tx("draft.inDoc", "文档评论")
        : view.kind !== "group" ? tx("draft.inDM", "单聊")
        : view.topic ? tx("draft.inTopic", "群聊里回复原消息") : tx("draft.inGroup", "群聊"));
    return `<p class="approval-preview-target"><span class="k">${esc(tx("chat.approvalPreviewTo", "发给"))}</span><span class="v">${esc(view.name)}</span><span class="k">${esc(where)}</span></p>`;
  }
  function hintText(send, view, problem) {
    if (send.state === "uncertain") return tx("draft.uncertain", "不确定有没有发出，请到 {app} 看一眼；不会自动重发", { app: view?.label ? globalThis.DuomuI18n?.localizeExtLabel?.(view.channel, view.label) || view.label : tx("draft.source", "原会话") });
    if (send.state === "discarded") return tx("draft.discarded", "草稿已在收件箱放弃");
    if (send.state === "replaced") return tx("draft.replaced", "已有新的草稿，这一份不再发送");
    if (send.state === "sending" || send.state === "sent") return "";
    if (view?.prior) return view.prior === "sent" ? tx("draft.priorSent", "上一份草稿已发出") : tx("draft.priorUncertain", "上一份可能已发出，请先核对");
    if (!view?.sendable) return "";
    const lines = [];
    if (send.state === "failed") {
      const reason = send.error ? globalThis.DuomuI18n?.localizeServerText?.(send.error) ?? send.error : "";
      lines.push(reason ? tx("draft.failedWhy", "没有发出：{reason}", { reason }) : tx("draft.failed", "没有发出，可以再试一次"));
    } else if (problem) lines.push(tx("draft.failed", "没有发出，可以再试一次"));
    if (view.replied) lines.push(tx("draft.replied", "起草之后你已经回复过"));
    if (view.newer) lines.push(tx("draft.newer", "起草之后有新消息"));
    return lines.join(" · ");
  }
  function actionHTML(entry, send, view) {
    const { id } = entry;
    if (send.state === "sent") {
      const at = send.at ? (0, shared.hhmm)(send.at) : "";
      return `<span class="settled-pill is-check">${shared.settledCheckSVG}<span class="settled-pill-txt">${esc(tx("draft.sent", "已发送"))}</span></span>${at ? `<span class="settled-time">${esc(at)}</span>` : ""}`;
    }
    const offered = view ? view.sendable : entry.inbox_reminder.direct_send;
    if (over(send.state) || !offered) return "";
    const busy = send.state === "sending" || sending.has(id);
    const label = busy ? tx("inbox.sending", "发送中…") : tx("draft.send", "直接发送");
    return `<button type="button" class="reply-opt draft-send-btn" data-draft-send="${esc(id)}"${busy || !view ? " disabled" : ""}${busy ? ' aria-busy="true"' : ""}>${(0, shared.ico)("send")}<span>${esc(label)}</span></button>`;
  }
  // marks are the row's own buttons for a message that waits to be read.
  function draftSendHTML(entry, link, marks = "") {
    const { draft, send, view } = current(entry), id = entry.id;
    if (!view && !closed(send.state)) want(id);
    const open = expanded.has(id), problem = sending.has(id) ? "" : problems.get(id), hint = hintText(send, view, problem);
    const unsent = view?.sendable && !over(send.state);
    const carried = send.state === "sent" ? send.footer : unsent ? view.footer : "";
    const footer = carried ? `<p class="approval-preview-truncated">${esc(carried)}</p>` : "";
    return `<section class="approval-context approval-preview draft-card${open ? " expanded" : ""}" data-draft-card="${esc(id)}"${closed(send.state) ? "" : ` data-draft-open="${esc(id)}"`} aria-label="${esc(tx("draft.title", "回复草稿"))}">${targetHTML(view)}
        <div class="approval-context-text">${draftHTML(draft)}</div>${footer}
        <div class="approval-context-actions" hidden><button type="button" class="btn small ghost" data-context-toggle aria-expanded="${open}" hidden>${esc(open ? tx("common.collapse", "收起") : tx("common.expand", "展开"))}</button></div>
      </section><div class="reply-opts draft-acts">${actionHTML(entry, send, view)}${marks}${link}</div>${hint ? `<p class="draft-hint" role="status">${esc(hint)}</p>` : ""}`;
  }
  // Called after the thread is drawn: only then is it known whether a draft is cut.
  function syncDraftSends(box) {
    if (typeof shared.syncApprovalContexts !== "function") return;
    for (const card of box.querySelectorAll("[data-draft-card]")) (0, shared.syncApprovalContexts)(card);
    // Keep visibility across a replaced row until IntersectionObserver reports the new element.
    const kept = new Set();
    for (const card of visible) if (!card.isConnected) { kept.add(card.dataset.draftOpen); visible.delete(card); }
    for (const card of box.querySelectorAll("[data-draft-open]")) { // watched afresh: the view may have come since
      if (kept.has(card.dataset.draftOpen)) visible.add(card);
      onScreen ||= new IntersectionObserver(noteOnScreen);
      onScreen.unobserve(card);
      onScreen.observe(card);
    }
  }
  const visible = new Set(), asked = new Set(); // cards on screen; drafts whose target was asked for ahead
  let asking = Promise.resolve(); // one at a time: many drafts must not all ask Feishu at once
  let onScreen = null; // made with the first card
  function noteOnScreen(seen) {
    for (const { isIntersecting, target } of seen) {
      if (!isIntersecting) { visible.delete(target); continue; }
      const id = target.dataset.draftOpen, view = views.get(id)?.view;
      visible.add(target);
      want(id);
      if (view?.sendable && view.channel === "larkx" && view.kind !== "doc" && !asked.has(id)) {
        asked.add(id);
        asking = asking.then(() => targetOf(id, view)).catch((err) => console.debug("draft target:", err.message));
      }
    }
  }
  document.addEventListener("click", (event) => {
    const toggle = event.target.closest("[data-draft-card] [data-context-toggle]");
    if (toggle) {
      const id = toggle.closest("[data-draft-card]").dataset.draftCard;
      if (!expanded.delete(id)) expanded.add(id);
      return;
    }
    const button = event.target.closest("[data-draft-send]");
    if (!button) return;
    event.preventDefault();
    void send(button.dataset.draftSend);
  });

  // ── Sending.
  async function larkTarget(view) {
    if (view.channel !== "larkx" || (view.kind !== "group" && !view.topic)) return {};
    const lang = globalThis.DuomuI18n?.getLang?.() === "en" ? "en" : "zh";
    const detail = await (0, shared.api)(`/api/inbox/conv?id=${encodeURIComponent(view.conv)}&lang=${lang}`, { hub: false });
    if (!view.topic) return detail.lark?.topic_mode ? { reply_mode: "publish" } : {};
    const R = window.duomuInboxLarkRender;
    const ask = async (body) => (await (0, shared.api)("/api/inbox/lark-action", { body: { id: view.conv, lang, ...body }, hub: false })).msgs || [];
    let opts = null;
    const found = await R.resolveLinkedTarget(view.topic, {
      detail: { ...detail, inboxLang: lang }, active: () => true,
      openTopic: async (rootID, target) => {
        const msgs = await ask({ action: "topic", message_id: rootID, ...(target ? { thread_id: target.thread_id, comment_id: target.message_id } : {}) });
        const root = msgs.find((m) => R.isRoot(m) && R.rawID(m) === rootID);
        if (root) opts = { reply_to: root.id, reply_mode: "comment" };
        return root?.thread_id || "";
      },
      readMessage: async (id) => (await ask({ action: "read_message", message_id: id })).find((m) => R.rawID(m) === id) || null,
      quoteMessage: (msg) => { opts = { reply_to: msg.id, reply_mode: "quote" }; },
    });
    if (!found || !opts) throw new Error(tx("inbox.targetNotFound", "找不到这条飞书消息或话题"));
    return opts;
  }
  // Asking Feishu takes a round trip or two, so each draft asks once when its card
  // is first on screen. If that fails, the click asks again.
  function targetOf(id, view) {
    const key = view.conv + "/" + (view.topic || "");
    if (targets.get(id)?.key !== key) {
      const ready = larkTarget(view);
      targets.set(id, { key, ready });
      ready.catch(() => { if (targets.get(id)?.ready === ready) targets.delete(id); });
    }
    return targets.get(id).ready;
  }
  async function docComment(view) {
    if (!view.topic.startsWith("n-")) return view.topic;
    const detail = await (0, shared.api)("/api/inbox/conv?id=" + encodeURIComponent(view.conv), { hub: false });
    const comment = detail.msgs?.find((m) => m.id === "doc:" + view.topic.slice(2))?.doc_notice?.comment_id;
    if (!comment) throw new Error(tx("doc.noticeUnlocatable", "这条通知暂无法定位"));
    return comment;
  }
  // The last request of a send, and how its answer says that it went out.
  async function request(id, text, view) {
    const claim = { reminder_entry_id: id, draft_direct: true, ...(view.replied ? { draft_replied_seen: true } : {}) };
    if (view.channel === "github") {
      return { path: "/api/inbox/channel/github/comment", body: { id: view.conv, login: view.login, text, ...claim }, sent: (res) => res?.ok === true };
    }
    if (view.kind === "doc") {
      const common = { id: view.conv, ...claim, draft_text: text, comment: await docComment(view) };
      const ready = await (0, shared.api)("/api/inbox/lark-doc", { body: { ...common, action: "prepare_reply", text }, hub: false });
      return { path: "/api/inbox/lark-doc", body: { ...common, action: "reply", text: ready.text || text, ref: ready.ref, proof: ready.proof }, sent: (res) => !!res?.reply?.id };
    }
    // Nothing of the conversation was on screen, so nothing of it is marked read.
    return { path: "/api/inbox/reply", body: { id: view.conv, text, ...await targetOf(id, view), read_seen_ids: [], ...claim }, sent: (res) => res?.state === "sent" };
  }
  async function send(id) {
    const entry = findEntry(id), { draft, send: before, view } = current(entry);
    if (!view?.sendable || sending.has(id) || before.state === "sending" || over(before.state)) return;
    const failedAs = (kind) => problems.set(id, { kind, try: before.try || 0 });
    let out = false; // whether the request that sends has left
    sending.add(id);
    problems.delete(id);
    redraw();
    try {
      await flushReminderDrafts(id);
      if (edits.has(id)) throw new Error(tx("draft.unsaved", "刚才的修改还没存上，没有发出"));
      const { path, body, sent } = await request(id, draft, view);
      out = true;
      const res = await (0, shared.api)(path, { body, hub: false });
      if (sent(res)) {
        (0, shared.markInboxReminderUsed)?.(id);
        // Only the hub's record, read below, tells the footer it went out with.
        confirmed.set(id, new Date().toISOString());
        redraw();
      } else {
        failedAs("uncertain"); // until the hub says how this send went
        if (res?.reason) (0, shared.toast)(res.reason, "attn");
      }
    } catch (err) {
      const code = String(err.code || "");
      if (code === "draft_target") targets.delete(id);
      // Only a refusal in the hub's own words says that nothing went out.
      const refused = code === "ha_fenced" || err.status >= 400 && err.status < 500 && !!err.data?.error && !/^(draft_)?uncertain$/.test(code);
      if (out && !refused) failedAs("uncertain");
      else if (!code.startsWith("draft_") || code === "draft_target") failedAs("unsent");
      // Taken by another page: the card says how that went.
      if (!/^(draft_(sending|sent)|(draft_)?uncertain)$/.test(code)) (0, shared.toast)(err.message, "attn");
    } finally {
      await refresh(id);
      sending.delete(id);
      redraw();
    }
  }
  async function refresh(id) {
    views.set(id, { ...views.get(id), loading: false });
    wanted.add(id);
    clearTimeout(wantTimer);
    await loadViews();
  }
  const findEntry = (id) => (0, shared.chatEntries)().find((e) => e.id === id)
    || (shared.topicReaderEntries || []).find((e) => e.id === id) || (shared.drawn?.allEntries || []).find((e) => e.id === id);

  // ── Edits made in the inbox, kept with the message. Each names the text it was
  // made on, so one that arrives late cannot replace what another page saved.
  const edits = new Map(); // entry id → { text, timer, queued }; an empty text drops the draft
  const saves = new Map(); // entry id → its saves, one after another
  const saved = new Map(); // entry id → { text, rev }: what the hub holds, as this page last knew
  const unanswered = new Map(); // entry id → text of a save that got no answer
  const heldText = ({ draft, discarded }) => (discarded ? "" : draft.trim());
  function noteReminderDraft(id, reminder) {
    saved.set(id, { text: heldText({ draft: reminder.draft, discarded: reminder.send?.state === "discarded" }), rev: reminder.text_rev || 0 });
  }
  function editReminderDraft(id, raw, baseRev) {
    const text = raw?.trim() || "";
    const known = saved.get(id), prev = edits.get(id);
    if (prev?.baseRev != null && baseRev != null && prev.baseRev > baseRev) baseRev = prev.baseRev;
    const stale = baseRev != null && known && known.rev !== baseRev;
    if (!id || (!prev && !stale && known?.text === text)) return;
    clearTimeout(prev?.timer);
    edits.set(id, { text, baseRev, timer: setTimeout(() => void flushReminderDrafts(), SAVE_DELAY_MS) });
    if (!text) void flushReminderDrafts(); // an emptied draft must not be sent from the chat
  }
  const discardReminderDraft = (id) => editReminderDraft(id, "");
  // What an inbox send of text says about the draft of message id: the text is
  // saved first, and the hub refuses a send that names an older one.
  async function reminderClaim(id, raw, baseRev) {
    if (!id) return {};
    const text = raw.trim();
    editReminderDraft(id, text, baseRev);
    await flushReminderDrafts(id);
    if (edits.has(id) || saved.get(id)?.text !== text) throw new Error(tx("draft.unsaved", "刚才的修改还没存上，没有发出"));
    return { reminder_entry_id: id, draft_text_rev: saved.get(id).rev };
  }
  // Resolves once the draft's edits, or everyone's, were saved or refused.
  function flushReminderDrafts(only) {
    for (const [id, edit] of edits) {
      if (edit.queued || only && id !== only) continue;
      clearTimeout(edit.timer);
      edit.queued = true;
      saves.set(id, (saves.get(id) || Promise.resolve()).then(() => saveEdit(id)));
    }
    return only ? saves.get(only) : Promise.all(saves.values());
  }
  async function saveEdit(id) {
    const edit = edits.get(id);
    if (!edit) return;
    const { text } = edit, done = () => { if (edits.get(id) === edit) edits.delete(id); };
    const startRev = edit.baseRev ?? saved.get(id)?.rev ?? 0;
    let rev = startRev;
    const post = () => (0, shared.api)("/api/inbox/reminder", { hub: false, keepalive: true,
      body: { id, ...(text ? { draft: text } : { discard: true }), text_rev: rev } });
    try {
      const { text_rev } = await post().catch((err) => {
        const now = err.code === "draft_changed" && err.data;
        if (!now || unanswered.get(id) !== heldText(now)) throw err;
        saved.set(id, { text: unanswered.get(id), rev: rev = now.text_rev }); // the change there was ours
        return post();
      });
      const nextRev = text_rev || 0;
      saved.set(id, { text, rev: nextRev });
      const next = edits.get(id);
      if (next && next !== edit && (next.baseRev === startRev || next.baseRev === rev)) next.baseRev = nextRev;
      unanswered.delete(id);
      done();
    } catch (err) {
      if (err.code === "draft_changed") changedElsewhere(id, edits.get(id) || edit, err.data);
      else if (String(err.code || "").startsWith("draft_")) done(); // sent meanwhile: nothing left to keep
      else { // tried again with the next edit, when back online, and before sending
        edit.queued = false;
        unanswered.set(id, text);
        (0, shared.toast)(tx("draft.saveFailed", "草稿的修改没有存上：{reason}", { reason: err.message }), "attn");
      }
    }
    want(id, true);
  }
  // Shows the newer text in the draft's own editor, and offers what it held.
  function changedElsewhere(id, edit, now) {
    clearTimeout(edit.timer);
    edits.delete(id);
    unanswered.delete(id);
    const editor = document.querySelector(`textarea[data-reminder="${CSS.escape(id)}"]`); // it may show another draft by now
    if (editor) {
      saved.set(id, { text: heldText(now), rev: now.text_rev });
      editor.value = heldText(now);
      editor.dispatchEvent(new Event("input", { bubbles: true }));
    }
    (0, shared.toast)(tx("draft.changedElsewhere", "草稿在别处改过，这次修改没有存上"), "attn", edit.text ? {
      action: { label: tx("draft.copyMine", "复制我的修改"), onClick: () => (0, shared.copyText)(edit.text) },
    } : {});
  }
  document.addEventListener("visibilitychange", () => { if (document.hidden) void flushReminderDrafts(); });
});
