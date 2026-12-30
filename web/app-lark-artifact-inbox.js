/* Connect the Feishu reader to the real inbox: authoritative extension gate
 * updates arrive through fetchAuto, while this adapter opens and paginates a
 * source conversation when its message is not mounted. The reader's content
 * shows in the file reader. */
duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get locateInboxMessage() { return locateMessage; },
    get releaseLarkPane() { return releaseLarkPane; },
  };
  const reader = window.duomuLarkReader;
  // The file reader's history entry while it shows Feishu content.
  const LARK_PANE = "feishu:reader";
  let hosted = null; // the reader's root while it is the file reader's body
  const showing = () => hosted?.parentNode === (0, shared.$)("#fv-body") &&
    (0, shared.$)("#app").classList.contains("has-file");
  if (!reader) return;
  function setHosted(root) {
    hosted = root;
    (0, shared.$)("#app").classList.toggle("has-lark-file", !!root);
  }
  // Feishu content opens in the file reader beside the conversation: its
  // width, drag handle, history step, close and Escape are the file reader's.
  function openLarkPane(root) {
    if (showing()) return;
    const body = (0, shared.$)("#fv-body");
    shared.fileSeq++;
    (0, shared.abortFileLoad)();
    shared.fileImageZoom = null;
    shared.quoteSelection.clear();
    (0, shared.closeFeedbackMenu)();
    shared.fvCur = null;
    // Quotes go to the conversation it was opened from, as for a file.
    const context = (0, shared.feedbackContext)();
    if (shared.feedbackOrigin !== context) shared.feedbackTarget = context;
    shared.feedbackOrigin = context;
    (0, shared.loadTargetDefault)();
    (0, shared.drawFeedback)(); // nothing to quote until the content renders
    body.classList.remove("is-code", "plain");
    (0, shared.syncFileBar)("fv", {});
    body.replaceChildren(root);
    setHosted(root);
    (0, shared.showFilePane)(LARK_PANE, false, { lark: true });
  }
  // The file reader closed or moved on to other content: close the tabs.
  function releaseLarkPane(restoreFocus) {
    const wasHosted = !!hosted;
    setHosted(null);
    if (wasHosted) reader.close(restoreFocus);
  }
  reader.configure({
    narrow: shared.narrow,
    api(body, opts) {
      return (0, shared.api)("/api/super/lark-artifact/read", { body, signal: opts?.signal });
    },
    applyPerm(body, opts) {
      return (0, shared.api)("/api/super/lark-artifact/apply-permission", { body, signal: opts?.signal });
    },
    onVisibility(visible, root) {
      if (visible) openLarkPane(root);
      else if (showing()) {
        // The content stays drawn until history has stepped back. Closing the
        // file reader then clears has-lark-file together with has-file.
        hosted = null;
        (0, shared.dismissFile)();
      }
    },
    onRender({ title, subtitle, tab, body, shareMeta }) {
      if (!showing()) return;
      (0, shared.$)("#fv-name").textContent = title;
      (0, shared.$)("#fv-path").textContent = subtitle;
      // The browser link sits in the header, as for HTML files and PRs.
      const urls = (tab || shareMeta) && window.duomuLarkCore.resolveShareURLs(tab?.response, tab?.shareMeta || shareMeta);
      (0, shared.syncFileBar)("fv", { wideHref: urls?.browser || "", wideTitle: shared.tx("reader.openInBrowser", "在浏览器中打开"), wideKey: "reader.openInBrowser" });
      shared.quoteSelection.clear();
      shared.fvCur = tab?.response && quoteSource(tab, body, title);
      (0, shared.drawFeedback)();
    },
    onMediaOpen(items, index) {
      (0, shared.openLightbox)?.(items, index);
    },
  });

  // Selected text quotes like a file's: by section in a document, by rows in
  // a sheet, sourced by the Feishu link (to the block where Feishu has one).
  function quoteSource(tab, body, title) {
    const sheet = tab.format === "csv" || tab.kind === "sheet";
    const base = String(tab.response.url || tab.response.browser_url || "").replace(/#.*$/, "");
    if (!base) return null;
    const marks = [];
    let heading = "";
    if (sheet) {
      for (const th of body.querySelectorAll(".lk-grid tbody tr > th.lk-coord")) th.parentElement.dataset.sourceLine = th.textContent.trim();
    } else {
      body.querySelectorAll("[data-lk-block]").forEach((el, i) => {
        el.dataset.sourceLine = String(i + 1);
        if (/^H[1-6]$/.test(el.tagName)) heading = el.textContent.trim();
        marks.push({ block: el.dataset.lkBlock, heading });
      });
    }
    // The wire keeps the Chinese type name (as the rest of the quote header);
    // the draft chip shows it in the page's language.
    const kind = sheet ? "sheet" : tab.kind;
    const node = window.duomuLarkCore.kindLabel(kind, (key, zh) => zh) || "飞书文档";
    return {
      kind: "lark", node, label: window.duomuLarkCore.kindLabel(kind, shared.tx) || node, title, path: base, machine: "",
      version: String(tab.response.revision_id || 1), partial: false, code: false, at: new Date().toISOString(),
      body: (0, shared.$)("#fv-body"), root: body,
      onError: (err) => (0, shared.toast)(err.message, "attn"),
      quoteAt: (a) => sheet ? { kind: "lark", sheet: true, url: tab.response.url || base }
        : { kind: "lark", heading: marks[a - 1]?.heading || "", url: base + (marks[a - 1]?.block ? "#" + marks[a - 1].block : "") },
    };
  }
  reader.applyExtensionState(shared.autoData.ext?.extensions);
  window.duomuLarkChat?.configure({
    pane: () => shared.current || "",
    external: () => shared.extCur || "",
    fetchExtensions: () => (0, shared.fetchAuto)("ext"),
    cards: (urls) => (0, shared.api)("/api/super/lark-artifact/cards", { body: { urls } }),
    tx: shared.tx,
  });
  reader.setMessageLocator(locateMessage);

  function mountedMessage(conv, messageId) {
    const node = document.querySelector(`#inbox-detail [data-msg-id="${CSS.escape(messageId)}"]`);
    if (!node) return null;
    const cardConv = node.closest(".conv-card")?.getAttribute("data-conv-id");
    return !cardConv || cardConv === conv ? node : null;
  }

  async function openInboxRoute() {
    shared.autoTab = "inbox";
    shared.store.set("autoTab", "inbox");
    if (location.hash === "#/auto") {
      (0, shared.openAuto)();
      return;
    }
    await new Promise((resolve) => {
      window.addEventListener("hashchange", () => requestAnimationFrame(resolve), { once: true });
      location.hash = "#/auto";
    });
  }

  async function locateMessage(conv, messageId, topic = null) {
    if (!conv?.startsWith("larkx:") || !messageId) return null;
    await openInboxRoute();
    await (0, shared.openInboxConv)(conv, false);
    if (topic) {
      const active = () => shared.inboxCur === conv;
      const target = topic.thread && messageId !== topic.root ? { thread_id: topic.thread, message_id: messageId } : null;
      if (!(await shared.inboxLark.openLinkedTopic(topic.root, active, target, false))) throw new Error("source topic unavailable");
      return mountedMessage(conv, messageId);
    }
    for (let page = 0; page < 12; page++) {
      if (shared.inboxCur !== conv) throw new Error("source conversation changed before history was searched");
      const mounted = mountedMessage(conv, messageId);
      if (mounted) return mounted;
      if (shared.inboxDetail?.history_unavailable || shared.inboxDetail?.history_connecting) {
        throw new Error("source history unavailable");
      }
      const cursor = shared.inboxOlder?.next;
      if (!cursor) break;
      await (0, shared.loadInboxOlder)();
      if (shared.inboxCur !== conv) throw new Error("source conversation changed while history loaded");
      const loadedNode = mountedMessage(conv, messageId);
      if (loadedNode) return loadedNode;
      if (shared.inboxOlder?.error) throw new Error(shared.inboxOlder.error);
      if (shared.inboxOlder?.next === cursor) throw new Error("source history cursor did not advance");
    }
    if (shared.inboxCur !== conv) throw new Error("source conversation changed before history search finished");
    const mounted = mountedMessage(conv, messageId);
    if (mounted) return mounted;
    if (shared.inboxDetail?.history_unavailable || shared.inboxDetail?.history_connecting || shared.inboxOlder?.error) {
      throw new Error("source history unavailable");
    }
    // Reaching the page cap with a cursor left means older messages were not
    // searched; only a fully exhausted history can report a missing message.
    if (shared.inboxOlder?.next) throw new Error("source history page limit reached");
    return null;
  }
});
