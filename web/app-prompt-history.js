duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get promptHistory() { return promptHistory; },
  };

  // Server-backed recall for the main chat composer. The hub keeps the newest
  // hundred prompts so every browser and device shares one history; this copy
  // is a working mirror that stays usable while the network is unavailable.
  const PATH = "/api/super/prompt-history";
  const MAX_ENTRIES = 100;

  let items = [];
  // Loading is explicit (driven by boot() after authentication): a request
  // fired before login would 401 and race the login form back onto the
  // screen. Responses carry the full list, so a late GET or an out-of-order
  // POST must never overwrite a fresher snapshot either.
  let loadPromise = Promise.resolve();
  let requestGeneration = 0;

  function load() {
    const generation = ++requestGeneration;
    loadPromise = (async () => {
      try {
        // hub:false keeps free text containing a !hubKey on this hub.
        const data = await (0, shared.api)(PATH, { hub: false });
        if (generation === requestGeneration && Array.isArray(data.items)) {
          items = data.items.slice(0, MAX_ENTRIES);
        }
      } catch (err) {
        console.warn("loading prompt history:", err);
      }
    })();
    return loadPromise;
  }

  function clear() {
    requestGeneration++;
    items = [];
    loadPromise = Promise.resolve();
  }

  // Record a prompt the human just sent. Edge whitespace matches the hub's
  // normalization. The hub owns consecutive-dedup and cross-device ordering,
  // so every sent prompt is posted; the optimistic mirror only re-renders when
  // the visible head actually changes.
  async function record(text) {
    const value = String(text ?? "").trim();
    if (!value) return;
    if (items[0] !== value) items = [value, ...items].slice(0, MAX_ENTRIES);
    const generation = ++requestGeneration;
    try {
      const data = await (0, shared.api)(PATH, { body: { text: value }, hub: false });
      if (generation === requestGeneration && Array.isArray(data.items)) {
        items = data.items.slice(0, MAX_ENTRIES);
      }
    } catch (err) {
      // Keep the optimistic copy: recall still works until the next load.
      console.warn("saving prompt history:", err);
    }
  }

  // Arrow-key navigation over a history list, readline style. The list is
  // newest-first: Up starts at the newest entry and walks toward older ones,
  // Down walks back and restores the draft once past the newest entry.
  // Multi-line editing, IME composition, modifier chords and menus keep the
  // textarea's native behavior.
  function createRecall(input, getItems) {
    let index = null;
    let savedDraft = "";
    // publish() dispatches a synthetic input for the draft/grow machinery;
    // real keystrokes end the navigation session instead.
    let publishing = false;

    const caretOnFirstLine = () =>
      input.selectionStart == null ||
      !input.value.slice(0, input.selectionStart).includes("\n");
    const caretOnLastLine = () =>
      input.selectionStart == null ||
      !input.value.slice(input.selectionStart).includes("\n");

    const publish = (value) => {
      input.value = value;
      input.setSelectionRange?.(value.length, value.length);
      shared.grow?.(input);
      // Flagged so slash completion treats it as a programmatic write, not a
      // freshly typed "/" command (otherwise recalling "/ship" opens the menu
      // and traps the arrow keys).
      const event = new Event("input", { bubbles: true });
      event.promptHistoryRecall = true;
      publishing = true;
      try {
        input.dispatchEvent?.(event);
      } finally {
        publishing = false;
      }
    };

    function reset() {
      index = null;
    }

    input.addEventListener("input", () => {
      if (!publishing) reset();
    });

    function onKeyDown(event) {
      if (event.key !== "ArrowUp" && event.key !== "ArrowDown") return;
      if ((0, shared.composing)(event) || event.altKey || event.ctrlKey ||
          event.metaKey || event.shiftKey || event.defaultPrevented) {
        return;
      }
      const list = getItems();
      if (event.key === "ArrowUp") {
        if (!list.length || !caretOnFirstLine()) return;
        event.preventDefault();
        // The human may have edited or cleared the recalled entry since the
        // last navigation: that text is no longer list[index], so treat this
        // press as a fresh navigation from the newest entry.
        if (index !== null && input.value !== list[index]) {
          savedDraft = input.value;
          index = 0;
        } else if (index === null) {
          savedDraft = input.value;
          index = 0;
        } else {
          index = Math.min(list.length - 1, index + 1);
        }
        publish(list[index]);
        return;
      }
      // Down outside a navigation session, or away from the last line of a
      // multi-line entry, is native cursor movement.
      if (index === null || !caretOnLastLine()) return;
      // The recalled entry was edited (a draft switch, a programmatic write,
      // anything that did not go through publish): never overwrite it.
      if (input.value !== list[index]) {
        reset();
        return;
      }
      event.preventDefault();
      index--;
      if (index < 0) {
        index = null;
        publish(savedDraft);
      } else {
        publish(list[index]);
      }
    }

    input.addEventListener("keydown", onKeyDown);
    input.addEventListener("blur", reset);
    input.form?.addEventListener("submit", reset);
    return { onKeyDown, reset, get index() { return index; } };
  }

  const promptHistory = {
    maxEntries: MAX_ENTRIES,
    get items() { return items; },
    ready: () => loadPromise,
    load,
    clear,
    record,
    createRecall,
  };

  const superInput = shared.$("#super-input");
  if (superInput) promptHistory.recall = createRecall(superInput, () => items);
});
