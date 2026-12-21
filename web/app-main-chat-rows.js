// Keyed, single-pass row rendering for the main conversation.
//
// The old pipeline built one HTML string, wiped #super-thread and then let
// app-topics re-insert topic headers in a second pass — two structural writes
// per refresh with two different scroll compensators. Here every row carries
// a stable key and a content signature: unchanged rows keep their DOM nodes
// (rich iframes, selections, hover and open trays survive), and topic headers
// are produced as ordinary rows in the same list.
duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get chatRowKeys() { return KEYS; },
    get computeTopicDecorations() { return computeTopicDecorations; },
    get patchThreadRows() { return patchThreadRows; },
  };

  const KEYS = {
    hello: "hello",
    unread: "unread-sep",
    needs: "needs",
    routerError: "router-error",
    pagerOlder: "pager:older",
    pagerNewer: "pager:newer",
    msg: (id) => "msg:" + id,
    evt: (id) => "evt:" + id,
    pending: (clientId) => "local:" + clientId,
    sepBefore: (id) => "sep:before:" + id,
    ptSeg: (topic, firstId) => "ptseg:" + topic + ":" + firstId,
  };

  // Pure topic assignment over the visible entries: which topic each entry
  // belongs to, where a topic header starts a new run and where a run ends.
  // Keyed by entry object so pending messages without a server id still get
  // their topic attributes.
  function computeTopicDecorations(entries) {
    const T = window.duomuTopics;
    const byTopic = T?.effectiveTopics ? T.effectiveTopics(entries) : new Map();
    const meta = new Map();
    let prev = "";
    let prevRec = null;
    for (const e of entries) {
      const name = byTopic.get(e) || "";
      if (!name) {
        if (prevRec) prevRec.end = true;
        prev = "";
        prevRec = null;
        continue;
      }
      const start = name !== prev;
      if (start && prevRec) prevRec.end = true;
      const rec = { topic: name, start, end: false };
      meta.set(e, rec);
      prev = name;
      prevRec = rec;
    }
    if (prevRec) prevRec.end = true;
    return meta;
  }

  const ROOT_TAG_RE = /^\s*<([a-zA-Z][a-zA-Z0-9-]*)/;
  function rootTagOf(html) {
    const m = typeof html === "string" ? ROOT_TAG_RE.exec(html) : null;
    return m ? m[1].toUpperCase() : "";
  }

  function decorateRow(el, row) {
    if (el.dataset.rowKey !== row.key) el.dataset.rowKey = row.key;
    if (el.dataset.rowSig !== row.sig) el.dataset.rowSig = row.sig;
    if (row.ptTopic) {
      if (el.dataset.ptTopic !== row.ptTopic) el.dataset.ptTopic = row.ptTopic;
    } else if ("ptTopic" in el.dataset || el.hasAttribute("data-pt-topic")) {
      el.removeAttribute("data-pt-topic");
    }
    if (row.ptSeg) {
      if (el.dataset.ptSeg !== row.ptSeg) el.dataset.ptSeg = row.ptSeg;
    }
    if (row.ptEnd) {
      if (!el.hasAttribute("data-pt-end")) el.setAttribute("data-pt-end", "");
    } else if (el.hasAttribute("data-pt-end")) {
      el.removeAttribute("data-pt-end");
    }
  }

  // Carry the open state of rich-detail trays onto a replacement row.
  function migrateRichDetails(previous, fresh) {
    const oldTrays = previous.querySelectorAll(".rich-details");
    if (!oldTrays.length) return;
    fresh.querySelectorAll(".rich-details").forEach((detail, i) => {
      const old = oldTrays[i];
      if (old?.firstElementChild && detail.firstElementChild &&
        old.firstElementChild.innerHTML === detail.firstElementChild.innerHTML) {
        detail.open = old.open;
      }
    });
  }

  // Carry the mobile tap-to-reveal (.show-time) state onto a replacement row
  // before insertion so the action bar never flickers or shrinks for a frame.
  function migrateShowTime(previous, fresh) {
    const oldMsg = previous.querySelector?.(".msg.show-time");
    if (!oldMsg) return;
    const nextMsg = fresh.querySelector?.(".msg");
    if (nextMsg && (!oldMsg.dataset?.id || !nextMsg.dataset?.id || oldMsg.dataset.id === nextMsg.dataset.id)) {
      nextMsg.classList.add("show-time");
    }
  }

  // Apply the new row list with node reuse wherever key + signature match.
  // Unchanged nodes stay connected inside the same parent the whole time:
  // detaching a row through a DocumentFragment would reload its sandboxed
  // iframes and clear the active text selection. Stale nodes (including a
  // same-key replacement's old node) are removed BEFORE the ordered alignment
  // pass, so edits above a kept row never re-insert the rows below it.
  // Returns the keys whose nodes were freshly created or replaced.
  function patchThreadRows(box, rows) {
    const previous = new Map();
    for (const el of box.children) {
      const k = el.dataset?.rowKey;
      if (k) previous.set(k, el);
    }
    // Pass 1: decide the exact kept set BEFORE parsing any HTML so unchanged
    // rows never enter template.innerHTML.
    const kept = new Set();
    const dirty = [];
    const dirtyIndices = [];
    rows.forEach((row, i) => {
      const existing = previous.get(row.key);
      const wantTag = existing ? rootTagOf(row.html) : "";
      if (existing && existing.dataset.rowSig === row.sig &&
          (!wantTag || existing.tagName === wantTag)) {
        kept.add(existing);
      } else {
        dirty.push(row);
        dirtyIndices.push(i);
      }
    });
    // Parse ONLY dirty rows (0 bytes parsed when no row HTML changed).
    let freshByIndex = null;
    if (dirty.length) {
      const template = document.createElement("template");
      template.innerHTML = dirty.map((r) => r.html).join("");
      const parsed = [...template.content.children];
      if (parsed.length !== dirty.length) {
        // A row descriptor must map 1:1 to an element; fall back to a hard
        // replace rather than silently dropping content.
        const full = document.createElement("template");
        full.innerHTML = rows.map((r) => r.html).join("");
        box.replaceChildren(...full.content.childNodes);
        return new Set(rows.map((r) => r.key));
      }
      freshByIndex = new Map();
      for (let d = 0; d < dirty.length; d++) {
        const idx = dirtyIndices[d];
        const fresh = parsed[d];
        freshByIndex.set(idx, fresh);
        const existing = previous.get(dirty[d].key);
        if (existing) {
          migrateRichDetails(existing, fresh);
          migrateShowTime(existing, fresh);
        }
      }
    }
    // Pass 2: drop every non-kept child first (same-key old nodes, removed
    // rows and any keyless stray markup), so the alignment cursor only walks
    // surviving nodes.
    for (const el of [...box.children]) {
      if (!kept.has(el)) el.remove();
    }
    // Pass 3: align order in place. Kept nodes move only when their order
    // actually changed; fresh nodes insert before the current cursor.
    const changed = new Set();
    let cursor = box.firstChild;
    rows.forEach((row, i) => {
      const existing = previous.get(row.key);
      if (kept.has(existing)) {
        decorateRow(existing, row);
        if (existing !== cursor) box.insertBefore(existing, cursor);
        cursor = existing.nextSibling;
      } else {
        const fresh = freshByIndex.get(i);
        decorateRow(fresh, row);
        box.insertBefore(fresh, cursor);
        changed.add(row.key);
      }
    });
    return changed;
  }
});
