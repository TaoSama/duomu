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
    get patchFocusedPinRow() { return patchFocusedPinRow; },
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

  // Patch the updated row around the focused pin without detaching its ancestors.
  function patchFocusedPinRow(previous, fresh) {
    const pin = document.activeElement;
    if (!pin?.matches(".reply-defer") || !previous.contains(pin)) return false;
    const id = CSS.escape(pin.dataset.deferPending || pin.dataset.resumePending);
    const next = fresh.querySelector(`.reply-defer:is([data-defer-pending="${id}"], [data-resume-pending="${id}"])`);
    if (!next) return false;
    const ancestors = [];
    let current = pin, replacement = next;
    while (current && replacement && current.tagName === replacement.tagName) {
      ancestors.push([current, replacement]);
      if (current === previous || replacement === fresh) break;
      current = current.parentElement;
      replacement = replacement.parentElement;
    }
    if (current !== previous || replacement !== fresh) return false;
    pin.replaceChildren(...next.childNodes);
    for (let i = 0; i < ancestors.length; i++) {
      const [element, incoming] = ancestors[i];
      for (const { name } of [...element.attributes]) {
        if (!incoming.hasAttribute(name) && !(element === pin && name === "aria-disabled")) element.removeAttribute(name);
      }
      for (const { name, value } of incoming.attributes) {
        if (element.getAttribute(name) !== value) element.setAttribute(name, value);
      }
      if (!i) continue;
      const [child, nextChild] = ancestors[i - 1];
      const oldChildren = [...element.childNodes], newChildren = [...incoming.childNodes];
      const oldIndex = oldChildren.indexOf(child), newIndex = newChildren.indexOf(nextChild);
      for (const [oldNodes, newNodes, insertBefore] of [
        [oldChildren.slice(0, oldIndex), newChildren.slice(0, newIndex), child],
        [oldChildren.slice(oldIndex + 1), newChildren.slice(newIndex + 1), null],
      ]) {
        if (oldNodes.length === newNodes.length && oldNodes.every((node, j) => node.isEqualNode(newNodes[j]))) continue;
        oldNodes.forEach((node) => node.remove());
        newNodes.forEach((node) => element.insertBefore(node, insertBefore));
      }
    }
    return true;
  }

  // Apply the new row list with node reuse wherever key + signature match.
  // Unchanged nodes stay connected inside the same parent the whole time:
  // detaching a row through a DocumentFragment would reload its sandboxed
  // iframes and clear the active text selection. Stale nodes (including a
  // same-key replacement's old node) are removed BEFORE the ordered alignment
  // pass, so edits above a kept row never re-insert the rows below it.
  // Returns the keys whose rows were created or changed.
  const drawnHTML = new WeakMap(); // row -> the markup it shows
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
    const changed = new Set();
    rows.forEach((row, i) => {
      const existing = previous.get(row.key);
      const wantTag = existing ? rootTagOf(row.html) : "";
      if (existing && existing.dataset.rowSig === row.sig &&
          (!wantTag || existing.tagName === wantTag)) {
        kept.add(existing);
      } else if (existing && shared.patchRow?.(existing, drawnHTML.get(existing), row.html)) {
        // Its buttons stay under a finger that is pressing one.
        drawnHTML.set(existing, row.html);
        kept.add(existing);
        changed.add(row.key);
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
          if (patchFocusedPinRow(existing, fresh)) {
            kept.add(existing);
            drawnHTML.delete(existing); // patched another way: replaced whole next time
          }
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
        shared.rememberRow?.(fresh);
        drawnHTML.set(fresh, row.html);
        changed.add(row.key);
      }
    });
    return changed;
  }
});
