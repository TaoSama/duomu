duomuApp.register(function* (shared) {
  "use strict";
  let open = false, sig = "", wrap, bar, list, bound = false;

  function ensure() {
    if (!wrap) {
      wrap = (0, shared.$)("#notify-stash-wrap");
      bar = (0, shared.$)("#notify-stash-bar");
      list = (0, shared.$)("#notify-stash-list");
    }
    if (wrap && !bound) {
      bound = true;
      wrap.addEventListener("click", (event) => {
        if (!event.target.closest("[data-toggle-notify-stash]")) return;
        event.preventDefault();
        open = !open;
        render();
        (0, shared.updateSuperJump)();
      });
    }
    return wrap;
  }

  function items() {
    return Array.isArray(shared.sup.stashed) ? shared.sup.stashed.filter((x) => x && x.id && x.text) : [];
  }
  function entryIDs() {
    return new Set(items().map((x) => x.entry).filter(Boolean));
  }
  function row(x) {
    return `<div class="pending-jump notify-stash-row" title="${(0, shared.esc)(x.text)}">
      <span class="pending-dot"></span><span class="pending-sum">${(0, shared.esc)(x.text)}</span><span class="pending-time">${(0, shared.esc)((0, shared.hhmm)(x.at))}</span>
    </div>`;
  }
  function attachedContext(entry, attached) {
    if (!entry?.id || entry.role !== "user" || !Array.isArray(attached) || !attached.length) return "";
    const label = globalThis.DuomuI18n?.t("chat.notifyStashAttached", { n: attached.length }) ?? `随这条消息带入 · ${attached.length} 条后台通知`;
    return `<details class="rich-details notify-stash-context" open><summary>${(0, shared.ico)("chevron-right")}${(0, shared.esc)(label)}</summary><div class="rich-details-body">${attached.map(row).join("")}</div></details>`;
  }
  function render() {
    if (!ensure()) return;
    const current = items();
    if (!current.length) open = false;
    wrap.hidden = !current.length;
    wrap.classList.toggle("open", open);
    if (!current.length) {
      list.hidden = true;
      list.innerHTML = "";
      bar.innerHTML = "";
      sig = "";
      return;
    }
    const lang = globalThis.DuomuI18n?.getLang?.() || "zh";
    const nextSig = JSON.stringify([lang, open, current.map((x) => [x.id, x.entry, x.text, x.at])]);
    if (nextSig === sig) return;
    sig = nextSig;
    const label = globalThis.DuomuI18n?.t("chat.notifyStash") ?? "后台通知";
    const hint = globalThis.DuomuI18n?.t("chat.notifyStashHint") ?? "下次发消息时一起带入";
    const count = current.length > 1 ? ` (${current.length})` : "";
    const title = current.map((x) => x.text).join("\n");
    bar.innerHTML = `<button type="button" class="pending-main" data-toggle-notify-stash aria-expanded="${open}" title="${(0, shared.esc)(title)}">
      <span class="pending-dot"></span><span class="pending-label">${(0, shared.esc)(label + count)}</span><span class="pending-sep">·</span><span class="pending-sum">${(0, shared.esc)(hint)}</span>
      <svg class="pending-chev" viewBox="0 0 24 24" aria-hidden="true"><path d="M7 14l5-5 5 5"/></svg>
    </button>`;
    list.innerHTML = current.map((x) => `<div class="pending-item">${row(x)}</div>`).join("");
    list.hidden = !open;
  }
  document.addEventListener("click", (event) => {
    if (open && wrap && !event.composedPath().includes(wrap)) {
      open = false;
      render();
      (0, shared.updateSuperJump)();
    }
  });
  document.addEventListener("keydown", (event) => {
    if (event.key === "Escape" && open && !document.querySelector("dialog[open]")) {
      open = false;
      render();
      (0, shared.updateSuperJump)();
    }
  });
  yield {
    get renderNotifyStash() { return render; },
    get notifyStashEntryIDs() { return entryIDs; },
    get notifyStashContextHTML() { return attachedContext; },
  };
});
