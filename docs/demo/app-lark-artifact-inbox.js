/* Connect the Feishu reader to the real inbox: authoritative extension gate
 * updates arrive through fetchAuto, while this adapter opens and paginates a
 * source conversation when its message is not mounted. */
collieApp.register(function* (shared) {
  "use strict";
  yield {};
  const reader = window.collieLarkReader;
  if (!reader) return;
  let overlayRoot = null;
  reader.configure({
    api(body, opts) {
      return (0, shared.api)("/api/super/lark-artifact/read", { body, signal: opts?.signal });
    },
    onVisibility(visible, root) {
      if (visible) {
        if (overlayRoot === root) return;
        overlayRoot = root;
        // One-shot layer: Back closes the reader without restoring cleared
        // bodies on Forward; manual close consumes its own history entry.
        (0, shared.trackOverlay)(root, null, () => reader.close());
      } else {
        if (overlayRoot !== root) return;
        overlayRoot = null;
        (0, shared.untrackOverlay)(root);
      }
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
