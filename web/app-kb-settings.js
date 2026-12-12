collieApp.register(function* (shared) {
  "use strict";
  yield {
    get renderKBRules() { return renderSections; },
    get hydrateKBRules() { return hydrate; },
  };

  const { esc, ico } = shared;
  const h = () => shared.kbHelpers;
  let draft = null;
  let savedVersion = 0;
  let savedSnapshot = "";
  let settingsData = null;
  let delegated = false;

  const CHAT_RULES = ["mentions", "mine", "dm", "group", "bot", "official", "muted", "collapsed", "done"];
  const DOC_RULES = ["mentions", "comment_mentions", "authored", "viewed"];
  const MODES = [["skip", "kb.overrideModeSkip", "跳过"], ["personal", "kb.overrideModePersonal", "仅自己保存"], ["keep", "kb.overrideModeKeep", "全部保存"]];

  // Rule ids are snake_case protocol keys; i18n keys are camelCase, so
  // comment_mentions must resolve to kb.ruleCommentMentions rather than
  // falling back to the raw internal name.
  function ruleLabel(name) {
    const camel = name.replace(/[_-]([a-z])/g, (_, ch) => ch.toUpperCase());
    return h().tt("kb.rule" + camel[0].toUpperCase() + camel.slice(1), name);
  }

  function layerBlock(layers, rules, kind) {
    return layers.map((layer, li) => `
      <div class="kb-rule-layer">
        <div class="kb-rule-layer-h"><span>${esc(h().tt("kb.priority", "优先级 {n}", { n: li + 1 }))}</span>
          <div style="display:flex;gap:4px">
            <button type="button" class="btn ghost small" data-kb-layer="${kind}:${li}:-1" ${li === 0 ? "disabled" : ""}>${esc(h().tt("kb.moveUp", "上移"))}</button>
            <button type="button" class="btn ghost small" data-kb-layer="${kind}:${li}:1" ${li === layers.length - 1 ? "disabled" : ""}>${esc(h().tt("kb.moveDown", "下移"))}</button>
          </div></div>
        ${layer.map((name) => ruleRow(rules[name] || {}, kind, name)).join("")}
      </div>`).join("");
  }

  function ruleRow(rule, kind, name) {
    const enabled = rule.enabled === true;
    return `<div class="kb-rule-item">
      <span class="kb-rule-name">
        <button type="button" class="switch" role="switch" aria-checked="${enabled}" data-kb-rule-switch="${kind}:${name}" aria-label="${esc(ruleLabel(name))}"></button>
        <span>${esc(ruleLabel(name))}</span>
      </span>
      ${name === "mentions" ? `<label class="kb-rule-param"><span>${esc(h().tt("kb.ruleIncludeAll", "含 @all"))}</span>
        <button type="button" class="switch" role="switch" aria-checked="${rule.include_all === true}" data-kb-rule-all="${kind}:${name}"></button></label>` : ""}
      ${name === "mine" ? `<label class="kb-rule-param"><span>${esc(h().tt("kb.ruleContext", "上下文条数"))}</span>
        <input type="number" min="0" max="200" value="${Number(rule.context) || 0}" data-kb-rule-context="${kind}:${name}"></label>` : ""}
      <label class="kb-rule-param"><span>${esc(h().tt("kb.ruleDays", "保留天数"))}</span>
        <input type="number" min="0" max="36500" value="${Number(rule.days) || 0}" data-kb-rule-days="${kind}:${name}"></label>
    </div>`;
  }

  function overridesHTML(overrides) {
    if (!overrides?.length) {
      return `<p class="muted" style="margin:0;font-size:var(--fs-meta)">${esc(h().tt("kb.overridesEmpty", "暂无单项覆盖，全部来源沿用下方全局规则。"))}</p>`;
    }
    return overrides.map((ov, i) => `<div class="kb-override-item">
      <div style="min-width:0;flex:1">
        <div style="font-size:var(--fs-meta);font-weight:var(--fw-medium);overflow-wrap:anywhere">${esc(ov.ref || ov.source)}</div>
        <div class="muted" style="font-size:var(--fs-small)">${esc(ov.source)}</div>
      </div>
      <div style="display:flex;align-items:center;gap:12px;flex-wrap:wrap">
        <select data-kb-override-mode="${i}">${MODES.map(([m, key, zh]) => `<option value="${m}" ${ov.mode === m ? "selected" : ""}>${esc(h().tt(key, zh))}</option>`).join("")}</select>
        <label class="kb-rule-param"><span>${esc(h().tt("kb.overrideDays", "天数", { n: "" }))}</span>
          <input type="number" min="0" max="36500" value="${Number(ov.days) || 0}" data-kb-override-days="${i}"></label>
        <button type="button" class="btn small danger" data-kb-override-del="${i}">${esc(h().tt("kb.remove", "移除"))}</button>
      </div></div>`).join("");
  }

  function modelCard() {
    const s = settingsData?.settings || {};
    const bound = s.provider_id && s.model;
    const line = bound
      ? h().tt("kb.modelBound", "提供方 {provider} · 模型 {model}", { provider: s.provider_id, model: s.model })
      : h().tt("kb.modelUnbound", "还没选整理模型");
    return `<section class="card set-sec">
      <header><div><h4>${ico("cpu")}${esc(h().tt("kb.secModel", "整理模型"))}</h4>
        <p>${esc(h().tt("kb.secModelDesc", "用于后台摘要提炼与知识点归纳。"))}</p></div></header>
      <div class="kb-model-line"><span class="pill ${bound ? "ok" : "off"}">${esc(line)}</span></div>
      <p class="muted" style="margin:8px 0 0;font-size:var(--fs-small)">${esc(h().tt("kb.modelHint", "模型在「接入」的小模型提供方中统一管理。"))}</p>
    </section>`;
  }

  async function renderSections() {
    if (!draft) await loadRules();
    const t = h().tt;
    return `<section class="card set-sec">
      <header><div><h4>${ico("sliders-horizontal")}${esc(t("kb.secOverrides", "单项覆盖"))}</h4>
        <p>${esc(t("kb.secOverridesDesc", "对特定聊天或文档单独设定策略，优先级高于全局分层规则。"))}</p></div>
        <button type="button" class="btn small" id="kb-add-override">${ico("plus")}<span>${esc(t("kb.addOverride", "添加聊天/文档"))}</span></button></header>
      <div id="kb-overrides">${overridesHTML(draft.overrides)}</div>
    </section>
    <section class="card set-sec">
      <header><div><h4>${ico("message-square-text")}${esc(t("kb.secChatRules", "聊天采集规则"))}</h4>
        <p>${esc(t("kb.secChatRulesDesc", "自上而下按优先级匹配。"))}</p></div></header>
      <div>${layerBlock(draft.chat_layers, draft.chat_rules, "chat")}</div>
    </section>
    <section class="card set-sec">
      <header><div><h4>${ico("file-text")}${esc(t("kb.secDocRules", "文档采集规则"))}</h4>
        <p>${esc(t("kb.secDocRulesDesc", "控制已接入文档的采集范围与留存天数。"))}</p></div></header>
      <div>${layerBlock(draft.doc_layers, draft.doc_rules, "doc")}</div>
    </section>
    <section class="card set-sec">
      <header><div><h4>${ico("clock")}${esc(t("kb.secRetention", "留存与遗忘"))}</h4></div></header>
      <div class="set-grid">
        <label>${esc(t("kb.textDays", "文本保留天数"))}<input type="number" min="1" max="36500" id="kb-text-days" value="${Number(draft.retention.text_days) || 365}"></label>
        <label>${esc(t("kb.attachmentDays", "附件保留天数"))}<input type="number" min="1" max="36500" id="kb-attachment-days" value="${Number(draft.retention.attachment_days) || 30}"></label>
      </div>
    </section>
    ${modelCard()}
    <div class="kb-set-actions">
      <span class="muted" style="font-size:var(--fs-small)" id="kb-rules-status">${esc(t("kb.rulesSynced", "规则版本 v{n} · 已同步", { n: savedVersion }))}</span>
      <div style="display:flex;gap:8px">
        <button type="button" class="btn small" id="kb-rules-reload" disabled>${esc(t("kb.discardChanges", "放弃更改"))}</button>
        <button type="button" class="btn primary small" id="kb-rules-save" disabled>${esc(t("kb.saveRules", "保存规则"))}</button>
      </div>
    </div>`;
  }

  async function loadRules() {
    const data = await h().api.rules();
    draft = structuredClone(data.kb_rules);
    savedVersion = Number(draft.version) || 0;
    savedSnapshot = JSON.stringify(draft);
  }

  // Dirty state is derived from the draft itself, so a history-driven re-paint
  // (back/forward) restores the correct bar instead of claiming "synced".
  function isDraftDirty() {
    return !!draft && JSON.stringify(draft) !== savedSnapshot;
  }

  // Rule operations redraw only their own mount: the sub-page shell (back bar,
  // off banner, general card) belongs to the settings page module and must not
  // be replaced by rules markup.
  async function redrawRulesMount() {
    const mount = shared.$("#kb-rules-mount");
    if (!mount) return;
    mount.innerHTML = await renderSections();
    globalThis.CollieI18n?.applyDOM(mount);
    if (isDraftDirty()) markDirty();
  }

  function markDirty() {
    const save = shared.$("#kb-rules-save"), reload = shared.$("#kb-rules-reload"), status = shared.$("#kb-rules-status");
    if (save) save.disabled = false;
    if (reload) reload.disabled = false;
    if (status) status.textContent = h().tt("kb.rulesDirty", "有未保存的规则更改");
  }

  async function hydrate(mount) {
    if (!mount) return;
    try {
      // The sub-page shell already fetched this document; reuse its in-memory
      // copy (or the in-flight single-flight) instead of issuing a second GET.
      const settingsPromise = shared.kbState?.settingsData
        ? Promise.resolve(shared.kbState.settingsData)
        : shared.loadKBSettingsCard();
      const [settings, sections] = await Promise.all([settingsPromise, renderSections()]);
      settingsData = settings;
      mount.innerHTML = sections;
      globalThis.CollieI18n?.applyDOM(mount);
      bindDelegated();
      if (isDraftDirty()) markDirty();
    } catch (err) {
      mount.innerHTML = `<div class="card set-sec"><p class="muted">${esc(err.message)}</p>
        <button type="button" class="btn small" id="kb-rules-retry">${esc(h().tt("kb.retry", "重试"))}</button></div>`;
      shared.$("#kb-rules-retry")?.addEventListener("click", () => hydrate(mount));
    }
  }

  function syncDraftFromDOM() {
    shared.$$("[data-kb-rule-days]").forEach((inp) => {
      const [kind, name] = inp.dataset.kbRuleDays.split(":");
      draft[kind === "chat" ? "chat_rules" : "doc_rules"][name].days = Number(inp.value) || 0;
    });
    const ctx = shared.$("[data-kb-rule-context]");
    if (ctx) draft.chat_rules.mine.context = Number(ctx.value) || 0;
    draft.retention.text_days = Number(shared.$("#kb-text-days")?.value) || draft.retention.text_days;
    draft.retention.attachment_days = Number(shared.$("#kb-attachment-days")?.value) || draft.retention.attachment_days;
  }

  async function openAddOverride() {
    const t = h().tt;
    // Candidates come from the provenance of archives already visible in this
    // hub; an override always references a real source/ref pair.
    let candidates = [];
    try {
      const { entries } = await h().api.entries();
      const details = await Promise.all((entries || []).slice(0, 20).map((e) => h().api.detail(e.object_id).catch(() => null)));
      const seen = new Set();
      for (const d of details) {
        for (const p of d?.provenance || []) {
          const key = p.source + "|" + p.ref;
          if (seen.has(key) || draft.overrides.some((o) => o.source === p.source && o.ref === p.ref)) continue;
          seen.add(key);
          candidates.push(p);
        }
      }
    } catch { /* fall through to empty list */ }
    const dlg = h().openSheet("kb-override-dialog", `
      <div class="sheet-head"><h3>${esc(t("kb.addOverride", "添加聊天/文档"))}</h3>
        <button type="button" class="icon-btn" data-kb-sheet-close aria-label="${esc(t("kb.close", "关闭"))}">${ico("x")}</button></div>
      <div class="sheet-body">
        ${candidates.length ? `<div class="kb-field"><label>来源</label><select id="kb-override-pick">
          ${candidates.map((p) => `<option value="${esc(p.source)}|${esc(p.ref)}">${esc(p.source)} · ${esc(p.ref)}</option>`).join("")}
        </select></div>` : `<p class="muted" style="margin:0">${esc(t("kb.overridesEmpty", "暂无可添加的来源。"))}</p>`}
        <div class="kb-field"><label>策略</label><select id="kb-override-mode">
          ${MODES.map(([m, key, zh]) => `<option value="${m}">${esc(t(key, zh))}</option>`).join("")}</select></div>
        <div class="kb-field"><label>${esc(t("kb.overrideDays", "天数"))}</label><input type="number" min="0" max="36500" value="0" id="kb-override-days"></div>
      </div>
      <div class="sheet-foot"><button type="button" class="btn small ghost" data-kb-sheet-close>${esc(t("kb.close", "关闭"))}</button>
        <button type="button" class="btn small primary" id="kb-override-go" ${candidates.length ? "" : "disabled"}>${esc(t("kb.addOverride", "添加聊天/文档"))}</button></div>`);
    dlg.querySelector("#kb-override-go")?.addEventListener("click", () => {
      const pick = dlg.querySelector("#kb-override-pick")?.value;
      if (!pick) return;
      const [source, ref] = pick.split("|");
      draft.overrides.push({
        source, ref,
        mode: dlg.querySelector("#kb-override-mode").value,
        days: Number(dlg.querySelector("#kb-override-days").value) || 0,
      });
      dlg.close();
      markDirty();
      shared.$("#kb-overrides").innerHTML = overridesHTML(draft.overrides);
    });
  }

  function bindDelegated() {
    if (delegated) return;
    delegated = true;
    document.addEventListener("click", async (ev) => {
      const root = shared.$("#kb-settings-page");
      if (!root || !root.contains(ev.target)) return;
      const b = ev.target.closest("button");
      if (!b) return;
      syncDraftFromDOM();
      if (b.dataset.kbRuleSwitch) {
        const [kind, name] = b.dataset.kbRuleSwitch.split(":");
        const rule = draft[kind === "chat" ? "chat_rules" : "doc_rules"][name];
        rule.enabled = !rule.enabled;
        b.setAttribute("aria-checked", String(rule.enabled));
        markDirty();
      } else if (b.dataset.kbRuleAll) {
        const [, name] = b.dataset.kbRuleAll.split(":");
        draft.chat_rules[name].include_all = !draft.chat_rules[name].include_all;
        b.setAttribute("aria-checked", String(draft.chat_rules[name].include_all));
        markDirty();
      } else if (b.dataset.kbLayer) {
        const [kind, idxStr, dirStr] = b.dataset.kbLayer.split(":");
        const layers = kind === "chat" ? draft.chat_layers : draft.doc_layers;
        const i = Number(idxStr), j = i + Number(dirStr);
        if (j >= 0 && j < layers.length) {
          [layers[i], layers[j]] = [layers[j], layers[i]];
          await redrawRulesMount();
        }
      } else if (b.dataset.kbOverrideDel !== undefined) {
        draft.overrides.splice(Number(b.dataset.kbOverrideDel), 1);
        shared.$("#kb-overrides").innerHTML = overridesHTML(draft.overrides);
        markDirty();
      } else if (b.id === "kb-add-override") {
        await openAddOverride();
      } else if (b.id === "kb-rules-reload") {
        await loadRules();
        await redrawRulesMount();
        shared.toast?.(h().tt("kb.rulesReloaded", "已恢复到上次保存的规则"));
      } else if (b.id === "kb-rules-save") {
        b.disabled = true;
        try {
          syncDraftFromDOM();
          const data = await h().api.saveRules(savedVersion, draft);
          draft = structuredClone(data.kb_rules);
          savedVersion = Number(draft.version) || 0;
          savedSnapshot = JSON.stringify(draft);
          await redrawRulesMount();
          shared.toast?.(h().tt("kb.rulesSaved", "规则已保存"));
        } catch (err) {
          b.disabled = false;
          if (err.status === 409) {
            shared.toast?.(err.message, "attn");
            await loadRules();
            await redrawRulesMount();
          } else shared.toast?.(err.message, "attn");
        }
      }
    });
    document.addEventListener("change", (ev) => {
      const root = shared.$("#kb-settings-page");
      if (!root || !root.contains(ev.target)) return;
      const el = ev.target;
      syncDraftFromDOM();
      if (el.dataset.kbOverrideMode !== undefined) {
        draft.overrides[Number(el.dataset.kbOverrideMode)].mode = el.value;
      } else if (el.dataset.kbOverrideDays !== undefined) {
        draft.overrides[Number(el.dataset.kbOverrideDays)].days = Number(el.value) || 0;
      }
      markDirty();
    });
    // The mount lives inside the settings form; an Enter in a number input
    // would otherwise submit the whole form and fire an unrelated save/restart.
    document.addEventListener("keydown", (ev) => {
      if (ev.key !== "Enter") return;
      const root = shared.$("#kb-settings-page");
      if (root && root.contains(ev.target) && ev.target.matches?.("input[type='number']")) {
        ev.preventDefault();
      }
    });
  }
});
