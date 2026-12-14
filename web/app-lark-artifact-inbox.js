/* Connect the Feishu reader to the real inbox: authoritative extension gate
 * updates arrive through fetchAuto, while this adapter opens and paginates a
 * source conversation when its message is not mounted. The reader's content
 * shows in the file reader. */
collieApp.register(function* (shared) {
  "use strict";
  yield {
    get releaseLarkPane() { return releaseLarkPane; },
  };
  const reader = window.collieLarkReader;
  // The file reader's history entry while it shows Feishu content.
  const LARK_PANE = "feishu:reader";
  let hosted = null; // the reader's root while it is the file reader's body
  const showing = () => hosted?.parentNode === (0, shared.$)("#fv-body") &&
    (0, shared.$)("#app").classList.contains("has-file");
  if (!reader) return;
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
    (0, shared.drawFeedback)(); // no file to quote: hides the quote bar
    body.classList.remove("is-code", "plain");
    (0, shared.syncFileBar)("fv", {});
    root.classList.add("is-hosted");
    body.replaceChildren(root);
    hosted = root;
    (0, shared.showFilePane)(LARK_PANE, false, { lark: true });
  }
  // The file reader closed or moved on to other content: close the tabs.
  function releaseLarkPane(restoreFocus) {
    if (!hosted) return;
    hosted = null;
    reader.close(restoreFocus);
  }
  reader.configure({
    api(body, opts) {
      return (0, shared.api)("/api/super/lark-artifact/read", { body, signal: opts?.signal });
    },
    onVisibility(visible, root) {
      if (visible) openLarkPane(root);
      else if (showing()) {
        hosted = null;
        (0, shared.dismissFile)();
      }
    },
    onTitle(title, subtitle) {
      if (!showing()) return;
      (0, shared.$)("#fv-name").textContent = title;
      (0, shared.$)("#fv-path").textContent = subtitle;
    },
  });
  reader.applyExtensionState(shared.autoData.ext?.extensions);
  window.collieLarkChat?.configure({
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

  async function locateMessage(conv, messageId) {
    if (!conv?.startsWith("larkx:") || !messageId) return null;
    await openInboxRoute();
    await (0, shared.openInboxConv)(conv, false);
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
