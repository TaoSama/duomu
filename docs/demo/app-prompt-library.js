collieApp.register(function* (shared) {
  "use strict";
  yield {
    get openPromptLibrary() { return open; },
    get clearPromptLibrary() { return clear; },
  };

  (0, shared.$)("#super-composer .cbox")?.insertAdjacentHTML("beforebegin", `<div class="prompt-draft-notice" id="prompt-draft-notice" role="status" hidden></div>`);
  (0, shared.$)("#v-collie")?.insertAdjacentHTML("beforeend", `<dialog class="sheet prompt-library" id="prompt-library" aria-labelledby="prompt-library-title">
    <div class="sheet-handle" aria-hidden="true"></div>
    <header class="sheet-head"><h3 id="prompt-library-title" data-i18n="prompt.title">常用提示词</h3><button type="button" class="icon-btn" data-action="close" data-i18n-aria="common.close" data-i18n-title="common.close" aria-label="关闭" title="关闭">${globalThis.collieIcons?.svg("x") || "×"}</button></header>
    <div class="prompt-tools" id="prompt-library-tools"></div>
    <div class="sheet-body" id="prompt-library-body"></div>
    <p class="prompt-note" id="prompt-library-note" hidden></p>
    <p class="prompt-library-error" id="prompt-library-error" role="alert" hidden></p>
    <footer class="sheet-foot" id="prompt-library-foot" hidden></footer>
  </dialog>`);
  const dlg = (0, shared.$)("#prompt-library");
  const tools = (0, shared.$)("#prompt-library-tools");
  const body = (0, shared.$)("#prompt-library-body");
  const note = (0, shared.$)("#prompt-library-note");
  const foot = (0, shared.$)("#prompt-library-foot");
  const errorEl = (0, shared.$)("#prompt-library-error");
  const notice = (0, shared.$)("#prompt-draft-notice");
  const store = colliePromptLibrary.createStore((path, opts) => (0, shared.api)(path, opts));
  const tx = (key, vars) => globalThis.CollieI18n?.t(key, vars) ?? key;
  const esc = (value) => (0, shared.esc)(String(value ?? ""));
  const icon = (name) => globalThis.collieIcons?.svg(name) || "";
  let context = null, view = "list", tab = "templates", query = "", current = null;
  let values = new Map(), lastSaved = "", templateState = "loading", loadEpoch = 0;

  const hasDraft = () => !!context?.input.value;
  const draftLabel = () => tx(hasDraft() ? "prompt.appendDraft" : "prompt.fillDraft");
  function setError(message) {
    errorEl.textContent = message || "";
    errorEl.hidden = !message;
  }
  function working(button, on) {
    if (!button) return;
    button.disabled = on;
    (0, shared.busy)(button, on);
  }

  async function load() {
    const epoch = ++loadEpoch;
    try {
      await store.load();
      if (epoch !== loadEpoch) return;
      templateState = "ready";
      setError("");
    } catch (err) {
      if (epoch !== loadEpoch) return;
      templateState = "error";
      setError(err.message);
    }
    if (context && view === "list") render();
  }
  function clear() {
    store.clear();
    loadEpoch++; templateState = "loading";
    context = null; current = null; values = new Map(); query = ""; lastSaved = "";
    body.replaceChildren(); tools.replaceChildren(); foot.replaceChildren();
    note.hidden = true; notice.hidden = true;
    setError("");
    if (dlg.open) dlg.close();
  }
  async function open(ctx) {
    context = ctx;
    view = "list"; tab = "templates"; query = ""; current = null; lastSaved = "";
    templateState = "loading";
    notice.hidden = true;
    setError("");
    render();
    if (!dlg.open) {
      dlg.showModal();
      (0, shared.trackOverlay)(dlg, null, () => dlg.close());
    }
    await load();
  }
  function showList(nextTab = tab) {
    view = "list"; tab = nextTab; query = ""; current = null;
    setError("");
    const retry = tab === "templates" && templateState === "error";
    if (retry) templateState = "loading";
    render();
    if (tab === "recent") void shared.promptHistory?.load?.().then(() => {
      if (context && view === "list" && tab === "recent") render();
    });
    else if (retry) void load();
  }
  function showEditor(item) {
    view = "editor"; current = { id: "", title: "", text: "", ...item };
    setError("");
    render();
    if (!shared.touchMQ.matches) setTimeout(() => (0, shared.$)("#prompt-text")?.focus(), 0);
  }
  function showUse(item) {
    current = { ...item };
    values = new Map(colliePromptLibrary.fields(current.text).map((name) => [name, ""]));
    view = values.size ? "fill" : "preview";
    setError("");
    render();
  }

  function render() {
    const heading = view === "editor" ? tx(current.id ? "prompt.editTemplate" : "prompt.newTemplate")
      : view === "fill" ? tx("prompt.fillTitle", { title: colliePromptLibrary.title(current) })
      : view === "preview" ? tx("prompt.previewTitle", { title: colliePromptLibrary.title(current) })
      : view === "raw" ? tx("prompt.rawTitle", { title: colliePromptLibrary.title(current) })
      : tx("prompt.title");
    (0, shared.$)("#prompt-library-title").textContent = heading;
    tools.hidden = view !== "list";
    note.hidden = view !== "list";
    foot.hidden = view === "list";
    if (view === "list") { renderTools(); renderRows(); foot.innerHTML = ""; }
    else if (view === "editor") renderEditor();
    else renderUse();
  }

  function renderTools() {
    const count = tab === "templates" ? store.items.length : (shared.promptHistory?.items.length || 0);
    const active = typeof document !== "undefined" ? document.activeElement : null;
    const focusedTab = active && tools.contains?.(active) && active.dataset?.action === "tab" ? active.dataset.tab : "";
    const focusedSearch = active && tools.contains?.(active) && active.matches?.("[data-prompt-search]");
    const sel = focusedSearch ? [active.selectionStart, active.selectionEnd] : null;
    tools.innerHTML = `<div class="seg prompt-tabs" role="group" aria-label="${esc(tx("prompt.title"))}">
      <button type="button" class="${tab === "templates" ? "on" : ""}" data-action="tab" data-tab="templates">${esc(tx("prompt.templates"))}</button>
      <button type="button" class="${tab === "recent" ? "on" : ""}" data-action="tab" data-tab="recent">${esc(tx("prompt.recent"))}</button></div>
      ${count < 5 ? "" : `<div class="prompt-search">${icon("search")}<input type="search" data-prompt-search value="${esc(query)}" aria-label="${esc(tx("prompt.search"))}" placeholder="${esc(tx(tab === "templates" ? "prompt.searchTemplates" : "prompt.searchRecent"))}" autocomplete="off"></div>`}`;
    if (focusedSearch) {
      const inp = tools.querySelector?.("[data-prompt-search]");
      inp?.focus?.({ preventScroll: true });
      if (sel) inp?.setSelectionRange?.(...sel);
    } else if (focusedTab) {
      tools.querySelector?.(`[data-action="tab"][data-tab="${CSS.escape(focusedTab)}"]`)?.focus?.({ preventScroll: true });
    }
  }

  function renderRows() {
    const needle = query.trim().toLowerCase();
    const rowKey = `${tab}|${needle}`;
    const prevScroll = body._promptRowKey === rowKey ? body.scrollTop : 0;
    body._promptRowKey = rowKey;
    if (tab === "recent") {
      const rows = (shared.promptHistory?.items || [])
        .filter((text) => !needle || text.toLowerCase().includes(needle));
      body.innerHTML = rows.map((text) => `<div class="prompt-row">
        <button type="button" class="prompt-use" data-action="recent-use" data-text="${esc(text)}"><span class="prompt-preview">${esc(text)}</span></button>
        <button type="button" class="icon-btn prompt-edit" data-action="bookmark" data-text="${esc(text)}" aria-label="${esc(tx("prompt.bookmark"))}" title="${esc(tx("prompt.bookmark"))}">${icon("bookmark-plus")}</button></div>`).join("")
        || `<p class="prompt-empty">${esc(tx(needle ? "prompt.noMatch" : "prompt.emptyRecent"))}</p>`;
      if (prevScroll) body.scrollTop = prevScroll;
      note.textContent = tx("prompt.recentHint");
      return;
    }
    note.textContent = tx(hasDraft() ? "prompt.hasDraft" : "prompt.noDraft");
    if (templateState !== "ready") {
      body.innerHTML = templateState === "loading" ? `<p class="prompt-empty">${esc(tx("common.loading"))}</p>` : "";
      return;
    }
    const rows = store.items.filter((item) => !needle || (item.title + "\n" + item.text).toLowerCase().includes(needle));
    body.innerHTML = `<button type="button" class="prompt-new-template" data-action="new">${icon("bookmark-plus")}<span>${esc(tx(hasDraft() ? "prompt.saveCurrent" : "prompt.newTemplate"))}</span></button>`
      + (rows.map((item) => `<div class="prompt-row">
        <button type="button" class="prompt-use" data-action="use" data-id="${esc(item.id)}"><span class="prompt-row-title">${esc(colliePromptLibrary.title(item))}${item.id === lastSaved ? `<span class="prompt-new-badge">${esc(tx("prompt.newBadge"))}</span>` : ""}</span><span class="prompt-preview">${colliePromptLibrary.highlight(item.text, esc)}</span></button>
        <button type="button" class="icon-btn prompt-edit" data-action="edit" data-id="${esc(item.id)}" aria-label="${esc(tx("prompt.edit"))}" title="${esc(tx("prompt.edit"))}">${icon("ellipsis")}</button></div>`).join("")
        || `<p class="prompt-empty">${esc(tx(needle ? "prompt.noMatch" : "prompt.emptyTemplates"))}</p>`);
    if (prevScroll) body.scrollTop = prevScroll;
  }

  function renderEditor() {
    body.innerHTML = `<div class="field"><label for="prompt-name">${esc(tx("prompt.nameOptional"))}</label><input id="prompt-name" data-editor="title" type="text" value="${esc(current.title)}" placeholder="${esc(tx("prompt.namePlaceholder"))}" autocomplete="off"></div>
      <div class="field"><div class="prompt-editor-tools"><label for="prompt-text">${esc(tx("prompt.body"))}</label><button type="button" class="prompt-link" data-action="insert-field">${esc(tx("prompt.insertField"))}</button></div>
      <textarea id="prompt-text" data-editor="text" rows="7" placeholder="${esc(tx("prompt.bodyPlaceholder"))}">${esc(current.text)}</textarea>
      <p class="prompt-hint">${esc(tx("prompt.editorHint"))}</p></div>`;
    foot.innerHTML = `${current.id ? `<button type="button" class="btn danger" data-action="delete">${esc(tx("prompt.delete"))}</button>` : ""}
      <button type="button" class="btn ghost" data-action="cancel">${esc(tx("common.cancel"))}</button><button type="button" class="btn primary" data-action="save">${esc(tx("common.save"))}</button>`;
  }

  function renderUse() {
    const text = current.text;
    if (view === "fill") {
      body.innerHTML = `<div class="prompt-fill-fields">${[...values.keys()].map((name, index) => `<div><label for="prompt-field-${index}">${esc(name)}</label><input id="prompt-field-${index}" data-fill-field="${esc(name)}" type="text" value="${esc(values.get(name))}" autocomplete="off"></div>`).join("")}</div>
        <p class="prompt-preview-cap">${esc(tx("prompt.preview"))}</p><div class="prompt-preview-box" id="prompt-live-preview"></div><p class="prompt-hint" id="prompt-fill-hint"></p>`;
      foot.innerHTML = `<button type="button" class="btn ghost" data-action="raw">${esc(tx("prompt.useRaw"))}</button><button type="button" class="btn primary" data-action="insert"></button>`;
      renderFillPreview();
      return;
    }
    const raw = view === "raw";
    body.innerHTML = `<p class="prompt-preview-cap">${esc(tx(raw ? "prompt.rawPreview" : "prompt.preview"))}</p><div class="prompt-preview-box">${esc(text)}</div><p class="prompt-hint">${esc(tx(raw ? "prompt.rawHint" : "prompt.noFields"))}</p>`;
    foot.innerHTML = raw
      ? `<button type="button" class="btn ghost" data-action="back-fill">${esc(tx("prompt.backFill"))}</button><button type="button" class="btn primary" data-action="insert">${esc(tx(hasDraft() ? "prompt.insertRawAppend" : "prompt.insertRaw"))}</button>`
      : `<button type="button" class="btn ghost" data-action="cancel">${esc(tx("common.cancel"))}</button><button type="button" class="btn primary" data-action="insert">${esc(draftLabel())}</button>`;
  }

  function renderFillPreview() {
    const missing = [...values.keys()].filter((name) => !values.get(name));
    (0, shared.$)("#prompt-live-preview").innerHTML = colliePromptLibrary.highlight(current.text, esc, values);
    (0, shared.$)("#prompt-fill-hint").textContent = missing.length ? tx("prompt.missing", { n: missing.length }) : tx("prompt.insertHint");
    const confirm = (0, shared.$)('[data-action="insert"]', foot);
    confirm.textContent = draftLabel();
    confirm.disabled = missing.length > 0;
  }

  function isCurrent(ctx, source, sourceView) {
    return context === ctx && current === source && view === sourceView && dlg.open;
  }
  function isListCurrent(ctx) {
    return context === ctx && view === "list" && dlg.open;
  }
  async function mutationFailed(err, ctx, source, sourceView) {
    const missing = err.status === 404;
    if (err.status !== 409 && !missing) {
      if (isCurrent(ctx, source, sourceView) || isListCurrent(ctx)) setError(err.message);
      return;
    }
    await load();
    if (templateState !== "ready") return;
    if (missing && isCurrent(ctx, source, sourceView)) {
      source.id = "";
      render();
    }
    if (isCurrent(ctx, source, sourceView) || isListCurrent(ctx)) setError(tx("prompt.conflict"));
  }
  function finishMutation(ctx, source, sourceView) {
    loadEpoch++; templateState = "ready";
    if (isCurrent(ctx, source, sourceView)) {
      showList("templates");
      (0, shared.$)("#prompt-library [data-action='close']")?.focus();
    } else if (isListCurrent(ctx)) render();
  }
  async function save(button) {
    const title = current.title.trim(), text = current.text.trim();
    if (!text) { setError(tx("prompt.required")); return; }
    if ([...title].length > colliePromptLibrary.MAX_TITLE_RUNES || [...text].length > colliePromptLibrary.MAX_TEXT_RUNES) { setError(tx("prompt.tooLong")); return; }
    if (!current.id && store.items.length >= colliePromptLibrary.MAX_ITEMS) { setError(tx("prompt.cap")); return; }
    const ctx = context, source = current, sourceView = view, id = current.id;
    const before = new Set(store.items.map((item) => item.id));
    const controls = (0, shared.$$)("#prompt-name, #prompt-text, [data-action='insert-field']", dlg);
    for (const control of controls) control.disabled = true;
    working(button, true);
    try {
      const next = await store.mutate({ action: "save", id: id || undefined, title, text });
      lastSaved = id ? "" : next.find((item) => !before.has(item.id))?.id || "";
      const message = tx(id ? "prompt.updated" : "prompt.saved");
      finishMutation(ctx, source, sourceView);
      (0, shared.toast)(message);
    } catch (err) { await mutationFailed(err, ctx, source, sourceView); }
    finally {
      for (const control of controls) control.disabled = false;
      working(button, false);
    }
  }
  async function remove(button) {
    const ctx = context, source = current, sourceView = view, id = current.id;
    const approved = await (0, shared.ask)({ title: tx("prompt.deleteTitle"), text: tx("prompt.deleteText"), ok: tx("prompt.delete"), warn: true });
    if (!approved || !isCurrent(ctx, source, sourceView)) return;
    working(button, true);
    try {
      await store.mutate({ action: "delete", id });
      finishMutation(ctx, source, sourceView);
      (0, shared.toast)(tx("prompt.deleted"));
    } catch (err) { await mutationFailed(err, ctx, source, sourceView); }
    finally { working(button, false); }
  }

  async function insert(button) {
    const ctx = context, owner = ctx.owner, source = current, sourceView = view;
    const text = view === "fill" ? colliePromptLibrary.fill(current.text, values) : current.text;
    working(button, true);
    try {
      await owner.loading;
      await owner.writing;
      if (!isCurrent(ctx, source, sourceView)) return;
      const activeOwner = ctx.form._optDraft?.() || ctx.form._selectDraft();
      if (activeOwner !== owner || owner.revoked) throw new Error(tx("prompt.ownerChanged"));
      const before = ctx.input.value, appended = before !== "";
      ctx.input.value = colliePromptLibrary.append(before, text);
      const event = new Event("input", { bubbles: true });
      event.promptHistoryRecall = true;
      event.promptLibraryInsert = true;
      ctx.input.dispatchEvent(event);
      dlg.close();
      ctx.input.focus({ preventScroll: true });
      ctx.input.setSelectionRange(ctx.input.value.length, ctx.input.value.length);
      notice.innerHTML = `${icon("check")}<span>${esc(tx(appended ? "prompt.appended" : "prompt.inserted"))}</span>`;
      notice.hidden = false;
    } catch (err) { setError(err.message); }
    finally { working(button, false); }
  }

  dlg.addEventListener("input", (event) => {
    const target = event.target;
    if (target.matches("[data-prompt-search]")) { query = target.value; renderRows(); return; }
    if (target.dataset.editor) { current[target.dataset.editor] = target.value; setError(""); return; }
    if (target.dataset.fillField !== undefined) {
      values.set(target.dataset.fillField, target.value.trim());
      setError("");
      renderFillPreview();
    }
  });
  dlg.addEventListener("click", async (event) => {
    const button = event.target.closest("[data-action]");
    if (!button) return;
    const action = button.dataset.action;
    if (action === "close") { if (view === "list") dlg.close(); else showList(); }
    else if (action === "tab") showList(button.dataset.tab);
    else if (action === "new") showEditor({ text: context.input.value.trim() });
    else if (action === "edit") showEditor(store.items.find((item) => item.id === button.dataset.id));
    else if (action === "use") showUse(store.items.find((item) => item.id === button.dataset.id));
    else if (action === "recent-use") showUse({ text: button.dataset.text });
    else if (action === "bookmark") showEditor({ text: button.dataset.text });
    else if (action === "cancel") showList();
    else if (action === "raw") { view = "raw"; render(); }
    else if (action === "back-fill") { view = "fill"; render(); }
    else if (action === "insert-field") {
      const input = (0, shared.$)("#prompt-text"), start = input.selectionStart, end = input.selectionEnd;
      const existing = new Set(colliePromptLibrary.fields(input.value));
      const selected = input.value.slice(start, end).trim();
      const label = colliePromptLibrary.uniqueFieldName(selected || tx("prompt.fieldDefault"), existing);
      if (label === null) { setError(tx("prompt.invalidField")); return; }
      input.setRangeText("{{?" + label + "}}", start, end, "end");
      current.text = input.value;
      setError("");
      input.focus();
    }
    else if (action === "save") await save(button);
    else if (action === "delete") await remove(button);
    else if (action === "insert") await insert(button);
  });
  dlg.addEventListener("click", (event) => { if (event.target === dlg) dlg.close(); });
  dlg.addEventListener("close", () => {
    if (dlg.open) return;
    (0, shared.untrackOverlay)(dlg);
    context = null;
  });
  const superInput = (0, shared.$)("#super-input");
  superInput?.addEventListener("input", (event) => { if (!event.promptLibraryInsert) notice.hidden = true; });
  (0, shared.$)("#super-composer")?.addEventListener("submit", () => { notice.hidden = true; });
  globalThis.CollieI18n?.onChange?.(() => { if (context) render(); });
});
