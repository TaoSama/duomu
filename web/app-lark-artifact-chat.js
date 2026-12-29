/* Feishu links in chat messages: Duomu's replies (main chat, other chat
 * threads, the run pane) and agent session messages (managed and external).
 * With larkx on, a readable link in a message's text also gets a compact
 * reply-file card, and the card, attachment cards and the link itself open
 * in the Feishu reader. Otherwise everything stays a plain link to Feishu.
 * The inbox handles its own Feishu links directly (app-lark-artifact-reader.js).
 * Standalone like the reader; app-lark-artifact-inbox.js wires in the app. */
(() => {
  "use strict";
  const reader = globalThis.duomuLarkReader, C = globalThis.duomuLarkCore;
  if (!reader || !C) return;
  // App hooks: the open pane and external session, the larkx state fetch, the
  // link previews and translation. Without them session links stay plain links.
  let app = { pane: () => "", external: () => "", fetchExtensions: null, cards: null, tx: (key, zh) => zh };
  function configure(hooks = {}) {
    app = { ...app, ...hooks };
    rescan();
  }
  // A Duomu entry's read is checked against the entry; a session's is not
  // (its transcript stays on the machine that ran it).
  const ENTRY_SURFACES = "#super-thread, #run-thread";
  const SESSION_SURFACES = "#thread, #x-thread";
  const SURFACES = `${ENTRY_SURFACES}, ${SESSION_SURFACES}`;
  const TEXT_CARD = "data-lk-text-card";
  const cardSigs = new WeakMap(); // message -> the text-link cards it shows

  function sourceOf(el) {
    const msg = el.closest(".msg.assistant");
    if (!msg?.closest(SURFACES)) return null;
    if (msg.closest(ENTRY_SURFACES)) {
      const entry = msg.getAttribute("data-id") || "";
      return entry ? { entry } : null;
    }
    const id = msg.closest("#x-thread") ? app.external() && "ext:" + app.external() : app.pane() && "pane:" + app.pane();
    return id ? { session: id } : null;
  }
  document.addEventListener("click", (event) => {
    if (!reader.readable() || event.defaultPrevented || event.button !== 0 ||
      event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    if (event.target.closest?.(".im-link-ext")) return;
    const a = event.target.closest?.("a[href]");
    const url = a && (a.dataset.larkUrl || a.getAttribute("href") || "");
    const ref = url && C.larkDocRef(url);
    const source = ref && sourceOf(a);
    if (!source) return; // not readable here: the link opens Feishu
    event.preventDefault();
    event.stopPropagation();
    // A card's text is its label when untitled; only a link's own text names it.
    const title = a.classList.contains("reply-file-lark") ? a.dataset.larkTitle || "" : C.linkTitle(a.textContent);
    reader.openLink({ ...source, url, title, kind: ref.kind, opener: a });
  }, true);

  // Text-link cards join the attachment cards (deduplicated by document), or
  // sit where those would: after the text and images, before choices and actions.
  function enhance(msg) {
    let cards = "";
    if (reader.readable() && sourceOf(msg)) {
      const attached = [...msg.querySelectorAll("a.reply-file-lark[data-lark-url]")]
        .filter((a) => !a.closest(`[${TEXT_CARD}]`)).map((a) => a.dataset.larkUrl);
      const links = [...msg.querySelectorAll("a[href]")]
        .filter((a) => !a.closest(".reply-files, pre, code"))
        .map((a) => ({ url: a.getAttribute("href"), text: a.textContent }));
      cards = C.textLinkCards(attached, links, app.tx, ` ${TEXT_CARD}`);
    }
    if ((cardSigs.get(msg) || "") === cards) return;
    cardSigs.set(msg, cards);
    msg.querySelectorAll(`[${TEXT_CARD}]`).forEach((el) => el.remove());
    msg.querySelectorAll(`ul.reply-files:empty`).forEach((el) => el.remove());
    if (!cards) return;
    const list = msg.querySelector(":scope > ul.reply-files");
    if (list) {
      list.insertAdjacentHTML("beforeend", cards);
      return;
    }
    const html = `<ul class="reply-files" role="list" ${TEXT_CARD}>${cards}</ul>`;
    const after = msg.querySelector(":scope > :is(.reply-opts, .opts, .run-more, .msg-acts)");
    if (after) after.insertAdjacentHTML("beforebegin", html);
    else msg.insertAdjacentHTML("beforeend", html);
  }

  // Cards get the inbox's preview of their link from the Feishu extension,
  // asked once per page; a failed ask is retried after a while.
  const MAX_PREVIEWS = 20, PREVIEW_RETRY_MS = 60000; // the hub answers at most 20 links per ask
  const previews = new Map(); // url -> link-card node, or null while asked or unavailable
  const wanted = new Set();
  let asking = false;
  const cardsIn = (root) => root.querySelectorAll("a.reply-file-lark[data-lark-url]:not([data-lk-preview])");
  function preview(msg) {
    for (const a of cardsIn(msg)) {
      const url = a.dataset.larkUrl;
      if (previews.has(url)) C.paintLinkPreview(a, previews.get(url));
      else wanted.add(url);
    }
  }
  async function askPreviews() {
    if (asking || !wanted.size || !app.cards) return;
    asking = true;
    const urls = [...wanted].slice(0, MAX_PREVIEWS);
    for (const url of urls) {
      wanted.delete(url);
      previews.set(url, null);
    }
    try {
      const res = await app.cards(urls);
      for (const card of res?.cards || []) if (urls.includes(card.url)) previews.set(card.url, card);
    } catch (err) {
      console.warn("Feishu link previews unavailable", err);
    }
    // Links Feishu has not settled yet (not signed in, a failed or busy
    // lookup) keep their cards as drawn and are asked again after a pause.
    const unsettled = urls.filter((url) => previews.get(url) === null);
    if (unsettled.length) {
      setTimeout(() => {
        for (const url of unsettled) if (previews.get(url) === null) previews.delete(url);
        rescan();
      }, PREVIEW_RETRY_MS);
    }
    asking = false;
    for (const surface of document.querySelectorAll(SURFACES)) {
      for (const a of cardsIn(surface)) {
        const card = previews.get(a.dataset.larkUrl);
        if (card) C.paintLinkPreview(a, card);
      }
    }
    askPreviews();
  }

  // Until the larkx state is known, the first Feishu link drawn asks for it.
  let stateAsked = false;
  function askState(msgs) {
    if (stateAsked || reader.extensionKnown() || !app.fetchExtensions) return;
    const linked = msgs.some((msg) => [...msg.querySelectorAll("a[href]")].some((a) => C.isLarkURL(a.getAttribute("href") || "")));
    if (!linked) return;
    stateAsked = true;
    // A sign-in prompt resolves the fetch without an answer: ask again after it.
    Promise.resolve(app.fetchExtensions()).then(
      () => { if (!reader.extensionKnown()) stateAsked = false; },
      () => { stateAsked = false; });
  }

  const pending = new Set();
  let queued = false;
  function flush() {
    queued = false;
    const msgs = [...pending].filter((msg) => msg.isConnected);
    pending.clear();
    askState(msgs);
    for (const msg of msgs) {
      enhance(msg);
      if (reader.readable() && sourceOf(msg)) preview(msg);
    }
    askPreviews();
  }
  function queue(msgs) {
    for (const msg of msgs) pending.add(msg);
    if (queued || !pending.size) return;
    queued = true;
    requestAnimationFrame(flush);
  }
  // Only the messages a change touched: a text edit or a node added inside a
  // message is that message; nodes added to a thread are whole messages.
  const messagesOf = (node) => {
    const el = node.nodeType === 1 ? node : node.parentElement;
    const own = el?.closest(".msg.assistant");
    return own ? [own] : el?.querySelectorAll ? [...el.querySelectorAll(".msg.assistant")] : [];
  };
  const observer = new MutationObserver((records) => {
    const msgs = [];
    for (const record of records) {
      const inside = (record.target.nodeType === 1 ? record.target : record.target.parentElement)?.closest(".msg.assistant");
      // A painted card preview changes no links.
      if (inside && record.target.closest?.("a.reply-file-lark")) continue;
      if (inside) {
        // Adding or removing our own cards needs no new pass.
        const nodes = [...record.addedNodes, ...record.removedNodes];
        if (!nodes.length || !nodes.every((n) => n.nodeType === 1 && n.hasAttribute(TEXT_CARD))) msgs.push(inside);
      } else {
        for (const node of record.addedNodes) msgs.push(...messagesOf(node));
      }
    }
    queue(msgs);
  });
  // The shell builds the surfaces at start, so they are watched on first scan.
  const watched = new WeakSet();
  function rescan() {
    const surfaces = [...document.querySelectorAll(SURFACES)];
    for (const el of surfaces) {
      if (watched.has(el)) continue;
      watched.add(el);
      observer.observe(el, { childList: true, subtree: true, characterData: true });
    }
    queue(surfaces.flatMap((el) => [...el.querySelectorAll(".msg.assistant")]));
  }
  reader.onReadableChange(rescan);
  rescan();
  globalThis.duomuLarkChat = { configure, rescan };
})();
