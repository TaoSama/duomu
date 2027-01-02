duomuApp.register(function* (shared) {
  "use strict";
  // Queue composer bindings registered during startup before this module resumes,
  // while attaching the keydown listener immediately so it runs ahead of isSendKey.
  const earlyColonBindings = [];
  let attachColonImpl = null;
  function bindPromptColon(form, input, selectDraft) {
    if (!form || !input) return;
    const slot = { form, input, selectDraft, onKeydown: null };
    input.addEventListener("keydown", (e) => { slot.onKeydown?.(e); });
    if (attachColonImpl) attachColonImpl(slot);
    else earlyColonBindings.push(slot);
  }
  yield {
    get openPromptLibrary() { return open; },
    get openBuiltinPromptFill() { return openFill; },
    get clearPromptLibrary() { return clear; },
    get preloadPromptLibrary() { return preload; },
    get bindPromptColon() { return bindPromptColon; },
  };

  (0, shared.$)("#super-composer .cbox")?.insertAdjacentHTML("beforebegin", `<div class="prompt-draft-notice" id="prompt-draft-notice" data-inline-notice role="status" hidden></div>`);
  const modalHost = (typeof document !== "undefined" && document.body) ? document.body : (0, shared.$)("#v-duomu");
  modalHost?.insertAdjacentHTML("beforeend", `<dialog class="sheet prompt-library" id="prompt-library" aria-labelledby="prompt-library-title">
    <div class="sheet-handle" aria-hidden="true"></div>
    <header class="sheet-head"><h3 id="prompt-library-title" data-i18n="prompt.title">常用提示词</h3><button type="button" class="icon-btn" data-action="close" data-i18n-aria="common.close" data-i18n-title="common.close" aria-label="关闭" title="关闭">${globalThis.duomuIcons?.svg("x") || "×"}</button></header>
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
  const store = duomuPromptLibrary.createStore((path, opts) => (0, shared.api)(path, opts));
  const tx = (key, vars) => globalThis.DuomuI18n?.t(key, vars) ?? key;
  const esc = (value) => (0, shared.esc)(String(value ?? ""));
  const icon = (name) => globalThis.duomuIcons?.svg(name) || "";
  let context = null, view = "list", tab = "templates", query = "", current = null;
  let values = new Map(), lastSaved = "", templateState = "loading", loadEpoch = 0, preloadPromise = null, lastLoadFailAt = 0;
  const shouldPreload = () => templateState === "loading" || (templateState === "error" && Date.now() - lastLoadFailAt > 5000);
  const colonControllers = new Set();

  const hasDraft = () => !!context?.input.value;
  const draftLabel = () => tx(context?.replaceAll ? "prompt.fillDraft" : hasDraft() ? "prompt.appendDraft" : "prompt.fillDraft");
  function setError(message) {
    errorEl.textContent = message || "";
    errorEl.hidden = !message;
  }
  function working(button, on) {
    if (!button) return;
    button.disabled = on;
    (0, shared.busy)(button, on);
  }
  function attachNoticeTo(form) {
    if (!notice || !form?.querySelector) return;
    const cbox = form.querySelector(".cbox");
    if (cbox && notice.nextElementSibling !== cbox) {
      cbox.insertAdjacentElement("beforebegin", notice);
    }
  }
  function syncGuideForInput(input, force = false) {
    for (const ctrl of colonControllers) {
      if (ctrl.input === input) ctrl.syncGuide(force);
    }
  }

  async function load() {
    const epoch = ++loadEpoch;
    try {
      await store.load();
      if (epoch !== loadEpoch) return;
      templateState = "ready";
      lastLoadFailAt = 0;
      setError("");
      for (const ctrl of colonControllers) ctrl.onLoaded();
    } catch (err) {
      if (epoch !== loadEpoch) return;
      templateState = "error";
      lastLoadFailAt = Date.now();
      setError(err.message);
    }
    if (context && view === "list") render();
  }
  function preload() {
    if (templateState === "ready") return Promise.resolve(store.items);
    if (preloadPromise) return preloadPromise;
    preloadPromise = load().finally(() => { preloadPromise = null; });
    return preloadPromise;
  }
  function clear() {
    store.clear();
    loadEpoch++; templateState = "loading"; preloadPromise = null; lastLoadFailAt = 0;
    context = null; current = null; values = new Map(); query = ""; lastSaved = "";
    body.replaceChildren(); tools.replaceChildren(); foot.replaceChildren();
    note.hidden = true; notice.hidden = true;
    setError("");
    for (const ctrl of colonControllers) ctrl.reset();
    if (dlg.open) dlg.close();
  }
  function resolveContext(ctx) {
    if (ctx?.form && ctx?.input) return ctx;
    const form = ctx?.form || (0, shared.$)("#super-composer");
    const input = ctx?.input || (form ? (0, shared.$)("textarea", form) : null) || (0, shared.$)("#super-input");
    if (!form || !input) return null;
    const owner = ctx?.owner !== undefined ? ctx.owner : (form._optDraft?.() || form._selectDraft?.() || null);
    return { ...(ctx || {}), form, input, owner };
  }
  async function open(ctx) {
    const resolved = resolveContext(ctx);
    if (!resolved) return;
    context = resolved;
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
  function openFill(ctx, text, builtin = null) {
    const names = duomuPromptLibrary.fields(text);
    if (!names.length) return;
    const fieldSpecs = new Map((builtin?.fields || []).map((f) => [f.name, f]));
    context = { ...ctx, replaceAll: !builtin, builtin: builtin ? { ...builtin, fieldSpecs } : null };
    current = { id: "", title: builtin?.title || tx("prompt.title"), text };
    values = new Map(names.map((name) => {
      const spec = fieldSpecs.get(name);
      const defVal = spec?.default || (spec?.type === "select" && spec.options?.length ? spec.options[0] : "");
      return [name, defVal];
    }));
    view = "fill";
    notice.hidden = true;
    setError("");
    render();
    if (!dlg.open) {
      dlg.showModal();
      (0, shared.trackOverlay)(dlg, null, () => dlg.close());
    }
    if (!shared.touchMQ.matches) setTimeout(() => (0, shared.$)("#prompt-field-0", dlg)?.focus(), 0);
    return dlg;
  }
  function showList(nextTab = tab) {
    view = "list"; tab = nextTab; query = ""; current = null;
    shared.resetSheetEdits?.(dlg);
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
    values = new Map(duomuPromptLibrary.fields(current.text).map((name) => [name, ""]));
    view = values.size ? "fill" : "preview";
    setError("");
    render();
  }

  function render() {
    const heading = view === "editor" ? tx(current.id ? "prompt.editTemplate" : "prompt.newTemplate")
      : view === "fill" ? tx("prompt.fillTitle", { title: duomuPromptLibrary.title(current) })
      : view === "preview" ? tx("prompt.previewTitle", { title: duomuPromptLibrary.title(current) })
      : view === "raw" ? tx("prompt.rawTitle", { title: duomuPromptLibrary.title(current) })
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
    const restore = globalThis.duomuViewState?.captureViewState(tools, {
      focusAttrs: ["data-prompt-search", ["data-action", "data-tab"]],
      preserveSelection: true,
    });
    tools.innerHTML = `<div class="seg prompt-tabs" role="group" aria-label="${esc(tx("prompt.title"))}">
      <button type="button" class="${tab === "templates" ? "on" : ""}" data-action="tab" data-tab="templates">${esc(tx("prompt.templates"))}</button>
      <button type="button" class="${tab === "recent" ? "on" : ""}" data-action="tab" data-tab="recent">${esc(tx("prompt.recent"))}</button></div>
      ${shared.promptButtonsOn?.() ? `<a class="btn small ghost prompt-pb-link" href="#/auto/hooks/ext/prompt-buttons" data-action="open-pb-settings">${icon("sliders-horizontal")}<span>${esc(tx("pb.manageLink") !== "pb.manageLink" ? tx("pb.manageLink") : (globalThis.DuomuI18n?.isEn?.() ? "Shortcuts" : "快捷按钮"))}</span></a>` : ""}
      ${count < 5 ? "" : `<div class="prompt-search input-group">${icon("search")}<input class="native-search-clear" type="search" data-prompt-search value="${esc(query)}" aria-label="${esc(tx("prompt.search"))}" placeholder="${esc(tx(tab === "templates" ? "prompt.searchTemplates" : "prompt.searchRecent"))}" autocomplete="off"></div>`}`;
    restore?.();
  }

  function renderRows() {
    const needle = query.trim().toLowerCase();
    if (tab === "recent") {
      const rows = (shared.promptHistory?.items || [])
        .filter((text) => !needle || text.toLowerCase().includes(needle));
      body.innerHTML = rows.map((text) => `<div class="prompt-row">
        <button type="button" class="prompt-use" data-action="recent-use" data-text="${esc(text)}"><span class="prompt-preview">${esc(text)}</span></button>
        <button type="button" class="icon-btn prompt-edit" data-action="bookmark" data-text="${esc(text)}" aria-label="${esc(tx("prompt.bookmark"))}" title="${esc(tx("prompt.bookmark"))}">${icon("bookmark-plus")}</button></div>`).join("")
        || `<p class="prompt-empty">${esc(tx(needle ? "prompt.noMatch" : "prompt.emptyRecent"))}</p>`;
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
        <button type="button" class="prompt-use" data-action="use" data-id="${esc(item.id)}"><span class="prompt-row-title">${esc(duomuPromptLibrary.title(item))}${item.id === lastSaved ? `<span class="prompt-new-badge">${esc(tx("prompt.newBadge"))}</span>` : ""}</span><span class="prompt-preview">${duomuPromptLibrary.highlight(item.text, esc)}</span></button>
        <button type="button" class="icon-btn prompt-edit" data-action="edit" data-id="${esc(item.id)}" aria-label="${esc(tx("prompt.edit"))}" title="${esc(tx("prompt.edit"))}">${icon("ellipsis")}</button></div>`).join("")
        || `<p class="prompt-empty">${esc(tx(needle ? "prompt.noMatch" : "prompt.emptyTemplates"))}</p>`);
  }

  function renderEditor() {
    body.innerHTML = `<div class="field"><label for="prompt-name">${esc(tx("prompt.nameOptional"))}</label><input id="prompt-name" data-editor="title" type="text" value="${esc(current.title)}" placeholder="${esc(tx("prompt.namePlaceholder"))}" autocomplete="off"></div>
      <div class="field"><div class="prompt-editor-tools"><label for="prompt-text">${esc(tx("prompt.body"))}</label><button type="button" class="prompt-link" data-action="insert-field">${esc(tx("prompt.insertField"))}</button></div>
      <textarea id="prompt-text" data-editor="text" rows="7" placeholder="${esc(tx("prompt.bodyPlaceholder"))}">${esc(current.text)}</textarea>
      <p class="prompt-hint">${esc(tx("prompt.editorHint"))}</p></div>`;
    foot.innerHTML = `${current.id ? `<button type="button" class="btn danger" data-action="delete">${esc(tx("prompt.delete"))}</button>` : ""}
      <button type="button" class="btn ghost" data-action="cancel">${esc(tx("common.cancel"))}</button><button type="button" class="btn primary" data-action="save" data-sheet-save>${esc(tx("common.save"))}</button>`;
  }

  function renderUse() {
    const text = current.text;
    if (view === "fill") {
      const specs = context?.builtin?.fieldSpecs;
      body.innerHTML = `<div class="prompt-fill-fields">${[...values.keys()].map((name, index) => {
        const spec = specs?.get(name);
        const val = values.get(name) || "";
        const optMark = spec?.optional ? ` <span class="muted">(${esc(globalThis.DuomuI18n?.isEn?.() ? "optional" : "选填")})</span>` : "";
        let control;
        if (spec?.type === "select" && Array.isArray(spec.options) && spec.options.length) {
          control = `<select id="prompt-field-${index}" data-fill-field="${esc(name)}">${spec.options.map((opt) => `<option value="${esc(opt)}"${opt === val ? " selected" : ""}>${esc(opt)}</option>`).join("")}</select>`;
        } else if (spec?.type === "textarea") {
          control = `<textarea id="prompt-field-${index}" data-fill-field="${esc(name)}" rows="3">${esc(val)}</textarea>`;
        } else {
          control = `<input id="prompt-field-${index}" data-fill-field="${esc(name)}" type="text" value="${esc(val)}" autocomplete="off">`;
        }
        return `<div><label for="prompt-field-${index}">${esc(name)}${optMark}</label>${control}</div>`;
      }).join("")}</div>
        <p class="prompt-preview-cap">${esc(tx("prompt.preview"))}</p><div class="prompt-preview-box" id="prompt-live-preview"></div><p class="prompt-hint" id="prompt-fill-hint"></p>`;
      foot.innerHTML = (context?.replaceAll || context?.builtin)
        ? `<button type="button" class="btn ghost" data-action="close">${esc(tx("common.cancel"))}</button><button type="button" class="btn primary" data-action="insert" data-sheet-save></button>`
        : `<button type="button" class="btn ghost" data-action="raw">${esc(tx("prompt.useRaw"))}</button><button type="button" class="btn primary" data-action="insert" data-sheet-save></button>`;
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
    const fields = [...values.keys()];
    const specs = context?.builtin?.fieldSpecs;
    const required = specs?.size
      ? fields.filter((name) => !specs.get(name)?.optional)
      : (context?.builtin?.optionalLast ? fields.slice(0, -1) : fields);
    const missing = required.filter((name) => !values.get(name));
    (0, shared.$)("#prompt-live-preview").innerHTML = duomuPromptLibrary.highlight(current.text, esc, values);
    (0, shared.$)("#prompt-fill-hint").textContent = missing.length ? tx("prompt.missing", { n: missing.length }) : tx("prompt.insertHint");
    const confirm = (0, shared.$)('[data-action="insert"]', foot);
    confirm.textContent = context?.builtin?.confirmLabel || draftLabel();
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
    if ([...title].length > duomuPromptLibrary.MAX_TITLE_RUNES || [...text].length > duomuPromptLibrary.MAX_TEXT_RUNES) { setError(tx("prompt.tooLong")); return; }
    if (!current.id && store.items.length >= duomuPromptLibrary.MAX_ITEMS) { setError(tx("prompt.cap")); return; }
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

  async function insert(button, opts = {}) {
    const ctx = context, owner = ctx.owner, source = opts.item || current, sourceView = opts.direct ? "list" : view;
    const filled = view === "fill" ? duomuPromptLibrary.fill(source.text, values) : source.text;
    let resolved = filled;
    const specs = ctx.builtin?.fieldSpecs;
    if (specs?.size) {
      for (const [name, spec] of specs.entries()) {
        if (spec?.optional && !values.get(name)) resolved = resolved.replaceAll("{{?" + name + "}}", "");
      }
    } else {
      const optional = ctx.builtin?.optionalLast && [...values.keys()].at(-1);
      if (optional && !values.get(optional)) resolved = resolved.replace("{{?" + optional + "}}", "");
    }
    if (typeof ctx.builtin?.onConfirm === "function") {
      dlg.close();
      ctx.builtin.onConfirm(resolved);
      return;
    }
    const text = ctx.builtin?.quote ? window.duomuPromptButtons.quoteDraft(resolved, ctx.builtin.quote) : resolved;
    working(button, true);
    try {
      await owner?.loading;
      await owner?.writing;
      if (opts.direct ? !isListCurrent(ctx) : !isCurrent(ctx, source, sourceView)) return;
      const activeOwner = ctx.form._optDraft?.() || ctx.form._selectDraft?.();
      if (activeOwner && owner && (activeOwner !== owner || owner.revoked)) throw new Error(tx("prompt.ownerChanged"));
      const before = ctx.input.value;
      const appended = !ctx.replaceAll && before !== "";
      ctx.input.value = ctx.replaceAll ? text : duomuPromptLibrary.append(before, text);
      const event = new Event("input", { bubbles: true });
      event.promptHistoryRecall = true;
      event.promptLibraryInsert = true;
      ctx.input.dispatchEvent(event);
      dlg.close();
      ctx.input.focus({ preventScroll: true });
      const spans = duomuPromptLibrary.fieldSpans(ctx.input.value);
      if (view === "raw" && spans.length) {
        ctx.input.setSelectionRange(spans[0].start, spans[0].end);
        syncGuideForInput(ctx.input, true);
      } else {
        ctx.input.setSelectionRange(ctx.input.value.length, ctx.input.value.length);
        syncGuideForInput(ctx.input, false);
      }
      attachNoticeTo(ctx.form);
      notice.innerHTML = `${icon("check")}<span>${esc(tx(appended ? "prompt.appended" : "prompt.inserted"))}</span>${globalThis.duomuInlineNotice?.("prompt-draft", "inserted").button || ""}`;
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
  dlg.addEventListener("change", (event) => {
    const target = event.target;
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
    if (action === "open-pb-settings") { dlg.close(); return; }
    if (action === "close") { if (view === "list" || context?.replaceAll || context?.builtin) dlg.close(); else showList(); }
    else if (action === "tab") showList(button.dataset.tab);
    else if (action === "new") showEditor({ text: context.input.value.trim() });
    else if (action === "edit") showEditor(store.items.find((item) => item.id === button.dataset.id));
    else if (action === "use") {
      const item = store.items.find((row) => row.id === button.dataset.id);
      if (!item) return;
      if (!duomuPromptLibrary.fields(item.text).length) await insert(button, { item, direct: true });
      else showUse(item);
    }
    else if (action === "recent-use") showUse({ text: button.dataset.text });
    else if (action === "bookmark") showEditor({ text: button.dataset.text });
    else if (action === "cancel") showList();
    else if (action === "raw") { view = "raw"; render(); }
    else if (action === "back-fill") { view = "fill"; render(); }
    else if (action === "insert-field") {
      const input = (0, shared.$)("#prompt-text"), start = input.selectionStart, end = input.selectionEnd;
      const existing = new Set(duomuPromptLibrary.fields(input.value));
      const selected = input.value.slice(start, end).trim();
      const label = duomuPromptLibrary.uniqueFieldName(selected || tx("prompt.fieldDefault"), existing);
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

  function initPromptColon(slot) {
    const { form, input, selectDraft } = slot;
    const cbox = form.querySelector?.(".cbox");
    const pop = typeof document !== "undefined" ? document.createElement("div") : null;
    const guideBar = typeof document !== "undefined" ? document.createElement("div") : null;
    if (pop) {
      pop.className = "pick-pop slash-pop prompt-colon-pop";
      pop.setAttribute?.("role", "listbox");
      pop.hidden = true;
      if (typeof cbox?.append === "function") cbox.append(pop);
      else cbox?.appendChild?.(pop);
    }
    if (guideBar) {
      guideBar.className = "prompt-placeholder-bar";
      guideBar.setAttribute?.("role", "status");
      guideBar.hidden = true;
      const anchor = cbox?.querySelector?.(".files, .composer-editor");
      if (typeof anchor?.insertAdjacentElement === "function") anchor.insertAdjacentElement("beforebegin", guideBar);
      else if (typeof cbox?.prepend === "function") cbox.prepend(guideBar);
      else cbox?.appendChild?.(guideBar);
    }

    let state = null; // { start, q, items, idx }
    let guide = null; // { name, index, total, selected }
    let imeComposing = false;
    let blurTimer = 0;

    const currentOwner = () => form._optDraft?.() || form._selectDraft?.() || selectDraft?.() || null;
    const isIme = (e) => imeComposing || !!(shared.composing ? shared.composing(e) : (e.isComposing || e.keyCode === 229));

    const closePop = () => {
      state = null;
      if (pop) { pop.hidden = true; pop.replaceChildren(); }
    };

    const drawGuide = () => {
      if (!guideBar) return;
      if (!guide) {
        guideBar.hidden = true;
        guideBar.innerHTML = "";
        return;
      }
      guideBar.hidden = false;
      const tag = tx("prompt.guideTag", { index: guide.index, total: guide.total });
      const desc = tx(guide.selected ? "prompt.guideSelected" : "prompt.guideUnselected", { name: guide.name });
      guideBar.innerHTML = `<span class="bar-ico">${icon("library")}</span>
        <span class="bar-text"><span class="bar-tag">${esc(tag)}</span>${esc(desc)}</span>
        <button type="button" class="bar-btn" data-guide-next>${esc(tx("prompt.guideNext"))}</button>
        <button type="button" class="bar-btn" data-guide-form>${esc(tx("prompt.guideForm"))}</button>
        <button type="button" class="bar-close" data-guide-close aria-label="${esc(tx("common.close"))}" title="${esc(tx("common.close"))}">${icon("x")}</button>`;
    };

    const syncGuide = (force = false) => {
      if (!guide && !force) return;
      const spans = duomuPromptLibrary.fieldSpans(input.value);
      if (!spans.length) {
        guide = null;
        drawGuide();
        return;
      }
      const start = input.selectionStart ?? 0;
      const end = input.selectionEnd ?? start;
      const selected = spans.findIndex((span) => span.start === start && span.end === end);
      const nextField = spans.findIndex((span) => span.end > start);
      const idx = selected >= 0 ? selected : Math.max(0, nextField);
      const next = { name: spans[idx].name, index: idx + 1, total: spans.length, selected: selected >= 0 };
      if (!force && guide && Object.keys(next).every((key) => guide[key] === next[key])) return;
      guide = next;
      drawGuide();
    };

    const jumpNext = () => {
      const spans = duomuPromptLibrary.fieldSpans(input.value);
      if (!spans.length) {
        guide = null;
        drawGuide();
        (0, shared.toast)(tx("prompt.guideDone"));
        return false;
      }
      const curEnd = input.selectionEnd ?? 0;
      let nextIdx = spans.findIndex((s) => s.start >= curEnd);
      if (nextIdx < 0) nextIdx = 0;
      const sp = spans[nextIdx];
      input.focus({ preventScroll: true });
      input.setSelectionRange(sp.start, sp.end);
      syncGuide(true);
      return true;
    };

    const drawPop = () => {
      if (!pop || !state) return;
      const head = `<div class="ph"><span>${esc(tx("prompt.colonHeading"))}</span><span class="ph-key">${esc(tx("prompt.colonKeys"))}</span></div>`;
      const rows = state.items.map((item, i) => {
        const fields = duomuPromptLibrary.fields(item.text);
        const badge = fields.length ? tx("prompt.colonFields", { n: fields.length }) : tx("prompt.colonDirect");
        return `<button type="button" class="po${i === state.idx ? " act" : ""}" role="option" aria-selected="${i === state.idx}" data-colon-pick="${i}">
          <span class="pl"><span class="sn">${esc(duomuPromptLibrary.title(item))}</span><small>${duomuPromptLibrary.highlight(item.text.replace(/\n/g, " "), esc)}</small></span>
          <span class="ss${fields.length ? " has-fields" : ""}">${esc(badge)}</span>
        </button>`;
      }).join("");
      const footer = `<div class="slash-pop-foot"><span>${esc(tx("prompt.colonFooter"))}</span><button type="button" data-colon-manage>${esc(tx("prompt.colonManage"))}</button></div>`;
      pop.innerHTML = head + rows + footer;
      pop.hidden = false;
      pop.querySelector(".po.act")?.scrollIntoView?.({ block: "nearest" });
    };

    const update = () => {
      if (!pop || input.disabled || input.readOnly) { closePop(); return; }
      const q = duomuPromptLibrary.colonQuery(input.value, input.selectionStart, input.selectionEnd);
      if (!q) { closePop(); return; }
      if (shouldPreload()) {
        void preload().then(() => {
          if (typeof document !== "undefined" && document.activeElement === input) update();
        });
        return;
      }
      const items = duomuPromptLibrary.filterItems(store.items, q.q);
      if (!items.length) { closePop(); return; }
      const idx = state && state.q === q.q ? Math.min(state.idx, items.length - 1) : 0;
      state = { start: q.start, q: q.q, items, idx };
      drawPop();
    };

    const pickItem = (index) => {
      if (!state || !state.items[index]) return;
      const item = state.items[index];
      const res = duomuPromptLibrary.replaceColonToken(input.value, state.start, input.selectionStart, item.text);
      closePop();
      input.value = res.value;
      const ev = new Event("input", { bubbles: true });
      ev.promptHistoryRecall = true;
      ev.promptLibraryInsert = true;
      input.dispatchEvent(ev);
      const allSpans = duomuPromptLibrary.fieldSpans(input.value);
      const insertedIdx = allSpans.findIndex((s) => s.start >= res.insertStart && s.end <= res.insertEnd);
      input.focus({ preventScroll: true });
      if (insertedIdx >= 0) {
        const first = allSpans[insertedIdx];
        input.setSelectionRange(first.start, first.end);
        syncGuide(true);
      } else {
        input.setSelectionRange(res.insertEnd, res.insertEnd);
        syncGuide();
        (0, shared.toast)(tx("prompt.directToast", { title: duomuPromptLibrary.title(item) }));
      }
    };

    input.addEventListener("focus", () => {
      if (shouldPreload() && shared.taskAuthenticated) void preload();
    });
    input.addEventListener("compositionstart", () => { imeComposing = true; });
    input.addEventListener("compositionend", () => {
      imeComposing = false;
      update();
      if (guide) syncGuide();
    });
    input.addEventListener("input", (event) => {
      if (!event.promptLibraryInsert && notice && form.contains?.(notice)) notice.hidden = true;
      if (event.promptHistoryRecall) closePop();
      else if (!imeComposing) update();
      if (guide) syncGuide();
    });
    input.addEventListener("select", () => syncGuide());
    input.addEventListener("click", () => {
      if (!imeComposing) update();
      if (guide) syncGuide();
    });
    input.addEventListener("keyup", (e) => {
      if (imeComposing) return;
      if (/^(Arrow(Left|Right)|Home|End)$/.test(e.key)) {
        update();
        if (guide) syncGuide();
      } else if ((e.key === "ArrowUp" || e.key === "ArrowDown") && !state && guide) {
        syncGuide();
      }
    });
    input.addEventListener("blur", () => {
      imeComposing = false;
      clearTimeout(blurTimer);
      blurTimer = setTimeout(() => {
        if (typeof document === "undefined" || document.activeElement !== input) closePop();
      }, 120);
    });
    slot.onKeydown = (e) => {
      if (isIme(e)) return;
      if (state) {
        const n = state.items.length;
        if (e.key === "ArrowDown" || e.key === "ArrowUp") {
          e.preventDefault();
          e.stopImmediatePropagation();
          state.idx = (state.idx + (e.key === "ArrowDown" ? 1 : -1) + n) % n;
          drawPop();
          return;
        }
        const noMod = !e.metaKey && !e.ctrlKey && !e.altKey;
        if (noMod && !e.shiftKey && (e.key === "Enter" || e.key === "Tab")) {
          e.preventDefault();
          e.stopImmediatePropagation();
          pickItem(state.idx);
          return;
        }
        if (e.key === "Escape") {
          e.preventDefault();
          e.stopImmediatePropagation();
          closePop();
          return;
        }
      } else if (e.key === "Tab" && !e.shiftKey && !e.metaKey && !e.ctrlKey && !e.altKey && guide) {
        e.preventDefault();
        e.stopImmediatePropagation();
        jumpNext();
      }
    };

    if (pop) {
      pop.addEventListener("mousedown", (e) => e.preventDefault());
      pop.addEventListener("click", (e) => {
        if (e.target.closest("[data-colon-manage]")) {
          closePop();
          void open({ form, input, owner: currentOwner() });
          return;
        }
        const btn = e.target.closest("[data-colon-pick]");
        if (btn) pickItem(Number(btn.dataset.colonPick));
      });
    }
    if (guideBar) {
      guideBar.addEventListener("click", (e) => {
        if (e.target.closest("[data-guide-next]")) { jumpNext(); return; }
        if (e.target.closest("[data-guide-form]")) {
          openFill({ form, input, owner: currentOwner() }, input.value);
          return;
        }
        if (e.target.closest("[data-guide-close]")) {
          guide = null;
          drawGuide();
          input.focus({ preventScroll: true });
        }
      });
    }
    const resetColon = () => {
      imeComposing = false;
      clearTimeout(blurTimer);
      closePop();
      guide = null;
      drawGuide();
      if (notice && form.contains?.(notice)) notice.hidden = true;
    };
    form._resetPromptColon = resetColon;

    form.addEventListener("submit", resetColon);

    colonControllers.add({
      input,
      onLoaded() { if (typeof document !== "undefined" && document.activeElement === input) update(); },
      syncGuide(force = false) {
        if (guide || force) syncGuide(true);
      },
      reset: resetColon,
    });
  }
  attachColonImpl = initPromptColon;
  for (const slot of earlyColonBindings.splice(0)) initPromptColon(slot);

  const superInput = (0, shared.$)("#super-input");
  superInput?.addEventListener("input", (event) => { if (!event.promptLibraryInsert) notice.hidden = true; });
  (0, shared.$)("#super-composer")?.addEventListener("submit", () => { notice.hidden = true; });
  globalThis.DuomuI18n?.onChange?.(() => {
    if (context) render();
    for (const ctrl of colonControllers) ctrl.syncGuide(false);
  });
});
