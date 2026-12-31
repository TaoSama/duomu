duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get refreshBotPersonal() { return refreshBotPersonal; },
    get setBotPersonal() { return setBotPersonal; },
    get closeBotWizard() { return closeBotWizard; },
    get toBotWizard() { return toBotWizard; },
    get resumeLogin() { return resumeLogin; },
    get setSignupAvatar() { return setSignupAvatar; },
    get revokeSignupAvatar() { return revokeSignupAvatar; },
    get extLoginStep() { return extLoginStep; },
    get sendInboxReply() { return sendInboxReply; },
    get syncInboxSending() { return syncInboxSending; }, get inboxHandoffs() { return inboxHandoffs; },
    get beforeInboxInput() { return beforeInboxInput; }, get typedInboxInput() { return typedInboxInput; },
    trackSentText: (...text) => trackSentText(...text), dropSentText: (out) => dropSentText(out), forgetSentText: (out) => forgetSentText(out),
    get runInboxAction() { return runInboxAction; },
  };

  const botPersonalPath = "/api/ext/lark-bot/personal";
  function refreshBotPersonal(id, fresh = false) {
    const prev = shared.botPersonal.get(id);
    if (prev?.pending || !fresh && prev?.until > Date.now()) return;
    const entry = { data: prev?.data, pending: true };
    shared.botPersonal.set(id, entry);
    (0, shared.api)(`${botPersonalPath}?bot_id=${encodeURIComponent(id)}`).then((result) => { entry.data = result; },
      (err) => { entry.data = { error: err.message }; }).finally(() => {
      entry.pending = false;
      entry.until = Date.now() + 12_000;
      if (shared.botPersonal.get(id) === entry && (0, shared.botSettingsOpen)()) (0, shared.drawAuto)(shared.autoData.settings);
    });
  }
  async function setBotPersonal(id, action, conversation, button) {
    const prev = shared.botPersonal.get(id);
    if (prev?.saving) return;
    const entry = { data: prev?.data, pending: true, saving: true };
    shared.botPersonal.set(id, entry);
    button.focus({ preventScroll: true });
    (0, shared.busy)(button);
    try {
      entry.data = await (0, shared.api)(botPersonalPath, { body: { bot_id: id, action, conversation } });
    } catch (err) { (0, shared.toast)(err.message, "attn"); }
    finally {
      entry.pending = entry.saving = false;
      entry.until = Date.now() + 12_000;
      (0, shared.busy)(button, false);
      if ((0, shared.botSettingsOpen)()) (0, shared.drawAuto)(shared.autoData.settings);
    }
  }
  function closeBotWizard() {
    if (!shared.botWizard) return;
    (0, shared.$)("#auto-body .lark-bot-wizard")?.close();
    if (shared.extLogin?.botID === shared.botWizard.id) {
      if (shared.extLogin.uploadedAvatar) revokeSignupAvatar(shared.extLogin.id, shared.extLogin.step, shared.extLogin.botID);
      shared.extLogin = null;
    }
    if (shared.signupAvatar?.id === "lark-bot") setSignupAvatar("lark-bot", null);
    shared.botWizard = null;
  }
  function toBotWizard(bot) {
    closeBotWizard();
    if (shared.extLogin?.id === "lark-bot") shared.extLogin = null;
    shared.botWizard = { id: bot?.id || [...crypto.getRandomValues(new Uint32Array(4))].map((n) => n.toString(16).padStart(8, "0")).join(""), reconnect: !!bot,
      config: { login_method: duomuLarkBotSettings.modeOf(bot), app_id: bot?.app_id || "",
        signup_name: "", signup_avatar: "" } };
    (0, shared.drawAuto)(shared.autoData.settings);
  }
  // A sign-in asked for before the extension was up starts as soon as it waits for one.
  function resumeLogin() {
    if (!shared.extLogin?.waiting || shared.extLogin.botID) return;
    const v = (shared.autoData.ext?.extensions || []).find((x) => x.manifest.id === shared.extLogin.id);
    if (!v || !v.setting.enabled) { shared.extLogin = null; return; }
    const state = duomuExt.stateOf(v), { id, until, retrying } = shared.extLogin;
    if (state.ok) shared.extLogin = null;
    else if (state.key === "error") shared.extLogin = { id, error: state.text };
    else if (Date.now() >= until) shared.extLogin = { id, error: (globalThis.DuomuI18n?.t("ext.loginTimeout") ?? "等待扩展启动超时，请检查扩展状态后重试") };
    else if (state.login && !retrying) { shared.extLogin = { id, until }; extLoginStep(id, ""); }
  }
  function setSignupAvatar(id, blob) {
    if (shared.signupAvatar) URL.revokeObjectURL(shared.signupAvatar.preview);
    shared.signupAvatar = blob ? { id, blob, preview: URL.createObjectURL(blob) } : null;
    const field = (0, shared.$)("#auto-body [data-signup-avatar]");
    if (!field || field.closest("[data-ext]").dataset.ext !== id) return;
    const preview = field.querySelector("img");
    preview.hidden = !blob;
    if (blob) preview.src = shared.signupAvatar.preview;
    else preview.removeAttribute("src");
    field.querySelector("[data-signup-avatar-pick]").textContent = blob ? (globalThis.DuomuI18n?.t("ext.avatarChange") ?? "更换") : (globalThis.DuomuI18n?.t("ext.avatarUpload") ?? "上传");
    field.querySelector("[data-signup-avatar-clear]").hidden = !blob;
  }
  function revokeSignupAvatar(id, step, botID) {
    if (!step) return;
    const suffix = botID ? `?bot_id=${encodeURIComponent(botID)}` : "";
    (0, shared.api)(`/api/ext/${encodeURIComponent(id)}/login-avatar/${encodeURIComponent(step)}${suffix}`, { method: "DELETE" })
      .catch(() => console.warn("无法立即撤销扫码头像，链接将自动过期"));
  }
  // A sign-in: wait for secret input or poll the QR code until done.
  async function extLoginStep(id, step, secret) {
    const pending = shared.extLogin;
    if (pending?.id !== id) return;
    const { botID, config } = pending;
    try {
      const v = (shared.autoData.ext?.extensions || []).find((item) => item.manifest.id === id);
      const scanCreate = botID ? config.login_method !== "manual" && !config.app_id : v && !duomuExt.usesSecretLogin(v);
      const picture = !step && scanCreate && shared.signupAvatar?.id === id &&
        v?.manifest.contributes?.connector?.capabilities?.includes("signup_avatar") ? shared.signupAvatar.blob : null;
      const path = `/api/ext/${encodeURIComponent(id)}/login`;
      let upload = picture;
      if (picture && botID) {
        upload = new FormData();
        upload.set("avatar", picture, "avatar.jpg");
        upload.set("bot_id", botID);
        for (const [key, value] of Object.entries(config)) upload.set(key, value);
      }
      const body = { step };
      if (secret !== undefined) body.secret = secret;
      if (botID) {
        body.bot_id = botID;
        if (!step) body.config = config;
      }
      const r = upload ? await (0, shared.api)(path + "-avatar", { method: "POST", upload }) : await (0, shared.api)(path, { body });
      const st = r.step || {};
      if (shared.extLogin !== pending) {
        if (upload && st.kind === "qr") revokeSignupAvatar(id, st.step, botID);
        return;
      }
      if ((st.registration_complete || st.done) && shared.signupAvatar?.id === id) setSignupAvatar(id, null);
      shared.extLogin = { id, botID, config, kind: st.kind, label: st.label, step: st.step, url: st.url, img: r.qr || shared.extLogin?.img, hint: st.hint, error: st.error, done: !!st.done,
        registrationComplete: !!st.registration_complete,
        uploadedAvatar: !st.registration_complete && !st.done && st.kind === "qr" && (!!upload || pending.uploadedAvatar) };
      if (st.done) {
        (0, shared.toast)((globalThis.DuomuI18n?.t("ext.loggedIn") ?? "已登录"));
        if (botID) {
          closeBotWizard();
          await (0, shared.fetchAuto)("ext").catch(() => {});
          if ((0, shared.botSettingsOpen)()) location.hash = duomuLarkBotSettings.href(botID);
        } else {
          setTimeout(() => { if (shared.extLogin?.id === id) { shared.extLogin = null; (0, shared.loadAuto)(); } }, 2500);
        }
      }
      else if (st.kind !== "secret" && st.step) {
        const poll = shared.extLogin;
        setTimeout(() => { if (shared.extLogin === poll && shared.view === "auto" && shared.autoTab === "hooks") extLoginStep(id, st.step); }, Math.max(1, st.interval || 2) * 1000);
      }
    } catch (err) {
      if (shared.extLogin !== pending) return;
      // The first step waits for the extension to be ready (a first start
      // downloads what it needs): keep showing "preparing" and ask again.
      const { until } = pending;
      if (!step && Date.now() < until && ["not_ready", "not_running", "timeout"].includes(err.code)) {
        const retry = shared.extLogin = { id, botID, config, until, waiting: true, retrying: true };
        setTimeout(() => {
          if (shared.extLogin === retry) { shared.extLogin = { id, botID, config, until }; extLoginStep(id, ""); }
        }, 5000);
      } else if (botID && secret !== undefined) {
        (0, shared.toast)(err.message, "attn");
      } else {
        if (pending.uploadedAvatar) revokeSignupAvatar(id, pending.step, botID);
        shared.extLogin = { id, botID, config, error: err.message };
      }
    }
    if (shared.view === "auto" && shared.autoTab === "hooks") { await (0, shared.fetchAuto)("ext").catch(() => {}); (0, shared.drawAuto)(shared.autoData.settings); }
  }
  const inboxReplies = new Map(); // conversation → { topic, ai } of the reply on its way out
  const inboxHandoffs = new Set(); // conversations being handed to Duomu
  // Each goes one at a time, so until it is through its buttons take no click,
  // whichever redraw made them. Nor is a draft made of the text being sent.
  const waitingSends = new WeakSet();
  const SENDS = "[data-conv-send-reply], [data-conv-draft-send]", DRAFT_GEN = "[data-conv-draft-gen]", HANDOFF = "[data-conv-send-collie]";
  function syncInboxSending() {
    const sending = inboxReplies.get(shared.inboxCur), drafted = sending?.ai && sending.topic === shared.inboxTopicContext;
    for (const el of (0, shared.$)("#inbox-detail")?.querySelectorAll?.(`${SENDS}, ${DRAFT_GEN}, ${HANDOFF}`) || []) {
      const wait = el.matches(HANDOFF) ? inboxHandoffs.has(shared.inboxCur) : el.matches(SENDS) ? sending : drafted;
      if (wait && !el.disabled) {
        waitingSends.add(el);
        el.disabled = true;
      } else if (!wait && waitingSends.delete(el)) el.disabled = false;
    }
  }
  let composingIn = null, touchesSent = false;
  for (const type of ["compositionstart", "compositionend"]) globalThis.document?.addEventListener?.(type, (e) => { composingIn = type === "compositionstart" ? e.target : null; }, true);
  // Texts on their way out: { id, topic, text, rewritten: the box's mark as it was sent, composing: waits for the word }.
  const sentTexts = new Set();
  const trackSentText = (id, topic, text) => {
    const out = { id, topic, text, rewritten: shared.inboxEditorRevisions.rewritten };
    return sentTexts.add(out) && out;
  };
  const forgetSentText = (out) => { if (!out.composing) sentTexts.delete(out); };
  // An edit that leaves the text being sent as it is, and only that, counts as
  // typed behind it. Any other one makes the whole box a text of its own.
  const sentText = () => [...sentTexts].filter((o) => o.id === shared.inboxCur && o.topic === shared.inboxTopicContext)
    .reduce((longest, o) => o.text.length > longest.length ? o.text : longest, "");
  function beforeInboxInput(box) { touchesSent = box.selectionStart < sentText().length; }
  function typedInboxInput(value) {
    const { rewritten } = shared.inboxEditorRevisions, sent = sentText();
    shared.inboxInput = value;
    if (sent) shared.inboxEditorRevisions.rewritten = !touchesSent && value.startsWith(sent) ? rewritten : shared.inboxEditorRevisions.reply;
    touchesSent = false;
  }
  // Only what was sent goes from the box; what was typed behind it is the next one.
  function dropSentText(out) {
    const { id, topic, text: sent, rewritten } = out;
    const open = topic === shared.inboxTopicContext, saved = open ? null : shared.inboxTopicDrafts.get(topic);
    const box = open ? (0, shared.$)("#inbox-detail [data-conv-input]") : null;
    const text = open ? box?.value ?? shared.inboxInput : saved?.input;
    if (id !== shared.inboxCur || !sent || !text?.startsWith(sent) ||
        (open ? shared.inboxEditorRevisions : saved.revisions)?.rewritten !== rewritten) return forgetSentText(out);
    out.composing = !!box && box === composingIn;
    if (out.composing) return box.addEventListener("compositionend", () => { out.composing = false; dropSentText(out); }, { once: true });
    forgetSentText(out);
    const next = text.slice(sent.length).trimStart(), gone = text.length - next.length;
    for (const o of sentTexts) if (o.id === id && o.topic === topic) o.text = o.text.slice(gone); // it began with the same words
    globalThis.duomuInboxMention?.dropHead?.(id, "reply", text, gone, saved && (saved.mentions || {}));
    if (!open) return void (saved.input = next);
    shared.inboxInput = next;
    shared.inboxEditorRevisions.rewritten = rewritten; // for the others still on their way
    if (box) {
      const at = [box.selectionStart, box.selectionEnd].map((n) => Math.max(0, n - gone));
      box.value = next;
      if (box === globalThis.document?.activeElement) box.setSelectionRange(...at);
    }
    if ((0, shared.inboxOpen)()) (0, shared.drawAuto)(shared.autoData.inbox);
  }
  async function sendInboxReply(button, confirmDraft) {
    const id = shared.inboxCur, conv = shared.inboxDetail?.conv;
    const personal = !confirmDraft && button.hasAttribute("data-conv-send-personal");
    if (inboxReplies.has(id)) return;
    if (!confirmDraft && typeof shared.clearEmptyInboxDraft === "function") (0, shared.clearEmptyInboxDraft)(id);
    const draft = shared.inboxDraft, input = shared.inboxInput, topicContext = shared.inboxTopicContext, mode = shared.inboxMode;
    const revisions = { ...shared.inboxEditorRevisions };
    const larkReply = shared.inboxLark.sendOpts();
    const linked = shared.activeInboxLink;
    if (linked?.topic && !linked.topicThread && !linked.topicReady) return;
    const linkedReminder = linked?.prefilled && topicContext === (linked.topicThread || "") ? linked.draft : "";
    const reminder = confirmDraft ? draft?.reminderId || linkedReminder : linkedReminder;
    const ta = (0, shared.$)(confirmDraft ? "#inbox-detail [data-conv-draft-text]" : "#inbox-detail [data-conv-input]");
    const raw = ta?.value ?? (confirmDraft ? draft?.text || "" : input);
    const mentionKey = confirmDraft ? "aiDraft" : "reply";
    const text = conv?.ext === "larkx" && conv?.kind === "group" && globalThis.duomuInboxMention?.serialize
      ? globalThis.duomuInboxMention.serialize(id, mentionKey, raw)
      : raw.trim();
    const fileDraft = (0, shared.selectInboxFiles)(), files = [...fileDraft.files], fileBox = shared.inboxFileBox;
    if (personal && files.length) {
      (0, shared.toast)((globalThis.DuomuI18n?.t("inbox.personalNoFiles") ?? "以本人身份只发文字。请移除附件，或选择「以机器人发送」。"), "attn");
      return;
    }
    let sendFiles = confirmDraft && (0, shared.inboxReferenceOnly)() ? [] : files;
    const imageError = conv?.send_media === "images" && (0, shared.inboxImageError)(sendFiles);
    if (imageError) {
      (0, shared.toast)(imageError, "attn");
      return;
    }
    if (!text && !sendFiles.length) {
      (0, shared.toast)(confirmDraft ? (globalThis.DuomuI18n?.t("inbox.emptyDraftErr") ?? "回复内容不能为空") : (globalThis.DuomuI18n?.t("inbox.emptyReplyErr") ?? "先输入回复内容或添加附件"), "attn");
      if (!confirmDraft) ta?.focus();
      return;
    }
    const aiDirect = !confirmDraft && button.hasAttribute("data-conv-ai-direct");
    const footerEl = confirmDraft || aiDirect ? (0, shared.$)("#inbox-detail [data-conv-draft-footer]") : null;
    const footerManual = confirmDraft ? !!draft?.footerManual : aiDirect ? !!shared.inboxAiFooterManual : false;
    const includeAIFooter = !reminder || (footerManual && !!footerEl);
    const withFooter = confirmDraft || aiDirect ? !!footerEl?.checked : false;
    const buttonHTML = button.innerHTML;
    const composerPanel = typeof button.closest === "function" ? (confirmDraft ? button.closest(".conv-draft") : button.hasAttribute("data-conv-ai-direct") ? button.closest(".conv-dock") : null) : null;
    const composerControls = composerPanel ? [...composerPanel.querySelectorAll(aiDirect ? "button, input" : "textarea, button, input")] : [];
    const readSnap = !topicContext && typeof shared.inboxReadSnapshot === "function"
      ? (0, shared.inboxReadSnapshot)(id, larkReply?.reply_to)
      : null;
    inboxReplies.set(id, { topic: topicContext, ai: aiDirect });
    const out = trackSentText(id, topicContext, confirmDraft ? "" : raw);
    (0, shared.busy)(button, true, globalThis.DuomuI18n?.t("inbox.sending") ?? "发送中…");
    for (const control of composerControls) control.disabled = true;
    button.disabled = true;
    let sending = true;
    const settle = () => {
      if (!sending) return;
      sending = false;
      inboxReplies.delete(id);
      forgetSentText(out);
      (0, shared.busy)(button, false);
      if (typeof buttonHTML === "string") button.innerHTML = buttonHTML;
      for (const control of composerControls) control.disabled = false;
      button.disabled = false;
      syncInboxSending();
    };
    try {
      if (sendFiles.length) {
        await fileBox.ready(sendFiles);
        sendFiles = sendFiles.filter((f) => fileDraft.files.includes(f));
        if (sendFiles.some((f) => f.err)) throw new Error((globalThis.DuomuI18n?.t("inbox.uploadFailErr") ?? "有文件没传上去，点 ↻ 重传或移除后再发"));
        if (!text && !sendFiles.length) { (0, shared.toast)((globalThis.DuomuI18n?.t("inbox.emptyBothErr") ?? "回复内容和附件不能都为空"), "attn"); return; }
      }
      const upFiles = sendFiles.map((f) => ({ path: f.path, name: f.name, mime: f.file?.type || "" }));
      const readReplyPayload = readSnap ? {
        ...(readSnap.message?.inbox_position?.proof ? { read_message_id: readSnap.message.id, read_position: readSnap.message.inbox_position } : {}),
        read_seen_ids: readSnap.seenIds || [],
      } : {};
      const claim = reminder && text ? await (0, shared.reminderClaim)(reminder, text) : {};
      const res = await (0, shared.api)("/api/inbox/reply", { body: { id, text, ...(includeAIFooter ? { ai_footer: withFooter } : {}), files: upFiles, ...larkReply, ...readReplyPayload, ...(personal ? { personal: true } : {}), ...claim } });
      if (reminder) {
        (0, shared.markInboxReminderUsed)(reminder);
        if (linked?.prefilled && linked.draft === reminder) linked.prefilled = false;
      }
      shared.inboxDetails.delete(id);
      fileDraft.files = fileDraft.files.filter((f) => {
        if (!files.includes(f)) return true;
        fileBox.release(f);
        return false;
      });
      let advanceRevisions = null;
      if (id === shared.inboxCur) {
        if (topicContext === shared.inboxTopicContext) {
          const current = shared.inboxEditorRevisions;
          const sameInput = revisions.reply === current.reply;
          const sameDraft = revisions.aiDraft === current.aiDraft;
          const consumed = confirmDraft ? sameDraft : sameInput;
          if (consumed) {
            const clearInput = confirmDraft ? sameInput : mode === "reply" || mode === "ai";
            if (confirmDraft || (reminder && sameDraft && shared.inboxDraft?.reminderId === reminder)) {
              shared.inboxDraft = null;
              globalThis.duomuInboxMention?.clear(id, "aiDraft");
              if (confirmDraft && reminder && revisions.mode === current.mode) shared.inboxMode = "reply";
            }
            if (clearInput) {
              shared.inboxInput = "";
              globalThis.duomuInboxMention?.clear(id, "reply");
            }
            if (reminder) {
              shared.inboxAiFooter = true;
              shared.inboxAiFooterManual = false;
            }
          }
          if (res.state === "sent" && !topicContext && sameInput && sameDraft) advanceRevisions = { ...shared.inboxEditorRevisions };
          shared.inboxLark.sent(larkReply);
          shared.inboxUnread = null;
          shared.inboxNeedBottom = true;
          // What is typed from here on belongs to the next message.
          if ((0, shared.inboxOpen)()) (0, shared.drawAuto)(shared.autoData.inbox);
        } else {
          const saved = shared.inboxTopicDrafts.get(topicContext);
          if (saved && saved.revisions) {
            const sameInput = revisions.reply === saved.revisions.reply;
            const sameDraft = revisions.aiDraft === saved.revisions.aiDraft;
            const consumed = confirmDraft ? sameDraft : sameInput;
            if (consumed) {
              const clearInput = confirmDraft ? sameInput : mode === "reply" || mode === "ai";
              if (confirmDraft || (reminder && sameDraft && saved.draft?.reminderId === reminder)) {
                saved.draft = null;
                if (saved.mentions) delete saved.mentions.aiDraft;
              }
              if (clearInput) {
                saved.input = "";
                if (saved.mentions) delete saved.mentions.reply;
              }
              if (reminder) {
                saved.aiFooter = true;
                saved.aiFooterManual = false;
              }
              if (saved.mentions && !Object.keys(saved.mentions).length) saved.mentions = null;
            }
          }
        }
        dropSentText(out);
        shared.inboxLoading = null;
      }
      const label = globalThis.DuomuI18n?.localizeExtLabel?.(conv?.ext, conv?.label) || conv?.label || (globalThis.DuomuI18n?.t("inbox.origChat") ?? "原会话");
      const pending = res.state === "pending" && (personal || ((conv?.send_media === "images" || conv?.send_media === "all") && sendFiles.length));
      if (res.state === "deferred" || res.state === "uncertain" || pending) (0, shared.toast)(res.reason || (globalThis.DuomuI18n?.t("inbox.submittedLater") ?? "已提交，稍后送达"), "attn");
      else if (!personal && (conv?.send_as === "bot" || conv?.owner)) (0, shared.toast)((globalThis.DuomuI18n?.t("inbox.sentAsBot", { ch: label }) ?? "已以机器人身份发送到{ch}".replace(/\{(\w+)\}/g, (_, k) => ({ ch: label })[k] ?? "")));
      else (0, shared.toast)(confirmDraft ? (globalThis.DuomuI18n?.t("inbox.sentTo", { ch: label }) ?? "已发送到{ch}".replace(/\{(\w+)\}/g, (_, k) => ({ ch: label })[k] ?? "")) : (globalThis.DuomuI18n?.t("inbox.sentAsSelf", { ch: label }) ?? "已以你本人身份发送到{ch}".replace(/\{(\w+)\}/g, (_, k) => ({ ch: label })[k] ?? "")));
      settle(); // the next reply need not wait for the lists
      await Promise.all([id === shared.inboxCur && (0, shared.loadConv)(), (0, shared.fetchAuto)("inbox")]);
      if (advanceRevisions && id === shared.inboxCur && topicContext === shared.inboxTopicContext &&
          advanceRevisions.reply === shared.inboxEditorRevisions.reply && advanceRevisions.aiDraft === shared.inboxEditorRevisions.aiDraft) {
        (0, shared.advanceAfterInboxAction)(id);
      }
      if ((0, shared.inboxOpen)()) (0, shared.drawAuto)(shared.autoData.inbox);
    } catch (err) {
      (0, shared.toast)(err.message, "attn");
    } finally {
      settle();
    }
  }
  const inboxCardActions = new Set();
  async function confirmInboxAction(el) {
    try {
      const confirmed = await (0, shared.ask)({ title: el.dataset.imConfirmTitle, text: el.dataset.imConfirmText });
      return confirmed === true && el.isConnected;
    } catch (err) {
      (0, shared.toast)(err.message, "attn");
      return false;
    }
  }
  async function runInboxAction(el, { kind, actionId, sig, value = "", params = null, applyValue }) {
    const card = el.closest(".im-card");
    const convId = card?.dataset.imConv || shared.inboxCur;
    const msgId = card?.dataset.imMsg || "";
    const key = JSON.stringify([convId, msgId]);
    if (!convId || !msgId || !actionId || !sig || inboxCardActions.has(key)) return;
    inboxCardActions.add(key);
    const isBtn = el.tagName === "BUTTON";
    const setBusy = (on) => {
      if (isBtn) (0, shared.busy)(el, on);
      else {
        el.disabled = on;
        if (el._pick) (0, shared.syncPick)(el);
      }
    };
    setBusy(true);
    const priorView = shared.inboxDetail?.msgs?.find((m) => m.id === msgId)?.view;
    try {
      if (el.dataset.imConfirmTitle && !await confirmInboxAction(el)) return;
      const body = { id: convId, message_id: msgId, kind, action_id: actionId, sig };
      if (value) body.value = value;
      if (params && Object.keys(params).length) body.params = params;
      const res = await (0, shared.api)("/api/inbox/action", { body });
      shared.inboxDetails.delete(convId);
      if (res.toast) (0, shared.toast)(res.toast);
      if (convId !== shared.inboxCur) return;
      shared.inboxLoading = null;
      if (res.msg && shared.inboxDetail?.msgs) {
        shared.inboxDetail = { ...shared.inboxDetail, msgs: shared.inboxDetail.msgs.map((m) => m.id === res.msg.id ? { ...m, ...res.msg } : m) };
      } else {
        await (0, shared.loadConv)();
      }
      if (!(0, shared.inboxOpen)() || convId !== shared.inboxCur) return;
      const updated = shared.inboxDetail?.msgs?.find((m) => m.id === msgId)?.view;
      const bubble = (0, shared.$)(`#inbox-detail [data-msg-id="${CSS.escape(msgId)}"] .conv-bubble`);
      const currentCard = bubble?.querySelector(":scope > .im-card");
      if (!updated || JSON.stringify(updated) === JSON.stringify(priorView)) {
        if (el.isConnected) applyValue?.();
        return;
      }
      if (!currentCard) return;
      // Keep the reaction strip and its pending controls when replacing the card.
      const focused = document.activeElement;
      const restoreFocus = currentCard.contains(focused);
      currentCard.outerHTML = duomuInboxMessage.render(updated, { convId, msgId });
      if (restoreFocus) {
        const match = [...bubble.querySelectorAll("[data-im-id]")].find((node) =>
          !node.disabled && node.dataset.imId === focused.dataset.imId && node.dataset.imVal === focused.dataset.imVal);
        const target = match || bubble.firstElementChild;
        if (!match) target.tabIndex = -1;
        target.focus({ preventScroll: true });
      }
    } catch (err) {
      (0, shared.toast)(err.message, "attn");
    } finally {
      inboxCardActions.delete(key);
      setBusy(false);
    }
  }
  (0, shared.$)("#auto-body").addEventListener("change", async (e) => {
    const ov = e.target.closest("select.im-overflow");
    if (ov) {
      const opt = ov.selectedOptions?.[0];
      ov.selectedIndex = 0;
      (0, shared.syncPick)(ov);
      if (!opt || opt.disabled || ov.disabled) return;
      if (opt.dataset.url) {
        if (!ov.dataset.imConfirmTitle || await confirmInboxAction(ov)) window.open(opt.dataset.url, "_blank", "noopener,noreferrer");
        return;
      }
      return runInboxAction(ov, { kind: "card", actionId: opt.dataset.imId, sig: opt.dataset.imSig, value: opt.dataset.imVal || "" });
    }
    const ctrl = e.target.closest("select[data-im-act], input[data-im-act]");
    if (!ctrl || ctrl.disabled || ctrl.closest("form[data-im-form]")) return;
    const rawValue = ctrl.value;
    const val = ctrl.type === "datetime-local" ? rawValue.replace("T", " ") : rawValue;
    let applyValue;
    if (ctrl.dataset.imConfirmTitle) {
      if (ctrl.tagName === "SELECT") {
        const chosen = ctrl.selectedIndex;
        ctrl.selectedIndex = [...ctrl.options].findIndex((opt) => opt.defaultSelected);
        (0, shared.syncPick)(ctrl);
        applyValue = () => {
          [...ctrl.options].forEach((opt, i) => { opt.defaultSelected = i === chosen; });
          ctrl.selectedIndex = chosen;
          (0, shared.syncPick)(ctrl);
        };
      } else {
        ctrl.value = ctrl.defaultValue;
        applyValue = () => { ctrl.defaultValue = ctrl.value = rawValue; };
      }
    }
    if (!val) return;
    return runInboxAction(ctrl, { kind: ctrl.dataset.imAct, actionId: ctrl.dataset.imId, sig: ctrl.dataset.imSig, value: val, applyValue });
  });
  (0, shared.$)("#auto-body").addEventListener("submit", (e) => {
    const form = e.target.closest("form[data-im-form]");
    if (!form) return;
    e.preventDefault();
    const btn = e.submitter?.matches?.("button[data-im-act]") ? e.submitter : form.querySelector("button[type=submit][data-im-act]");
    if (!btn) return;
    const fv = {};
    for (const [k, v] of new FormData(form).entries()) fv[k] = String(v);
    runInboxAction(btn, {
      kind: btn.dataset.imAct, actionId: btn.dataset.imId, sig: btn.dataset.imSig,
      params: { form_value: JSON.stringify(fv) },
    });
  });
});
