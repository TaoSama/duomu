collieApp.register(function* (shared) {
  "use strict";
  yield {
    get renderKBDetail() { return renderKBDetail; },
    get clearKBDetail() { return clearKBDetail; },
    get openKBTrash() { return openTrash; },
    get kbAskCollie() { return askCollie; },
  };

  const { esc, ico } = shared;
  const h = () => shared.kbHelpers;
  let delegated = false;
  let detailSeq = 0;
  const titleCache = new Map();

  function clearKBDetail() {
    detailSeq++;
    titleCache.clear();
  }

  async function loadDetail(id) {
    const detail = h().state.detail;
    if (detail.has(id)) return detail.get(id);
    const [data, summaryRes] = await Promise.all([
      h().api.detail(id),
      h().api.summary(id).catch(() => ({ summary: "" })),
    ]);
    const bundle = {
      entry: data.entry || {},
      provenance: withSendTimes(data.provenance),
      links: data.links || [],
      summary: summaryRes.summary || "",
      notes: data.notes || "",
    };
    if (detail === h().state.detail) {
      detail.set(id, bundle);
      titleCache.set(id, bundle.entry.title || id);
    }
    return bundle;
  }

  async function resolveTitle(id) {
    if (titleCache.has(id)) return titleCache.get(id);
    const local = h().state.entries.find((e) => e.object_id === id);
    if (local) { titleCache.set(id, local.title || id); return local.title || id; }
    const detail = h().state.detail;
    try {
      const data = await h().api.detail(id);
      const title = data.entry?.title || id;
      if (detail === h().state.detail) titleCache.set(id, title);
      return title;
    } catch {
      return id;
    }
  }

  // Go writes an unknown send time as year 1; such a line has no time to show.
  function withSendTimes(provenance) {
    for (const p of provenance || []) {
      if (p.msg && !(Date.parse(p.msg.at) > 0)) delete p.msg.at;
    }
    return provenance || [];
  }

  // A provenance row names an inbox conversation; draw it with the inbox's own
  // avatar, name and link. Without a stored conversation only the channel is
  // known, and the row stays unlinked instead of guessing a target.
  function sourceConv(p) {
    if (p.conv) return p.conv;
    const ext = p.source?.startsWith("ext:") ? p.source.slice(4) : "";
    return ext ? { ext, kind: "group" } : null;
  }

  function sourcePreview(c, m) {
    if (!m) return "";
    const text = c?.ext === "larkx" ? collieInboxLarkRender.summary(m) : shared.normMsg(m.text);
    const sender = m.mine ? h().tt("inbox.you", "你") : m.sender_name || "";
    return text && sender ? sender + "：" + text : text;
  }

  // A workbench snapshot points back to its module with the workbench's own
  // icon, title and link; a module since removed keeps a readable label.
  function moduleRowHTML(p, q) {
    const m = p.module;
    const name = m?.title || h().sourceLabel(p.source);
    const href = m ? collieWorkbench.moduleHref(m) : "";
    const tag = href ? "a" : "div";
    return `<${tag} class="kb-src-row"${href ? ` href="${esc(href)}"` : ""}>
      <span class="inbox-ava wb-ico wb-module-icon">${m ? collieWorkbench.moduleIcon(m, esc) : ico("layout-dashboard")}</span>
      <div class="kb-src-body"><div class="kb-src-head"><span class="kb-src-name">${h().highlight(name, q)}</span></div>
        ${m ? `<div class="kb-src-ref">${esc(h().sourceLabel(p.source))}</div>` : ""}</div>
    </${tag}>`;
  }

  function sourceRowHTML(p, q) {
    if (p.source?.startsWith("wb:")) return moduleRowHTML(p, q);
    const c = sourceConv(p);
    const channel = h().sourceLabel(p.source);
    const m = p.msg;
    const name = c?.name || c?.chat || channel || "—";
    const preview = sourcePreview(c, m);
    const href = c?.id ? shared.inboxPendingHref(c) : "";
    const tag = href ? "a" : "div";
    return `<${tag} class="kb-src-row"${href ? ` href="${esc(href)}"` : ""}>
      ${c ? collieExt.avatar(c, channel) : ico("link")}
      <div class="kb-src-body">
        <div class="kb-src-head"><span class="kb-src-name">${h().highlight(name, q)}</span>
          ${m?.at ? `<time class="inbox-time" title="${esc(shared.fullTime(m.at))}">${esc(collieExt.shortTime(m.at))}</time>` : ""}</div>
        ${preview ? `<div class="kb-src-ref">${h().highlight(preview, q)}</div>` : ""}
      </div>
    </${tag}>`;
  }

  const sourcesCardHTML = (sources, q) => sources.map((p) => sourceRowHTML(p, q)).join("");

  // The archived lines as the inbox thread draws them, conversation by
  // conversation in archive order.
  function materialMessagesHTML(sources) {
    const groups = [];
    for (const p of sources) {
      const c = p.msg && sourceConv(p);
      if (!c) continue;
      const last = groups.at(-1);
      if (last?.ref === p.ref) last.msgs.push(p.msg);
      else groups.push({ ref: p.ref, c, msgs: [p.msg] });
    }
    if (!groups.length) return "";
    return `<ul class="conv-msgs kb-material-msgs">${groups.map((g) => collieExt.archivedMessagesHTML(g.c, g.msgs)).join("")}</ul>`;
  }

  function askDraftText(title, summary) {
    const t = h().tt;
    const head = t("kb.askDraftTitle", "请参考知识库档案「{title}」：", { title });
    if (summary) return head + "\n\n" + summary.slice(0, 800);
    return head + "\n" + t("kb.askDraftTail", "结合它回答我接下来的问题。");
  }

  // Leave the archive with its summary prefilled into the main chat draft.
  async function askCollie(bundle) {
    const st = h().state;
    const t = h().tt;
    const entry = bundle?.entry || {};
    const title = h().entryDisplayTitle(entry, bundle?.provenance) || st.selectedId || "";
    shared.replaceHash?.("#/collie");
    shared.route?.();
    if (shared.loadTargetDefault) {
      try { await shared.loadTargetDefault(); } catch { /* the composer can still be opened lazily */ }
    }
    const target = shared.mainChatTarget?.();
    try {
      if (target?.form?._appendShare) await target.form._appendShare(askDraftText(title, bundle?.summary || ""), [], target.node);
    } catch (err) {
      shared.toast?.(err.message, "attn");
      return;
    }
    shared.toast?.(t("kb.askCarried", "已带上「{title}」摘要转到「和 Collie 对话」", { title }));
  }

  function renderOffline(q) {
    const col = shared.$("#kb-detail-col");
    if (!col) return;
    col.innerHTML = `<div class="kb-detail-bar"><span class="kb-detail-kind">${esc(h().tt("kb.detailEmpty", "档案详情"))}</span></div>
      <div class="kb-empty" style="flex:1"><div class="kb-empty-ico">${ico("library")}</div>
      <h3>${esc(h().tt("kb.detailEmpty", "暂无可预览档案"))}</h3><p>${esc(h().tt("kb.detailEmptyDesc", "选择任意档案查看摘要、来源与关联。"))}</p></div>`;
  }

  async function renderKBDetail(id, q = "") {
    const seq = ++detailSeq;
    const col = shared.$("#kb-detail-col");
    if (!col) return;
    if (!id) return renderOffline(q);
    // Error panels also carry navigation, so bind before the first await.
    bindDelegated();
    // The previous archive stays visible until the new one is ready. Disable
    // actions tied to the rendered entry, but keep navigation back to the list.
    const sameId = col._kbId === id;
    const active = document.activeElement;
    let focusSel = "";
    if (sameId && active && col.contains?.(active)) {
      const ds = active.dataset || {};
      if (ds.kbVisibility) focusSel = `[data-kb-visibility="${CSS.escape(ds.kbVisibility)}"]`;
      else if (ds.kbUnlink) focusSel = `[data-kb-unlink="${CSS.escape(ds.kbUnlink)}"]`;
      else if (ds.kbReallow) focusSel = `[data-kb-reallow="${CSS.escape(ds.kbReallow)}"]`;
      else if (active.hasAttribute?.("data-kb-more")) focusSel = "[data-kb-more]";
      else if (active.hasAttribute?.("data-kb-ask")) focusSel = "[data-kb-ask]";
    }
    col.querySelectorAll?.("[data-kb-unlink],[data-kb-reallow],[data-kb-visibility],[data-kb-promote],[data-kb-more],[data-kb-ask]")
      .forEach((b) => { b.disabled = true; });
    let bundle;
    try {
      bundle = await loadDetail(id);
      if (seq !== detailSeq) return;
    } catch (err) {
      if (seq !== detailSeq) return;
      col.innerHTML = `<div class="kb-detail-bar">
        <button type="button" class="icon-btn back-btn" data-kb-back aria-label="${esc(h().tt("kb.backToList", "返回列表"))}" title="${esc(h().tt("kb.backToList", "返回列表"))}">${ico("chevron-left")}</button>
        <span class="kb-detail-kind">${esc(h().tt("kb.detailEmpty", "档案详情"))}</span></div>
        <div class="kb-empty" style="flex:1"><div class="kb-empty-ico">${ico("circle-alert")}</div>
        <h3>${esc(h().tt("kb.loadFailedTitle", "加载失败"))}</h3><p>${esc(err.message)}</p></div>`;
      return;
    }
    const e = bundle.entry;
    const t = h().tt;
    const isRaw = h().isRawKind(e.kind);
    const activeLinks = bundle.links.filter((l) => l.state !== "excluded");
    const excludedLinks = bundle.links.filter((l) => l.state === "excluded");
    const linksHTML = await renderLinks(activeLinks, false, id, q);
    if (seq !== detailSeq) return;
    const excludedHTML = await renderLinks(excludedLinks, true, id, q);
    if (seq !== detailSeq) return;
    const sources = bundle.provenance;
    const materialMessages = isRaw ? materialMessagesHTML(sources) : "";
    const prevScroll = sameId ? (col.querySelector?.(".kb-detail-scroll")?.scrollTop || 0) : 0;
    col._kbId = id;

    col.innerHTML = `
      <div class="kb-detail-bar">
        <button type="button" class="icon-btn back-btn" data-kb-back aria-label="${esc(t("kb.backToList", "返回列表"))}" title="${esc(t("kb.backToList", "返回列表"))}">${ico("chevron-left")}</button>
        <span class="kb-detail-kind">${esc(h().kindLabel(e.kind))}</span>
        <button type="button" class="icon-btn" data-kb-more aria-label="${esc(t("kb.more", "更多操作"))}" title="${esc(t("kb.more", "更多操作"))}">${ico("ellipsis")}</button>
      </div>
      <div class="kb-detail-scroll"><div class="kb-detail-inner">
        <div class="kb-d-head">
          ${shared.kbTileHTML({ ...e, kind: e.kind }, "lg")}
          <div style="flex:1;min-width:0">
            <h1 class="kb-d-title">${esc(h().entryDisplayTitle(e, bundle.provenance))}</h1>
            <div class="kb-d-pills">
              ${e.pinned ? `<span class="kb-badge">${esc(t("kb.pinnedFlag", "重点"))}</span>` : ""}
              ${isRaw
                ? `<span class="pill plain">${ico("lock")} ${esc(t("kb.privateOnly", "仅自己"))} · ${esc(h().kindLabel(e.kind))}</span>`
                : `<span class="pill plain">${e.private ? ico("lock") + " " + esc(t("kb.privateOnly", "仅自己")) : ico("globe") + " " + esc(t("kb.makePublic", "公开到索引"))}</span>`}
              ${e.status === "fading" ? `<span class="pill attn">${esc(t("kb.staleFlag", "久未用"))}</span>` : ""}
              <span class="pill plain">${esc(h().kbAgo(e.updated_at))}</span>
            </div>
          </div>
        </div>
        <div class="kb-d-actions">
          <button type="button" class="btn primary small" data-kb-ask>${ico("bot")}<span>${esc(t("kb.askCollie", "问 Collie"))}</span></button>
          ${isRaw
            ? `<button type="button" class="btn small" data-kb-promote="${esc(e.object_id)}">${ico("lightbulb")}<span>${esc(t("kb.promote", "提炼为档案…"))}</span></button>`
            : `<button type="button" class="btn small" data-kb-visibility="${esc(e.object_id)}" data-private="${e.private ? "false" : "true"}">${e.private ? ico("globe") : ico("lock")}<span>${e.private ? esc(t("kb.makePublic", "公开到索引")) : esc(t("kb.makePrivate", "设为仅自己"))}</span></button>`}
        </div>
        ${isRaw ? `<div class="kb-notice">${ico("lock")}<span>${esc(t("kb.rawNotice", "原始材料默认仅自己可见。"))}</span></div>` : ""}
        ${bundle.summary ? `<div class="kb-mem-h"><span>${esc(t("kb.sectionSummary", "档案摘要"))}</span></div>
          <div class="card"><div class="kb-prose">${h().renderMarkdown(bundle.summary)}</div></div>` : ""}
        ${bundle.notes ? `<div class="kb-mem-h"><span>${esc(t("kb.sectionNotes", "笔记"))}</span></div>
          <div class="card"><div class="kb-prose kb-material-text">${esc(bundle.notes)}</div></div>` : ""}
        ${isRaw ? `<details class="kb-material"${materialMessages ? ` data-loaded="true"` : ""}>
          <summary>${esc(t("kb.archivedMaterial", "原始档案摘录"))}</summary>
          ${materialMessages || `<div class="kb-material-text"></div>`}
        </details>` : ""}
        ${sources.length ? `<div class="kb-mem-h"><span>${esc(t("kb.sectionSources", "来源"))}<span class="muted">${sources.length}</span></span></div>
          <div class="card" data-kb-sources>${sourcesCardHTML(sources, q)}</div>` : ""}
        ${linksHTML ? `<div class="kb-mem-h"><span>${esc(t("kb.sectionLinks", "来源与关联"))}<span class="muted">${activeLinks.length}</span></span></div><div class="card">${linksHTML}</div>` : ""}
        ${excludedHTML ? `<div class="kb-mem-h"><span>${esc(t("kb.sectionExcluded", "已移除的关联"))}<span class="muted">${excludedLinks.length}</span></span></div><div class="card">${excludedHTML}</div>` : ""}
      </div></div>`;
    if (sameId && prevScroll) {
      const scroller = col.querySelector?.(".kb-detail-scroll");
      if (scroller) scroller.scrollTop = prevScroll;
    }
    if (focusSel) col.querySelector?.(focusSel)?.focus?.({ preventScroll: true });
    const material = col.querySelector?.("details.kb-material");
    material?.addEventListener("toggle", async () => {
      if (!material.open) return;
      if (bundle.provenance.some((p) => p.recoverable)) void recoverOriginals(id, bundle, material, seq, q);
      if (material.dataset.loaded) return;
      material.dataset.loaded = "true";
      const text = material.querySelector(".kb-material-text");
      const snapshot = sources.some((p) => p.module);
      try {
        const body = (await h().api.material(id)).material;
        // A workbench snapshot is the Markdown its module feeds to agents.
        if (body && snapshot) { text.className = "kb-prose"; text.innerHTML = h().renderMarkdown(body); }
        else text.textContent = body || t("kb.empty", "暂无内容");
      } catch (err) {
        text.textContent = err.message;
        delete material.dataset.loaded;
      }
    });
  }

  // Feishu lines kept only as text are read back once, when the excerpt is
  // first opened, batch by batch; the archived text stays until a matching
  // original arrives.
  async function recoverOriginals(id, bundle, material, seq, q) {
    if (bundle.recovering) return;
    bundle.recovering = true;
    let recovered = 0, after = "";
    try {
      do {
        const res = await h().api.recoverSources(id, after);
        if (res.recovered) { recovered += res.recovered; bundle.provenance = withSendTimes(res.provenance); }
        after = res.next || "";
      } while (after);
    } catch {
      // A failed read leaves the archived text on screen, as designed.
    } finally {
      bundle.recovering = false;
      for (const p of bundle.provenance) p.recoverable = false;
    }
    if (!recovered || seq !== detailSeq) return;
    const list = material.querySelector(".kb-material-msgs");
    if (list) list.outerHTML = materialMessagesHTML(bundle.provenance);
    const card = shared.$("#kb-detail-col")?.querySelector("[data-kb-sources]");
    if (card) card.innerHTML = sourcesCardHTML(bundle.provenance, q);
  }

  async function renderLinks(links, excluded, currentID, q) {
    if (!links.length) return "";
    const rows = await Promise.all(links.map(async (l) => {
      const title = await resolveTitle(l.to);
      const kind = h().state.entries.find((e) => e.object_id === l.to)?.kind || "topic";
      if (excluded) {
        return `<div class="kb-rel-row" style="padding:8px 14px;gap:10px">
          ${shared.kbTileHTML({ kind, title }, "sm")}
          <span class="kb-rel-info"><div class="kb-rel-name muted">${esc(title)}</div><div class="kb-rel-sub">${esc(h().tt("kb.excludedHint", "自动整理不会再重新建立这条关联"))}</div></span>
          <button type="button" class="btn small" data-kb-reallow="${esc(l.to)}" data-kb-from="${esc(currentID)}" data-relation="${esc(l.relation)}">${esc(h().tt("kb.reallow", "重新允许"))}</button>
        </div>`;
      }
      return `<div class="kb-rel-row">
        <button type="button" class="kb-rel-open" data-kb-open-link="${esc(l.to)}">
          ${shared.kbTileHTML({ kind, title }, "sm")}
          <span class="kb-rel-info"><div class="kb-rel-name">${h().highlight(title, q)}</div><div class="kb-rel-sub">${esc(h().kindLabel(kind))}</div></span>
          ${ico("chevron-right")}
        </button>
        <button type="button" class="icon-btn kb-rel-rm" data-kb-unlink="${esc(l.to)}" data-kb-from="${esc(currentID)}" data-relation="${esc(l.relation)}" title="${esc(h().tt("kb.unlink", "解除关联"))}" aria-label="${esc(h().tt("kb.unlink", "解除关联"))}">${ico("x")}</button>
      </div>`;
    }));
    return rows.join("");
  }

  function openMore(anchor, entry) {
    const rect = anchor.getBoundingClientRect();
    const menu = document.createElement("div");
    menu.className = "menu kb-more-menu";
    menu.style.position = "fixed";
    menu.style.top = Math.min(rect.bottom + 6, innerHeight - 120) + "px";
    menu.style.left = Math.max(12, Math.min(rect.left - 150, innerWidth - 220)) + "px";
    menu.innerHTML = `
      <button type="button" data-kb-menu-map>${ico("network")}<span>${esc(h().tt("kb.openInMap", "在知识导图中查看"))}</span></button>
      <button type="button" class="danger" data-kb-menu-delete>${ico("trash-2")}<span>${esc(h().tt("kb.moveToTrash", "移入回收站…"))}</span></button>`;
    document.body.append(menu);
    const close = () => menu.remove();
    setTimeout(() => {
      document.addEventListener("click", function away(ev) {
        if (!menu.contains(ev.target)) { close(); document.removeEventListener("click", away); }
      });
    }, 0);
    menu.addEventListener("keydown", (ev) => { if (ev.key === "Escape") close(); });
    menu.querySelector("[data-kb-menu-map]").addEventListener("click", () => {
      close();
      h().state.map.mode = entry.kind === "topic" ? "topics" : "tree";
      h().state.map.selected = entry.object_id;
      void shared.kbNavigate?.("#/auto/kb/map");
    });
    menu.querySelector("[data-kb-menu-delete]").addEventListener("click", () => { close(); void confirmDelete(entry); });
  }

  function openPromote(source) {
    let targetKind = "topic";
    const t = h().tt;
    const dlg = h().openSheet("kb-promote-dialog", `
      <div class="sheet-head"><h3>${esc(t("kb.promoteTitle", "提炼为结构化档案"))}</h3>
        <button type="button" class="icon-btn" data-kb-sheet-close aria-label="${esc(t("kb.close", "关闭"))}">${ico("x")}</button></div>
      <div class="sheet-body">
        <p class="muted" style="margin:0;font-size:var(--fs-meta)">${esc(t("kb.promoteSource", "来源：{title}", { title: source.title || source.object_id }))}</p>
        <div class="kb-field"><label>${esc(t("kb.promoteTarget", "目标类型"))}</label>
          <div class="seg" role="tablist" aria-label="${esc(t("kb.promoteTarget", "目标类型"))}">
            <button type="button" class="on" data-promote-kind="topic">${esc(t("kb.promoteTopic", "知识主题"))}</button>
            <button type="button" data-promote-kind="project">${esc(t("kb.promoteProject", "项目"))}</button>
            <button type="button" data-promote-kind="person">${esc(t("kb.promotePerson", "人物"))}</button>
          </div></div>
        <div class="kb-field"><label for="kb-promote-title">${esc(t("kb.promoteArchiveTitle", "派生档案标题"))}</label>
          <input type="text" id="kb-promote-title" value="${esc(source.title || "")}"></div>
      </div>
      <div class="sheet-foot"><button type="button" class="btn small ghost" data-kb-sheet-close>${esc(t("kb.close", "关闭"))}</button>
        <button type="button" class="btn small primary" id="kb-promote-go">${esc(t("kb.promoteGo", "生成档案"))}</button></div>`);
    dlg.querySelectorAll("[data-promote-kind]").forEach((b) => b.addEventListener("click", () => {
      targetKind = b.dataset.promoteKind;
      dlg.querySelectorAll("[data-promote-kind]").forEach((x) => x.classList.toggle("on", x === b));
    }));
    dlg.querySelector("#kb-promote-go").addEventListener("click", async () => {
      const title = dlg.querySelector("#kb-promote-title").value.trim();
      try {
        const data = await h().api.promote(source.object_id, targetKind, title);
        h().state.detail.clear();
        h().state.entriesLoaded = false;
        dlg.close();
        shared.toast?.(t("kb.promoted", "已生成派生档案，默认仅自己可见"));
        await shared.refreshKBEntries();
        await shared.refreshKBListAfterMutation?.();
        if (data?.entry?.object_id) {
          h().state.selectedId = data.entry.object_id;
          h().state.mobileDetail = true;
          await renderKBDetail(data.entry.object_id, "");
        }
      } catch (err) {
        shared.toast?.(err.message, "attn");
      }
    });
  }

  async function confirmDelete(entry) {
    const t = h().tt;
    const ok = await shared.ask?.({
      title: t("kb.deleteTitle", "移入回收站？"),
      text: t("kb.deleteText", "关联的原始会话、文档与人物均会保留。", { title: entry.title || entry.object_id }),
      ok: t("kb.deleteOk", "移入回收站"),
      warn: true,
    });
    if (!ok) return;
    try {
      await h().api.moveToTrash(entry.object_id);
      h().state.detail.delete(entry.object_id);
      h().state.entriesLoaded = false;
      // The selected archive is gone: allow refresh to settle on a neighbor,
      // then re-run an active search so the trashed row leaves the result list.
      await shared.refreshKBEntries();
      await shared.refreshKBListAfterMutation?.();
      shared.toast?.(t("kb.trashedToast", "已移入回收站", { title: entry.title || entry.object_id }), "", {
        action: { label: t("kb.undo", "撤销"), onClick: async () => {
          await h().api.restore(entry.object_id);
          h().state.entriesLoaded = false;
          await shared.refreshKBEntries({ preserveSelection: true });
          await shared.refreshKBListAfterMutation?.();
          shared.toast?.(t("kb.undone", "已恢复", { title: entry.title || entry.object_id }));
        } },
      });
      const next = h().state.selectedId;
      await renderKBDetail(next, "");
    } catch (err) {
      shared.toast?.(err.message, "attn");
    }
  }

  async function openTrash() {
    const detail = h().state.detail;
    const t = h().tt;
    let items = [];
    try {
      const data = await h().api.trash();
      if (detail !== h().state.detail) return;
      items = data.entries || [];
    } catch (err) {
      shared.toast?.(err.message, "attn");
      return;
    }
    const rows = items.map((it) => `<div class="kb-trash-row">
      ${shared.kbTileHTML(it, "sm")}
      <div style="flex:1;min-width:0">
        <div style="font-size:var(--fs-meta);font-weight:var(--fw-medium);overflow:hidden;text-overflow:ellipsis;white-space:nowrap">${esc(it.title || it.object_id)}</div>
        <div class="muted" style="font-size:var(--fs-small)">${esc(h().kindLabel(it.kind))} · ${esc(h().kbAgo(it.deleted_at || it.updated_at))}</div>
      </div>
      <button type="button" class="btn small" data-kb-restore="${esc(it.object_id)}">${esc(t("kb.restore", "恢复"))}</button>
    </div>`).join("");
    h().openSheet("kb-trash-dialog", `
      <div class="sheet-head"><h3>${esc(t("kb.trashTitle", "回收站（{n}）", { n: items.length }))}</h3>
        <button type="button" class="icon-btn" data-kb-sheet-close aria-label="${esc(t("kb.close", "关闭"))}">${ico("x")}</button></div>
      <div class="sheet-body">
        <p class="muted" style="margin:0 0 10px;font-size:var(--fs-small)">${esc(t("kb.trashHint", "恢复后重新回到档案列表与索引。"))}</p>
        ${items.length ? `<div class="card kb-trash-list">${rows}</div>`
          : `<div class="kb-empty" style="padding:28px 12px"><div class="kb-empty-ico">${ico("trash-2")}</div><h3>${esc(t("kb.trashEmptyTitle", "回收站是空的"))}</h3><p>${esc(t("kb.trashEmptyDesc", "被移除的档案会先留在这里。"))}</p></div>`}
      </div>
      <div class="sheet-foot"><button type="button" class="btn small" data-kb-sheet-close>${esc(t("kb.close", "关闭"))}</button></div>`);
  }

  function bindDelegated() {
    if (delegated) return;
    delegated = true;
    document.addEventListener("click", async (ev) => {
      if (!shared.$("#auto-body.kb-full") && !ev.target.closest?.("dialog.kb-dialog")) return;
      const b = ev.target.closest("button");
      if (!b) return;
      const st = h().state;
      if (b.dataset.kbSheetClose !== undefined) { h().closeSheet(); return; }
      if (b.id === "kb-detail-back" || b.dataset.kbBack !== undefined) {
        st.mobileDetail = false;
        shared.$("#kb-shell")?.classList.remove("mobile-detail");
        return;
      }
      if (b.dataset.kbOpenLink) {
        st.selectedId = b.dataset.kbOpenLink;
        st.mobileDetail = true;
        shared.$("#kb-shell")?.classList.add("mobile-detail");
        await renderKBDetail(st.selectedId, st.query.trim());
        return;
      }
      if (b.dataset.kbRestore) {
        const ok = await shared.ask?.({ title: h().tt("kb.restoreConfirm", "确认恢复这个档案？"), ok: h().tt("kb.restore", "恢复") });
        if (!ok) return;
        b.disabled = true;
        try {
          await h().api.restore(b.dataset.kbRestore);
          h().state.entriesLoaded = false;
          h().closeSheet();
          await shared.refreshKBEntries({ preserveSelection: true });
          await shared.refreshKBListAfterMutation?.();
          shared.toast?.(h().tt("kb.saved", "已恢复"));
        } catch (err) {
          shared.toast?.(err.message, "attn");
          b.disabled = false;
        }
        return;
      }
      if (b.dataset.kbUnlink) {
        const fromID = b.dataset.kbFrom;
        try {
          await h().api.excludeLink(fromID, b.dataset.kbUnlink, b.dataset.relation || "related");
          st.detail.delete(fromID);
          if (st.selectedId === fromID) await renderKBDetail(fromID, st.query.trim());
          shared.toast?.(h().tt("kb.saved", "已保存"));
        } catch (err) { shared.toast?.(err.message, "attn"); }
        return;
      }
      if (b.dataset.kbReallow) {
        const fromID = b.dataset.kbFrom;
        try {
          await h().api.reallowLink(fromID, b.dataset.kbReallow, b.dataset.relation || "related");
          st.detail.delete(fromID);
          if (st.selectedId === fromID) await renderKBDetail(fromID, st.query.trim());
        } catch (err) { shared.toast?.(err.message, "attn"); }
        return;
      }
      if (b.dataset.kbVisibility) {
        b.disabled = true;
        try {
          await h().api.setPrivate(b.dataset.kbVisibility, b.dataset.private === "true");
          st.detail.delete(b.dataset.kbVisibility);
          st.entriesLoaded = false;
          // Keep the archive being edited selected even outside the filter/window.
          await shared.refreshKBEntries({ preserveSelection: true });
          await shared.refreshKBListAfterMutation?.();
          await renderKBDetail(b.dataset.kbVisibility, st.query.trim());
          shared.toast?.(h().tt("kb.saved", "已保存"));
        } catch (err) {
          shared.toast?.(err.message, "attn");
          b.disabled = false;
        }
        return;
      }
      if (b.dataset.kbPromote) {
        const bundle = st.detail.get(b.dataset.kbPromote);
        if (bundle) openPromote(bundle.entry);
        return;
      }
      if (b.dataset.kbAsk !== undefined) {
        await askCollie(st.detail.get(st.selectedId));
        return;
      }
      if (b.dataset.kbMore !== undefined) {
        const bundle = st.detail.get(st.selectedId);
        if (bundle) openMore(b, bundle.entry);
      }
    });
  }
});
