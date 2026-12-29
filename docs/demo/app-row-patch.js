// Updates a main chat row in place from the markup it was drawn with and the
// new one, for the very same message only (its id comes from the hub).
//
// The time or the state of a message changes far more often than the message.
// Its row keeps its elements then, and with them focus and opened trays: only
// attributes and pieces that differ between the two markups are touched. What other modules added to the
// row or switched on it (cards, an opened tray, a tapped message) is in
// neither markup and stays.
duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get rememberRow() { return remember; },
    get patchRow() { return patchRow; },
  };

  // Text that is replaced block by block; blocks are finished by rich-text.js.
  const BODY = ".chat-quote-body";
  // Changed as one piece. Cards for links in the text join this list, and are
  // only drawn again for a new message.
  const WHOLE_ROW = ".reply-files";
  const CONTROL = "BUTTON, A, SUMMARY, INPUT, SELECT, TEXTAREA";
  // How a control looks right now; every other attribute says which one it is.
  const LOOK = /^(?:class|style|title|disabled|hidden|tabindex|aria-.*|data-tip|data-i18n.*)$/;
  const drawn = new WeakMap(); // element -> the child nodes its markup made

  const isPiece = (el) => !el.firstElementChild || el.matches(CONTROL) || el.namespaceURI !== "http://www.w3.org/1999/xhtml";

  // Call right after a row is inserted, before other modules add to it.
  function remember(el) {
    if (isPiece(el)) return;
    drawn.set(el, [...el.childNodes]);
    if (!el.matches(BODY)) for (const child of el.children) remember(child);
  }

  const identity = (node) => {
    if (node.nodeType !== 1) return String(node.nodeType);
    if (!node.matches(CONTROL)) return node.tagName + "." + (node.classList[0] || "");
    return node.tagName + [...node.attributes].filter((a) => !LOOK.test(a.name)).map((a) => a.name + "=" + a.value).sort().join("\n");
  };

  function patchAttributes(live, was, now) {
    for (const { name, value } of [...was.attributes]) {
      if (name === "class") continue;
      if (!now.hasAttribute(name) && live.getAttribute(name) === value) live.removeAttribute(name);
    }
    for (const { name, value } of now.attributes) {
      if (name !== "class" && was.getAttribute(name) !== value) live.setAttribute(name, value);
    }
    for (const name of was.classList) if (!now.classList.contains(name)) live.classList.remove(name);
    for (const name of now.classList) if (!was.classList.contains(name)) live.classList.add(name);
  }

  // Which old child each new child continues, in order; -1 for a new one.
  function pair(old, next, body) {
    const from = next.map(() => -1), both = Math.min(old.length, next.length);
    let head = 0, tail = 0;
    while (head < both && old[head].isEqualNode(next[head])) { from[head] = head; head++; }
    while (tail < both - head && old[old.length - 1 - tail].isEqualNode(next[next.length - 1 - tail])) {
      from[next.length - 1 - tail] = old.length - 1 - tail; tail++;
    }
    if (body) return from;
    const names = old.map(identity);
    for (let j = head, i = head; j < next.length - tail; j++) {
      const at = names.indexOf(identity(next[j]), i);
      if (at < 0 || at >= old.length - tail) continue;
      from[j] = at;
      i = at + 1;
    }
    return from;
  }

  // False when the element no longer holds what its markup made.
  function patch(live, was, now) {
    if (was.isEqualNode(now)) return true;
    if (was.matches(WHOLE_ROW)) return false;
    patchAttributes(live, was, now);
    if (was.innerHTML === now.innerHTML) return true;
    if (isPiece(was) || isPiece(now)) {
      drawn.delete(live);
      live.replaceChildren(...now.childNodes);
      remember(live);
      return true;
    }
    const nodes = drawn.get(live), old = [...was.childNodes], next = [...now.childNodes];
    if (nodes?.length !== old.length) return false;
    const from = pair(old, next, now.matches(BODY)), used = new Set(from);
    for (let i = 0; i < old.length; i++) {
      if (used.has(i)) continue;
      if (nodes[i].parentNode !== live) return false;
      nodes[i].remove();
    }
    const result = new Array(next.length);
    let before = null;
    for (let j = next.length - 1; j >= 0; j--) {
      const i = from[j];
      if (i < 0) {
        live.insertBefore(next[j], before);
        if (next[j].nodeType === 1) remember(next[j]);
        result[j] = before = next[j];
        continue;
      }
      const node = result[j] = nodes[i];
      if (!old[i].isEqualNode(next[j])) {
        if (node.parentNode !== live) return false;
        if (node.nodeType !== 1) node.data = next[j].data;
        else if (!patch(node, old[i], next[j])) return false;
      }
      if (node.parentNode === live) before = node;
    }
    drawn.set(live, result);
    return true;
  }

  function parse(html) {
    const template = document.createElement("template");
    template.innerHTML = html;
    return template.content.children.length === 1 ? template.content.firstElementChild : null;
  }

  // Only the row of the very same message is kept.
  const messageId = (row) => (row.matches(".msg[data-id]") ? row : row.querySelector(".msg[data-id]"))?.dataset.id;

  // Returns whether the row now shows `html`. After false it may be half
  // changed and has to be replaced.
  function patchRow(row, oldHTML, html) {
    if (!oldHTML || !drawn.has(row)) return false;
    const was = parse(oldHTML), now = parse(html);
    return !!was && !!now && was.tagName === now.tagName && messageId(was) === messageId(now) && patch(row, was, now);
  }
});
