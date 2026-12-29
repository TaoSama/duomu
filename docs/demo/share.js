(() => {
  "use strict";
  const tx = (k, zh, v) => globalThis.DuomuI18n ? globalThis.DuomuI18n.t(k, v, zh)
    : v ? zh.replace(/\{(\w+)\}/g, (_, m) => v[m] ?? "") : zh;

  const path = "#/share?";
  const request = (hash) => hash.startsWith(path) ? new URLSearchParams(hash.slice(path.length)) : null;
  const undoPosition = (text, expected, appended) => {
    if (text.startsWith(appended, expected)) return expected;
    const at = text.indexOf(appended);
    return at >= 0 && at === text.lastIndexOf(appended) ? at : -1;
  };

  function createPicker({ dialog, esc, ico, fmtSize, groups, renderRow, groupTitle, recent, defaultTarget, openTarget, leave, toast, draftSession }) {
    const storage = duomuShareStorage;
    const $ = (id) => document.getElementById("share-" + id);
    const search = $("search"), list = $("list"), go = $("go"), dest = $("dest");
    const images = new Map();
    const radio = '<span class="sh-radio" aria-hidden="true"><svg viewBox="0 0 24 24"><path d="M5 12.5l4.5 4.5L19 7.5"/></svg></span>';
    const link = '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M10 14a4.5 4.5 0 0 0 6.4 0l3-3a4.5 4.5 0 0 0-6.4-6.4l-1 1M14 10a4.5 4.5 0 0 0-6.4 0l-3 3a4.5 4.5 0 0 0 6.4 6.4l1-1"/></svg>';
    let id, parcel, selected = "", authorized, loggingIn, timer, committing, blocked;

    // Signed in, only this account's shares; before that the form says one waits.
    async function readShare(key, consume = false) {
      if (!authorized) return storage.getShare(key, consume);
      const session = await draftSession();
      return session == null ? null : storage.getShare(key, consume, session);
    }

    function drawItems() {
      const items = parcel.items;
      $("note").innerHTML = items.length ? tx("share.note", "分享了 {n} 项。选一个会话，材料会<b>接在它的草稿后面</b>，不会自动发出。", { n: items.length }) : esc(tx("share.noteEmpty", "分享的东西都移掉了。"));
      $("gate-note").textContent = items.length ? tx("share.gateNote", "分享的 {n} 项先留在这台设备上。登录后回到这里选会话，30 分钟内不用重新分享。", { n: items.length }) : "";
      dialog.querySelector('[data-share="login"]').disabled = !items.length;
      $("items").hidden = !items.length;
      $("items").innerHTML = items.map((it, i) => {
        if (it.kind === "image" && it.file && !images.has(it)) images.set(it, URL.createObjectURL(it.file));
        const thumb = images.has(it) ? `<img alt="" src="${images.get(it)}">` : it.kind === "pdf" ? "PDF" : it.kind === "link" ? link : ico("file-text");
        const label = it.name || (it.kind === "link" ? it.text.replace(/^https?:\/\//i, "") : it.text);
        const type = {
          image: /^screenshot|^截屏|^截图/i.test(it.name) ? tx("share.type.screenshot", "截图") : tx("share.type.image", "图片"),
          pdf: "PDF",
          link: tx("share.type.link", "链接"),
          text: tx("share.type.text", "文本"),
          file: tx("share.type.file", "文件"),
        }[it.kind];
        const meta = it.big ? tx("share.overLimit", "{size} · 超过 {max} MB", { size: fmtSize(it.size), max: storage.MAX_MB }) : [type, it.file && fmtSize(it.size)].filter(Boolean).join(" · ");
        return `<div class="sh-it${it.big ? " bad" : ""}" title="${esc(label)}">
          <span class="th ${it.kind}">${thumb}</span><span class="sh-item-label"><div class="nm">${esc(label)}</div><div class="mt">${esc(meta)}</div></span>
          <button type="button" data-share-remove="${i}" aria-label="${esc(tx("share.removeItem", "移除 {label}", { label }))}" title="${esc(tx("share.removeTitle", "不放这一项"))}">×</button></div>`;
      }).join("");
    }

    const matching = (haystack, needle) => haystack.toLowerCase().includes(needle.toLowerCase());
    const highlight = (name, q) => {
      const i = q ? name.toLowerCase().indexOf(q.toLowerCase()) : -1;
      return i < 0 ? esc(name) : esc(name.slice(0, i)) + "<mark>" + esc(name.slice(i, i + q.length)) + "</mark>" + esc(name.slice(i + q.length));
    };
    const reason = (row) => {
      if (!row.offline) return "";
      return tx("share.computerOffline", "{name} 离线", { name: row.computer }) + (parcel.items.some((it) => it.file) ? tx("share.noAttachOffline", " · 附件传不过去") : "");
    };
    function drawList() {
      if (!dialog.open || !parcel || !authorized) return;
      const sections = groups(), all = sections.flatMap((g) => g.rows), q = search.value.trim();
      const found = all.find((r) => r.href === selected);
      const rowHTML = (row, same = false) => {
        const off = reason(row);
        const sub = off || (same ? [row.kind, row.computer, row.displayDir].filter(Boolean).join(" · ") : row.presentation?.sub ?? row.sub);
        const choices = (row.draft.text ? `<span class="sh-tag draft">${esc(tx("share.hasDraft", "草稿里有字"))}</span>` : "")
          + (same ? `<span class="sh-tag same">${esc(tx("share.sameName", "同名"))}</span>` : "") + (off ? "" : radio);
        const end = choices ? `<span class="item-end sh-choice">${choices}</span>` : "";
        return renderRow(row, { selected: row === found, unavailable: !!off, same, nameHTML: highlight(row.name, q), sub, end });
      };
      const section = (group, rows, count, icon) => `<section class="group${group.project ? " proj" : ""}">
        <div class="group-label"${group.title ? ` title="${esc(group.title)}"` : ""}>${groupTitle(group, count, icon)}</div>
        <ul class="list${group.key === "attn" ? " attn" : ""}">${rows.map((row) => `<li>${row}</li>`).join("")}</ul>
      </section>`;
      let html = "";
      if (q) {
        const hits = all.filter((r) => matching([r.name, r.kind, r.computer, r.cwd, r.project].join(" "), q));
        const counts = new Map();
        for (const r of hits) counts.set(r.name, (counts.get(r.name) || 0) + 1);
        html = hits.length ? section({ label: tx("share.resultsCount", "{n} 个结果", { n: hits.length }) }, hits.map((r) => rowHTML(r, counts.get(r.name) > 1)))
          : `<p class="empty">${esc(tx("share.noMatches", "没有叫「{q}」的会话。换个词，或按电脑、项目名找。", { q }))}</p>`;
      } else {
        const first = all.find((r) => r.href === defaultTarget);
        const recentHref = recent();
        const last = recentHref === defaultTarget ? null : all.find((r) => r.href === recentHref);
        if (first) html += rowHTML(first);
        if (last) html += section({ label: tx("share.justOpened", "刚才打开") }, [rowHTML(last)], "", ico("clock", "gico"));
        for (const g of sections) {
          const rows = g.rows.filter((r) => r !== first && r !== last);
          if (rows.length) html += section(g, rows.map((r) => rowHTML(r)), rows.length);
        }
        html ||= `<p class="empty">${esc(tx("share.noTargets", "没有可放进草稿的会话。"))}</p>`;
      }
      if (list._shareHTML !== html) {
        const focused = document.activeElement?.dataset.shareTarget;
        list.innerHTML = list._shareHTML = html;
        if (focused) [...list.querySelectorAll("[data-share-target]")].find((b) => b.dataset.shareTarget === focused)?.focus({ preventScroll: true });
      }

      const count = parcel.items.filter((it) => !it.big).length;
      const big = parcel.items.length - count;
      go.disabled = !!committing || !found || !!reason(found) || !count;
      go.textContent = big && count ? tx("share.submitCount", "放进草稿（{n} 项）", { n: count }) : tx("share.submit", "放进草稿");
      const warn = (text) => `<span class="warn"> · ${esc(text)}</span>`;
      const unavailable = blocked && all.find((row) => row.href === blocked);
      dest.innerHTML = unavailable && reason(unavailable) ? esc(reason(unavailable)) : found
        ? `<b>${esc(tx("share.destInto", "放进「{name}」", { name: found.name }))}</b><span class="mono">${esc([found.kind, found.computer, found.displayDir].filter(Boolean).join(" · "))}</span>${reason(found) ? esc(reason(found)) : esc(found.draft.any ? tx("share.destAppend", "接在已有草稿后面") : tx("share.destEmpty", "这个会话的草稿是空的"))}${big ? warn(tx("share.destSkip", "跳过 {n} 项", { n: big })) : ""}`
        : count ? esc(tx("share.destNone", "还没选会话")) + (big ? warn(tx("share.destOver", "{n} 项超过 {max} MB", { n: big, max: storage.MAX_MB })) : "") : esc(tx("share.destNothing", "没有能放进草稿的内容"));
    }

    function draw() {
      if (!parcel || authorized == null || (!authorized && loggingIn)) return;
      $("gate").hidden = authorized;
      $("main").hidden = $("foot").hidden = !authorized;
      if (!dialog.open) dialog.showModal();
      drawItems();
      drawList();
    }

    function reset() {
      clearTimeout(timer);
      if (dialog.open) dialog.close();
      for (const url of images.values()) URL.revokeObjectURL(url);
      images.clear();
      $("items").replaceChildren();
      id = parcel = null;
      loggingIn = blocked = selected = search.value = "";
    }
    function remove(key) {
      return storage.deleteShare(key).catch((err) => console.warn("removing pending share:", err));
    }
    function close(message, kind) {
      const key = id;
      reset();
      if (key) void remove(key);
      leave();
      if (message) toast(message, kind);
    }
    const cancel = () => close(tx("share.cancelled", "已取消，分享的东西没有放进任何草稿"));
    const expired = () => close(tx("share.expired", "这次分享已过期，请重新分享"), "attn");

    async function sync(hash) {
      const incoming = request(hash), key = incoming?.get("id");
      if (!incoming) {
        if (id) {
          const previous = id;
          reset();
          void remove(previous);
          toast(tx("share.cancelled", "已取消，分享的东西没有放进任何草稿"));
        }
        return;
      }
      if (authorized == null) return;
      if (!key) { close(tx("share.receiveErr", "没能接收分享，请重新分享"), "attn"); return; }
      if (key === id) { draw(); return; }
      if (id) void remove(id);
      reset();
      id = key;
      selected = defaultTarget;
      try {
        const record = await readShare(key);
        if (key !== id) return;
        if (!record) { expired(); return; }
        parcel = record;
        timer = setTimeout(expired, record.expires - Date.now());
        draw();
      } catch (err) {
        console.warn("reading pending share:", err);
        if (key === id) close(tx("share.readErr", "没能读取分享，请重新分享"), "attn");
      }
    }

    async function commit() {
      if (committing || go.disabled) return;
      const key = id;
      const target = groups().flatMap((g) => g.rows).find((row) => row.href === selected);
      if (!target || reason(target)) { drawList(); return; }
      committing = true;
      drawList();
      try {
        if (!await readShare(key, true)) { if (id === key) expired(); return; }
        if (id !== key) return;
        const items = parcel.items.filter((it) => !it.big);
        const text = items.filter((it) => it.text).map((it) => it.text).join("\n\n");
        const files = items.filter((it) => it.file).map((it) => it.file);
        reset();
        const { saved, undo } = await openTarget(target, text, files);
        await saved;
        toast(tx("share.addedToast", "已放进「{name}」的草稿，点发送才会发出", { name: target.name }), "", { action: { label: tx("ctx.undo", "撤销"), onClick: async () => {
          if (await undo()) toast(tx("share.undone", "已撤销"));
        } } });
      } catch (err) {
        console.warn("adding share to draft:", err);
        close(tx("share.addFailed", "没能放进草稿，请重新分享"), "attn");
      } finally {
        committing = false;
        drawList();
      }
    }

    search.addEventListener("input", () => { blocked = ""; list.scrollTop = 0; drawList(); });
    dialog.addEventListener("cancel", (e) => { e.preventDefault(); if (!committing) cancel(); });
    dialog.addEventListener("pointerdown", (e) => {
      if (e.target !== dialog) return;
      const { top, right, bottom, left } = dialog.getBoundingClientRect();
      if ((e.clientX < left || e.clientX > right || e.clientY < top || e.clientY > bottom) && !committing) cancel();
    });
    dialog.addEventListener("click", (e) => {
      if (committing) return;
      const rm = e.target.closest("[data-share-remove]");
      const b = e.target.closest("[data-share-target]");
      const action = e.target.closest("[data-share]")?.dataset.share;
      if (rm) {
        const [it] = parcel.items.splice(+rm.dataset.shareRemove, 1);
        if (images.has(it)) { URL.revokeObjectURL(images.get(it)); images.delete(it); }
        storage.updateShare(id, parcel).catch((err) => console.warn("saving share selection:", err));
        drawItems(); drawList();
      } else if (b) {
        if (b.getAttribute("aria-disabled") === "true") { selected = ""; blocked = b.dataset.shareTarget; }
        else { selected = b.dataset.shareTarget; blocked = ""; }
        drawList();
      } else if (action === "cancel") cancel();
      else if (action === "go") void commit();
      else if (action === "login" && parcel.items.length) {
        loggingIn = true;
        dialog.close();
        document.getElementById("login-token").focus();
      }
    });

    return {
      sync,
      auth(ok) { authorized = ok; void sync(location.hash); },
      refresh: drawList,
      clear() { if (request(location.hash)) close(); else reset(); },
    };
  }
  globalThis.duomuShare = { request, createPicker, undoPosition };
})();
