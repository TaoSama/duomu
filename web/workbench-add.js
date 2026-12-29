(() => {
  const tx = (k, zh, vars) => globalThis.DuomuI18n?.t(k, vars, zh) ?? (vars ? String(zh).replace(/\{(\w+)\}/g, (_, n) => vars[n] ?? "") : zh);

  function mount({ $, esc, ico, links, config, clone, save, editWeb, freeId, href, toast }) {
    const dialog = $("#wb-extensions"), group = $("#wb-add-group"), body = $("#wb-extension-list");
    let source, saving = false;
    const sourceTabs = () => dialog.querySelectorAll("[data-wb-add-source]");

    function row(label, detail, icon, attr, value) {
      return `<button type="button" class="wb-item wb-extension-choice" ${attr}="${esc(value)}">
        <span class="wb-ico">${icon}</span><span>${esc(label)}${detail ? `<small class="muted">${esc(detail)}</small>` : ""}</span></button>`;
    }

    function render() {
      for (const button of sourceTabs()) {
        const selected = button.dataset.wbAddSource === source;
        button.classList.toggle("on", selected);
        button.setAttribute("aria-pressed", String(selected));
      }
      const cfg = config();
      if (!cfg.groups.length) { body.innerHTML = `<p class="muted">${tx("wb.addNeedGroup", "请先新建分组。")}</p>`; return; }
      if (source === "extension") {
        const pinned = new Set(cfg.modules.map((m) => m.id));
        body.innerHTML = (cfg.extensions || []).filter((v) => !pinned.has(v.route_id)).map((v) =>
          row(v.title, [v.name, v.machine, v.state === "offline" && tx("wb.offline", "离线")].filter(Boolean).join(" · "),
            esc(v.icon) || ico("layout-dashboard"), "data-wb-pin", v.key)).join("") ||
          `<p class="muted">${tx("wb.addNoExt", "暂无可添加的视图。可以在「接入」启用支持工作台的扩展。")}</p>`;
      } else {
        const pinned = new Set(cfg.modules.filter((m) => m.kind === "link").map((m) => m.url));
        body.innerHTML = Object.keys(links).filter((key) => key !== "auto:inbox" && !pinned.has(key)).map((key) => {
          const [, , label] = links[key];
          return row(label.split(" · ").at(-1), label, ico("layout-dashboard"), "data-wb-pin-link", key);
        }).join("") ||
          `<p class="muted">${tx("wb.addNoLinks", "已有这几项 Duomu 页面。")}</p>`;
      }
    }

    function open(target = "", tab = "web") {
      const cfg = config();
      if (!cfg || saving || dialog.open) return;
      if (tab === "web") { editWeb(target, false); return; }
      group.innerHTML = `<option value="">${tx("wb.defaultGroup", "默认分组")}</option>` +
        cfg.groups.map((g) => `<option value="${esc(g.id)}">${esc(globalThis.DuomuI18n?.localizeWbGroupTitle?.(g) || g.title)}</option>`).join("");
      group.value = cfg.groups.some((g) => g.id === target) ? target : "";
      group.dispatchEvent(new Event("change", { bubbles: true }));
      source = tab;
      render();
      dialog.showModal();
    }

    async function pin(button) {
      if (saving) return;
      const next = clone();
      const extension = config().extensions?.find((v) => v.key === button.dataset.wbPin);
      const link = links[button.dataset.wbPinLink];
      if (!extension && !link) return;
      const target = next.groups.find((g) => g.id === group.value) ||
        next.groups.find((g) => extension && (g.id === extension.group || g.title === extension.group)) || next.groups[0];
      if (!target) { toast(tx("wb.addNeedGroupToast", "请先新建分组"), "attn"); return; }
      const id = extension?.route_id || freeId(button.dataset.wbPinLink.replace(":", "-"), new Set(next.modules.map((m) => m.id)));
      const linkTitle = globalThis.DuomuI18n?.canonicalWbLinkTitle?.(button.dataset.wbPinLink) || link?.[2]?.split(" · ").at(-1);
      const module = extension ? { id, kind: "extension", extension: extension.key } :
        { id, kind: "link", url: button.dataset.wbPinLink, title: linkTitle };
      saving = button.disabled = true;
      try {
        next.modules.push({ ...module, group: target.id, share: "off" });
        await save(next);
        if (!dialog.open) return;
        dialog.close();
        if (extension) location.hash = href(module);
      } catch (err) { toast(err.message, "attn"); }
      finally { saving = button.disabled = false; }
    }

    dialog.addEventListener("click", (event) => {
      if (event.target === dialog) { dialog.close(); return; }
      const button = event.target.closest("button");
      if (!button) return;
      const tab = button.dataset.wbAddSource;
      if (tab && !saving) {
        if (tab === "web") {
          const carryEdits = globalThis.duomuSheetGuard?.holdSheetEdits(dialog);
          dialog.close();
          editWeb(group.value, true);
          carryEdits?.($("#wb-edit"));
        }
        else { source = tab; render(); }
      }
      else if (button.dataset.wbPin || button.dataset.wbPinLink) void pin(button);
    });

    function refreshLang() {
      if (!dialog.open) return;
      const prev = group.value;
      const cfg = config();
      if (cfg) {
        group.innerHTML = `<option value="">${tx("wb.defaultGroup", "默认分组")}</option>` +
          cfg.groups.map((g) => `<option value="${esc(g.id)}">${esc(globalThis.DuomuI18n?.localizeWbGroupTitle?.(g) || g.title)}</option>`).join("");
        group.value = prev;
      }
      render();
    }

    return { open, close() { if (dialog.open) dialog.close(); }, refreshLang };
  }

  window.duomuWorkbenchAdd = { mount };
})();
