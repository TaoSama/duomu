duomuApp.register(function* (shared) {
  "use strict";
  yield;

  const MAX_SCREENSHOT_SIZE = 25 << 20;
  const SCREENSHOT_TYPES = new Set(["image/png", "image/jpeg", "image/gif", "image/webp", "image/svg+xml"]);
  const dialog = (0, shared.$)("#feedback-dialog");
  const form = (0, shared.$)("#feedback-form");
  const description = (0, shared.$)("#feedback-description");
  const include = (0, shared.$)("#feedback-include");
  const detail = (0, shared.$)("#feedback-context-detail");
  const toggle = (0, shared.$)("#feedback-context-toggle");
  const submit = (0, shared.$)("#feedback-submit");
  const fileInput = (0, shared.$)("#feedback-file");
  let anchor = null, attachment = null, submitting = false, detailsOpen = false;
  let feedbackClientID = duomuShareStorage.newID();

  for (const el of (0, shared.$$)("[data-feedback-icon]")) el.innerHTML = shared.ico("message-square-warning");
  (0, shared.$)("#feedback-side").insertAdjacentHTML("afterbegin", shared.ico("message-square-warning"));
  (0, shared.$)("#feedback-close").innerHTML = shared.ico("x");
  (0, shared.$)("[data-feedback-guard-icon]").innerHTML = shared.ico("shield-check");

  function sessionAnchorLabel(name) {
    return (0, shared.nonMainShare.sessionSourceLabels)(name).label;
  }
  function renderAnchor() {
    (0, shared.$)("#feedback-anchor").hidden = !anchor;
    if (!anchor) return;
    (0, shared.$)("#feedback-anchor-id").textContent = anchor.session
      ? sessionAnchorLabel(anchor.session.name)
      : `${(0, shared.tx)("feedback.linked", "关联消息")} #${anchor.id}`;
    (0, shared.$)("#feedback-anchor-text").textContent = anchor.summary;
  }
  function syncSubmitHint() {
    const el = (0, shared.$)("[data-feedback-key]");
    if (!el) return;
    const key = /Mac|iPhone|iPad/.test(navigator.platform) ? "⌘ Enter" : "Ctrl Enter";
    el.textContent = " · " + (0, shared.tx)("feedback.submitHint", "{key} 提交", { key });
  }
  syncSubmitHint();
  addEventListener("duomu:lang", syncSubmitHint);
  function syncToggle() {
    detail.hidden = !detailsOpen;
    toggle.setAttribute("aria-expanded", String(detailsOpen));
    toggle.textContent = (0, shared.tx)(detailsOpen ? "feedback.collapse" : "feedback.expand", detailsOpen ? "收起明细" : "展开明细");
  }
  function collectDiagnostics() {
    return globalThis.duomuFeedbackDiagnostics.collect({
      state: shared.state, sup: shared.sup, webBuild: shared.webBuild, workerStatus: shared.workerStatus,
    });
  }
  function syncDiagnostics() {
    const d = collectDiagnostics();
    (0, shared.$)("#feedback-page").textContent = [d.route, d.viewport, `${d.theme}/${d.skin}`].filter(Boolean).join(" · ");
    (0, shared.$)("#feedback-environment").textContent = [d.version, d.user_agent, (0, shared.tx)("feedback.nodes", "{n} 台在线节点", { n: d.online_nodes })].filter(Boolean).join(" · ");
    const workers = d.workers.length ? d.workers.join(", ") : (0, shared.tx)("feedback.noWorkers", "无活跃 worker");
    (0, shared.$)("#feedback-session").textContent = [d.router, workers].filter(Boolean).join(" · ");
    (0, shared.$)("#feedback-errors").textContent = d.errors.length ? d.errors.join("\n") : (0, shared.tx)("feedback.noErrors", "暂无");
  }
  function renderAttachment() {
    (0, shared.$)("#feedback-attachment").hidden = !attachment;
    if (!attachment) return;
    (0, shared.$)("#feedback-thumb").src = attachment.url;
    (0, shared.$)("#feedback-file-name").textContent = `${attachment.file.name} · ${(0, shared.fmtSize)(attachment.file.size)}`;
  }
  function attach(file) {
    if (!SCREENSHOT_TYPES.has(file?.type)) {
      (0, shared.toast)((0, shared.tx)("feedback.invalidImage", "请选择 PNG、JPEG、GIF、WebP 或 SVG 图片"), "attn");
      return;
    }
    if (file.size > MAX_SCREENSHOT_SIZE) {
      (0, shared.toast)((0, shared.tx)("feedback.tooLarge", "图片不能超过 25 MB"), "attn");
      return;
    }
    if (attachment) URL.revokeObjectURL(attachment.url);
    attachment = { file, url: URL.createObjectURL(file) };
    renderAttachment();
  }
  function acceptFiles(event, files) {
    const list = Array.from(files || []);
    if (!list.length) return;
    event.preventDefault();
    attach(list.find((item) => SCREENSHOT_TYPES.has(item.type)) || list[0]);
  }
  function clearAttachment() {
    if (attachment) URL.revokeObjectURL(attachment.url);
    attachment = null;
    fileInput.value = "";
    renderAttachment();
  }
  function openFeedback(entryID = "", messageText = "", triggerEl = null) {
    if (entryID && shared.nonMainShare?.isVirtualId?.(entryID)) {
      const found = shared.nonMainShare.messageFor?.(entryID, triggerEl);
      const summary = (0, shared.plainLine)(found?.msg?.text || messageText).slice(0, 240);
      anchor = {
        id: "",
        summary,
        session: {
          kind: found?.session?.kind || "",
          id: found?.session?.id || "",
          name: found?.session?.name || "",
          machine: found?.session?.machine || "",
          index: found?.index || 0,
          role: found?.msg?.kind === "user" ? "user" : "assistant",
          summary,
        },
      };
    } else {
      const entry = entryID ? (0, shared.chatEntries)().find((item) => item.id === entryID) : null;
      const summary = (0, shared.plainLine)(entry?.text || messageText).slice(0, 240);
      anchor = entryID ? { id: entryID, summary } : null;
    }
    renderAnchor();
    syncDiagnostics();
    (0, shared.$)("#feedback-error").hidden = true;
    if (!dialog.open) dialog.showModal();
    description.focus({ preventScroll: true });
  }
  function closeDialog() {
    if (!submitting) dialog.close("cancel");
  }

  document.addEventListener("click", (event) => {
    const message = event.target.closest("[data-feedback-entry]");
    if (message) {
      event.preventDefault();
      const msgEl = message.closest(".msg") || message.closest(".ext-msg-wrap")?.querySelector(".msg");
      openFeedback(message.dataset.feedbackEntry, msgEl?.innerText || "", message);
      return;
    }
    if (event.target.closest("[data-feedback-open]")) {
      event.preventDefault();
      openFeedback();
    }
  });
  (0, shared.$)("#feedback-close").addEventListener("click", closeDialog);
  (0, shared.$)("#feedback-cancel").addEventListener("click", closeDialog);
  (0, shared.$)("#feedback-detach").addEventListener("click", () => { anchor = null; renderAnchor(); });
  (0, shared.$)("#feedback-add").addEventListener("click", () => fileInput.click());
  (0, shared.$)("#feedback-remove").addEventListener("click", clearAttachment);
  fileInput.addEventListener("change", () => {
    if (fileInput.files[0]) attach(fileInput.files[0]);
  });
  toggle.addEventListener("click", () => { detailsOpen = !detailsOpen; syncToggle(); if (detailsOpen) syncDiagnostics(); });
  dialog.addEventListener("cancel", (event) => { if (submitting) event.preventDefault(); });
  dialog.addEventListener("click", (event) => { if (event.target === dialog) closeDialog(); });
  dialog.addEventListener("dragover", (event) => {
    if (Array.from(event.dataTransfer?.types || []).includes("Files")) event.preventDefault();
  });
  dialog.addEventListener("drop", (event) => acceptFiles(event, event.dataTransfer?.files));
  description.addEventListener("paste", (event) => acceptFiles(event, event.clipboardData?.files));
  description.addEventListener("keydown", (event) => {
    if (event.key !== "Enter" || !(event.metaKey || event.ctrlKey) || (0, shared.composing)(event)) return;
    event.preventDefault();
    form.requestSubmit();
  });

  async function uploadScreenshot(file) {
    const body = await (0, shared.shrinkImage)(file, file.name);
    const machine = shared.sup.router?.machine || "";
    if ((0, shared.hubSuffix)(machine) && !(0, shared.hubOf)(machine)) await shared.hubsLoaded;
    const uploadName = body === file ? file.name : body.name;
    let result;
    if (globalThis.duomuXfer?.uploadFile) {
      const hub = (0, shared.hubOf)(machine);
      const node = hub ? (0, shared.untag)(machine, hub) : machine;
      result = await globalThis.duomuXfer.uploadFile(body, {
        baseURL: hub ? hub.url : "",
        name: uploadName,
        machine: node || "",
        headers: hub ? { Authorization: "Bearer " + hub.token } : {},
        credentials: hub ? "omit" : "same-origin",
      });
    } else {
      const query = new URLSearchParams({ name: uploadName });
      if (machine) query.set("machine", machine);
      result = await (0, shared.api)("/api/uploads?" + query, { method: "POST", upload: body });
    }
    if (!result.path) throw new Error((0, shared.tx)("pane.noAttachPath", "电脑没有返回附件路径"));
    return { path: result.path, machine };
  }
  form.addEventListener("submit", async (event) => {
    event.preventDefault();
    if (submitting) return;
    const text = description.value.trim();
    if (!text) { description.focus(); return; }
    submitting = true;
    (0, shared.busy)(submit, true, (0, shared.tx)("feedback.dispatching", "派发中…"));
    (0, shared.$)("#feedback-error").hidden = true;
    try {
      let screenshot = { path: "", machine: "" };
      if (attachment) {
        const pending = attachment;
        screenshot = pending.uploaded || await uploadScreenshot(pending.file);
        pending.uploaded = screenshot;
      }
      const result = await (0, shared.api)("/api/super/feedback", {
        hub: false,
        body: {
          description: text,
          entry: anchor?.id || "",
          ...(anchor?.session ? { session: anchor.session } : {}),
          screenshot: screenshot.path,
          screenshot_machine: screenshot.machine,
          client_id: feedbackClientID,
          diagnostics: include.checked ? collectDiagnostics() : undefined,
        },
      });
      form.reset();
      clearAttachment();
      anchor = null;
      feedbackClientID = duomuShareStorage.newID();
      dialog.close("sent");
      location.hash = duomuMainRoute.home;
      (0, shared.toast)((0, shared.tx)("feedback.sent", "已交给 Duomu 排查 · #{id} · 查明后发来确认卡", { id: result.entry }));
    } catch (err) {
      if (err.message === "unauthorized") {
        dialog.close("unauthorized");
        (0, shared.toast)((0, shared.tx)("feedback.loginExpired", "登录已过期，请重新登录"), "attn");
        return;
      }
      const error = (0, shared.$)("#feedback-error");
      error.textContent = err.message;
      error.hidden = false;
    } finally {
      submitting = false;
      (0, shared.busy)(submit, false, (0, shared.tx)("feedback.start", "开始排查"));
    }
  });
  globalThis.DuomuI18n?.onChange?.(() => {
    syncToggle();
    syncSubmitHint();
    renderAnchor();
    if (dialog.open) syncDiagnostics();
  });
  syncToggle();
});
