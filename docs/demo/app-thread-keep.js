// Rendered rows of the sessions you just left, so going back does not build
// them again.
//
// This only saves DOM work. What a session shows is still decided by
// drawThread: it runs over the kept rows with the cached messages at once and
// with the live snapshot after that, and replaces every row that differs.
duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get parkThread() { return park; },
    get unparkThread() { return unpark; },
    get dropParkedThreads() { return drop; },
    get parkedThreadStats() { return { threads: parked.size, elements }; },
  };

  const MAX_THREADS = 8;
  const MAX_THREAD_ELEMENTS = 8000;
  const MAX_ELEMENTS = 32000; // over all kept threads
  // Frames reload when moved and media would keep playing out of sight.
  const LIVE_CONTENT = "iframe, video, audio, [data-rich-card], .thread-skel";
  const parked = new Map(); // key -> { rows, elements, state }, oldest first
  let elements = 0;

  function drop(match = () => true) {
    for (const [key, kept] of parked) {
      if (!match(key)) continue;
      parked.delete(key);
      elements -= kept.elements;
    }
  }

  // Takes the rows out of a thread that is about to show something else.
  function park(el) {
    const key = el._threadKey;
    el._threadKey = "";
    if (!key) return;
    drop((k) => k === key);
    const blocks = el._blocks;
    if (!blocks?.length || el.children.length !== blocks.length || el.lastElementChild !== el._last) return;
    if (el.querySelector(LIVE_CONTENT)) return;
    const size = el.getElementsByTagName("*").length;
    if (size > MAX_THREAD_ELEMENTS) return;
    // A reopened session starts folded, with no message tapped open.
    el.querySelectorAll("details[data-i][open]").forEach((d) => { d.open = false; });
    el.querySelectorAll(".show-time, .acts-show, .flash").forEach((n) => n.classList.remove("show-time", "acts-show", "flash"));
    const rows = document.createDocumentFragment();
    rows.append(...el.childNodes);
    parked.set(key, { rows, elements: size, state: {
      _blocks: blocks, _last: el._last, _renderedMsgs: el._renderedMsgs, _blockMessages: el._blockMessages,
    } });
    elements += size;
    while (parked.size > MAX_THREADS || elements > MAX_ELEMENTS) {
      const oldest = parked.keys().next().value;
      drop((k) => k === oldest);
    }
  }

  // Puts a session's rows back; the caller draws over them right away.
  function unpark(el, key) {
    const kept = parked.get(key);
    if (!kept) return false;
    drop((k) => k === key);
    el.replaceChildren(kept.rows);
    Object.assign(el, kept.state);
    return true;
  }
});
