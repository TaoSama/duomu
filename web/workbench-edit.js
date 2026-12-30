// Workbench add/edit module dialog (#wb-edit).
(() => {
  const tx = (k, zh, vars) => globalThis.DuomuI18n?.t(k, vars, zh) ?? (vars ? String(zh).replace(/\{(\w+)\}/g, (_, n) => vars[n] ?? "") : zh);

  function mount({
    $, api, esc, ask, toast, busy, host, canRead, isLegacyLinkIcon,
    config, mod, clone, save, load, render, readCards, goHome, freeId, shift, openAdd, cur, shareHint,
  }) {
    const dlg = $("#wb-edit");
    let editing = null; // the module being edited, or null for a new one
    let probeSeq = 0, embedTouched = false, submitting = false;
    function field(name) { return dlg.querySelector(`[name="${name}"]`); }
    function setSeg(name, v) { dlg.querySelectorAll(`[data-seg="${name}"] button`).forEach((b) => b.classList.toggle("on", b.dataset.v === v)); }
    const segVal = (name) => dlg.querySelector(`[data-seg="${name}"] button.on`)?.dataset.v;
    function syncOrderBtns() {
      const cfg = config();
      if (!editing || !cfg) return;
      const same = cfg.modules.filter((x) => x.group === editing.group);
      const idx = same.findIndex((x) => x.id === editing.id);
      $("#wb-up").disabled = idx <= 0;
      $("#wb-down").disabled = idx < 0 || idx >= same.length - 1;
    }
    function syncForm() {
      const cfg = config();
      const web = (editing?.kind || "web") === "web";
      dlg.querySelectorAll(".wb-web").forEach((el) => (el.hidden = !web));
      dlg.querySelectorAll(".wb-sharing").forEach((el) => (el.hidden = !web && !canRead(editing)));
      dlg.querySelector(".wb-icon-f").hidden = editing?.kind === "extension";
      const share = segVal("share") || "off";
      $("#wb-share-hint").textContent = shareHint(share);
      $("#wb-keep-every").hidden = share !== "keep";
      $("#wb-hub-f").hidden = !web || !cfg?.proxy;
    }
    function syncDynamicText() {
      const mTitle = editing ? (globalThis.DuomuI18n?.localizeWbModuleTitle?.(editing) || editing.title) : "";
      $("#wb-edit-title").textContent = editing
        ? tx("wb.editTitle", "设置 · {title}", { title: mTitle })
        : tx("wb.addModule", "添加模块");
      field("icon").placeholder = (editing?.kind || "web") === "link" ? tx("common.default", "默认") : "🌐";
      field("token").placeholder = editing?.has_token
        ? tx("ext.secretSet", "已设置，留空不改")
        : tx("wb.tokenOptionalPh", "网站不需要就不填");
      const cfg = config(), gSel = field("group");
      if (cfg && gSel) {
        const curG = gSel.value;
        gSel.innerHTML = (editing ? "" : `<option value="">${tx("wb.defaultGroup", "默认分组")}</option>`) +
          cfg.groups.map((g) => `<option value="${esc(g.id)}">${esc(globalThis.DuomuI18n?.localizeWbGroupTitle?.(g) || g.title)}</option>`).join("");
        gSel.value = curG;
        gSel.dispatchEvent(new Event("change", { bubbles: true }));
      }
      syncForm();
    }
    // focus names the field a card asked for.
    function editModule(m, group = "", resume = false, focus = "") {
      const cfg = config();
      if (resume && !editing) {
        field("group").value = group;
        field("group").dispatchEvent(new Event("change", { bubbles: true }));
        dlg.showModal();
        return;
      }
      editing = m || null;
      probeSeq++;
      embedTouched = false;
      $("#wb-web-source-tabs").hidden = !!m;
      field("title").value = m?.kind === "extension" ? m.title_override || "" : m?.title || "";
      field("title").placeholder = m?.ext_view?.title || "";
      field("icon").value = isLegacyLinkIcon(m) ? "" : (m?.icon || "");
      field("url").value = m?.url || "";
      field("feed").value = m?.feed || "";
      field("token").value = "";
      field("clear-token").checked = false;
      $("#wb-clear-row").hidden = !m?.has_token;
      field("sensitive").checked = !!m?.sensitive;
      field("sensitive").disabled = !!m?.ext_view?.sensitive;
      field("hub-login").checked = !!m?.hub_login;
      field("logout").checked = false;
      $("#wb-logout-row").hidden = !m?.cookies;
      $("#wb-cookies").textContent = m?.cookies || 0;
      field("every").value = m?.every || "";
      field("group").innerHTML = (m ? "" : `<option value="">${tx("wb.defaultGroup", "默认分组")}</option>`) +
        cfg.groups.map((g) => `<option value="${esc(g.id)}">${esc(globalThis.DuomuI18n?.localizeWbGroupTitle?.(g) || g.title)}</option>`).join("");
      field("group").value = m?.group || group;
      field("group").dispatchEvent(new Event("change", { bubbles: true })); // the picker shows it
      setSeg("embed", m?.embed || "tab");
      setSeg("share", m?.share || "off");
      $("#wb-probe-note").textContent = "";
      $("#wb-edit-error").textContent = "";
      $("#wb-del").hidden = $("#wb-up").hidden = $("#wb-down").hidden = !m;
      syncOrderBtns();
      syncDynamicText();
      dlg.showModal();
      if (focus) field(focus)?.focus();
    }
    async function probe() {
      const url = field("url").value.trim();
      if (!url) return;
      const mine = ++probeSeq;
      const btn = $("#wb-probe");
      busy(btn, true);
      $("#wb-probe-note").textContent = tx("wb.probing", "正在检查…");
      try {
        const p = await api("/api/wb/probe", { body: { url } });
        if (mine !== probeSeq || !dlg.open) return; // another URL or module since
        if (!embedTouched) setSeg("embed", p.embed);
        $("#wb-probe-note").textContent = p.embed === "iframe"
          ? tx("wb.probeCanEmbed", "可以在工作台里打开")
          : /^(CSP|X-Frame-Options)/.test(p.reason)
            ? tx("wb.probeCannotEmbed", "这个网站不允许在工作台里打开，会用新标签打开")
            : tx("wb.frameUnreachable", "你的服务器也连不上这个网站，可能是网站出了问题");
      } catch (err) { if (mine === probeSeq) $("#wb-probe-note").textContent = err.message; }
      finally { if (mine === probeSeq) busy(btn, false); }
    }
    async function submit() {
      if (submitting) return;
      const cfg = config();
      const saveBtn = dlg.querySelector('button[value="save"]');
      submitting = true;
      busy(saveBtn, true);
      try {
        const next = clone();
        const v = { title: field("title").value.trim(), icon: field("icon").value.trim(), group: field("group").value || next.groups[0]?.id || "" };
        let id = editing?.id;
        if (!editing || editing.kind === "web") {
          Object.assign(v, {
            kind: "web", url: field("url").value.trim(), embed: segVal("embed") || "tab", feed: field("feed").value.trim(),
            share: segVal("share") || "off", sensitive: field("sensitive").checked, every: Number(field("every").value) || 0,
            hub_login: !!cfg.proxy && field("hub-login").checked,
          });
          if (!v.title) v.title = host(v.url) || tx("wb.srcWeb", "网页");
        } else if (editing.kind === "extension" && canRead(editing)) {
          Object.assign(v, { share: segVal("share"), sensitive: field("sensitive").checked, every: Number(field("every").value) || 0 });
        }
        const purge = [];
        if (editing) {
          const i = next.modules.findIndex((m) => m.id === id);
          if (editing.share !== "off" && v.share === "off" && await ask({
            title: tx("wb.purgeTitle", "同时删除它的存档和 Duomu 记住的内容？"),
            text: tx("wb.purgeText", "不删的话，Duomu 会继续记得"),
            ok: tx("common.delete", "删除"), warn: true,
          })) purge.push(id);
          next.modules[i] = { ...next.modules[i], ...v };
        } else {
          id = freeId(v.url || v.title, new Set(next.modules.map((m) => m.id)));
          next.modules.push({ id, ...v });
        }
        const added = !editing;
        const logout = field("logout").checked;
        await save(next, purge, !logout);
        editing = mod(id); // saved: trying again after a failed token edits it, not a copy
        if (logout) {
          await api("/api/wb/logout", { body: { id } });
          await load();
          render();
        }
        const token = field("token").value.trim(), clear = field("clear-token").checked;
        if (token || clear) {
          await api("/api/wb/token", { body: { id, token: clear ? "" : token } });
          await load();
          render();
          readCards();
        }
        dlg.close();
        if (added) location.hash = "#/wb/" + encodeURIComponent(id);
      } finally { submitting = false; busy(saveBtn, false); }
    }
    async function remove() {
      if (!editing) return;
      const mTitle = globalThis.DuomuI18n?.localizeWbModuleTitle?.(editing) || editing.title;
      if (!(await ask({ title: tx("wb.removeAsk", "移除「{title}」？", { title: mTitle }), ok: tx("common.remove", "移除"), warn: true }))) return;
      const purge = editing.share !== "off" && await ask({ title: tx("wb.purgeTitle", "同时删除它的存档和 Duomu 记住的内容？"), ok: tx("common.delete", "删除"), warn: true }) ? [editing.id] : [];
      const next = clone();
      next.modules = next.modules.filter((m) => m.id !== editing.id);
      const removingCurrent = cur() === editing.id;
      await save(next, purge, !removingCurrent);
      dlg.close();
      if (removingCurrent) goHome(false, true);
    }
    const guard = (fn) => async (...a) => {
      try { await fn(...a); } catch (err) {
        if (dlg.open) $("#wb-edit-error").textContent = err.message;
        toast(err.message, "attn");
      }
    };
    dlg.addEventListener("cancel", (e) => { if (submitting) e.preventDefault(); });
    dlg.addEventListener("click", (e) => {
      if (submitting) return;
      if (e.target.closest("[data-wb-cancel]")) { dlg.close("cancel"); return; }
      const source = e.target.closest("[data-wb-web-source]");
      if (source && !editing) {
        const carryEdits = globalThis.duomuSheetGuard?.holdSheetEdits(dlg);
        dlg.close();
        openAdd(field("group").value, source.dataset.wbWebSource);
        carryEdits?.($("#wb-extensions"));
        return;
      }
      const b = e.target.closest("[data-seg] button");
      if (b) {
        if (b.parentElement.dataset.seg === "embed") embedTouched = true;
        b.parentElement.querySelectorAll("button").forEach((x) => x.classList.toggle("on", x === b));
        syncForm(); return;
      }
      if (e.target.closest("#wb-probe")) probe();
      else if (e.target.closest("#wb-del")) guard(remove)();
      else if (e.target.closest("#wb-up, #wb-down")) {
        const dir = e.target.closest("#wb-up") ? -1 : 1;
        guard(async () => { await save(shift(clone(), editing.id, dir)); editing = mod(editing.id); syncOrderBtns(); })();
      }
      else if (e.target === dlg) dlg.close();
    });
    field("url").addEventListener("change", () => { embedTouched = false; probe(); });
    // Through the hub any page can be embedded: its frame headers are Duomu's.
    field("hub-login").addEventListener("change", (e) => { embedTouched = true; if (e.target.checked) setSeg("embed", "iframe"); });
    dlg.querySelector("form").addEventListener("submit", (e) => {
      if (e.submitter && e.submitter.value !== "save") return;
      e.preventDefault();
      guard(submit)();
    });
    return {
      editModule,
      refreshLang() { if (dlg.open) syncDynamicText(); },
    };
  }

  window.duomuWorkbenchEdit = { mount };
})();
