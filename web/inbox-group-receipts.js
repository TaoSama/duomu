// The reading status of one outgoing group message.
(() => {
  const { svg: ico } = window.duomuIcons;
  const tx = (k, zh, vars) => globalThis.DuomuI18n?.t(k, vars, zh) ?? (vars ? String(zh).replace(/\{(\w+)\}/g, (_, n) => vars[n] ?? "") : zh);
  const avatarColors = ["#0f766e", "#7957a8", "#26769a", "#566f9d", "#a35872", "#a66c38"];
  const title = (read, unread) => tx("lark.receiptTitle", "已读 {read} · 未读 {unread}", { read, unread });

  function button(counts) {
    if (!counts) return "";
    const { read, unread } = counts;
    if (!(read + unread > 0)) return "";
    const icon = unread ? '<span class="lark-receipt-ring" aria-hidden="true"></span>' : ico("circle-check");
    return `<button type="button" class="lark-message-receipt lark-group-receipt${read ? " read" : ""}"
      data-lark-readers style="--receipt-progress:${read / (read + unread)}turn"
      aria-label="${title(read, unread)}" data-tip="${title(read, unread)}" aria-haspopup="dialog" aria-expanded="false">${icon}</button>`;
  }

  function bind({ esc, narrow, action, draw }) {
    const panel = document.createElement("dialog");
    panel.className = "lark-inbox-menu lark-receipt-panel";
    panel.setAttribute("aria-labelledby", "lark-receipt-title");
    const closeLbl = esc(tx("common.close", "关闭"));
    panel.innerHTML = `<div class="lark-menu-head"><b id="lark-receipt-title"></b>
      <button type="button" class="icon-btn" aria-label="${closeLbl}" data-tip="${closeLbl}" data-receipt-close>${ico("x")}</button></div>
      <div class="lark-receipt-content"></div>`;
    const heading = panel.querySelector("b"), content = panel.querySelector(".lark-receipt-content");
    document.body.append(panel);

    let active;
    function column(label, members, id, offset = 0) {
      const list = members.map(({ name, avatar }, i) => {
        const image = avatar?.startsWith("/api/inbox/avatar?")
          ? `<img class="inbox-pic" src="${esc(avatar)}" alt="" loading="lazy" decoding="async">` : "";
        const color = avatarColors[(i + offset) % avatarColors.length];
        return `<li><span class="conv-ava" style="--avatar-bg:${color}" aria-hidden="true">${esc([...name][0])}${image}</span><span>${esc(name)}</span></li>`;
      }).join("");
      return `<section aria-labelledby="${id}"><h3 id="${id}">${label} <span>${members.length}</span></h3>
        ${list ? `<ul>${list}</ul>` : `<p>${tx("lark.receiptEmpty", "暂无")}</p>`}</section>`;
    }

    function place() {
      if (!active?.anchor.isConnected || !panel.open || narrow()) return;
      const rect = active.anchor.getBoundingClientRect();
      const x = Math.max(8, Math.min(rect.right - panel.offsetWidth, innerWidth - panel.offsetWidth - 8));
      const y = rect.bottom + panel.offsetHeight + 16 <= innerHeight
        ? rect.bottom + 8 : Math.max(8, rect.top - panel.offsetHeight - 8);
      panel.style.setProperty("--lark-menu-x", `${x}px`);
      panel.style.setProperty("--lark-menu-y", `${y}px`);
    }

    function keepAnchorVisible(request) {
      if (!narrow()) return;
      const { anchor, list } = request;
      const overlap = anchor.getBoundingClientRect().bottom - panel.getBoundingClientRect().top + 12;
      if (!list || overlap <= 0) return;
      const padding = parseFloat(getComputedStyle(list).paddingBlockEnd);
      list.style.paddingBlockEnd = `${padding + overlap}px`;
      list.scrollBy({ top: overlap, behavior: "instant" });
    }

    function close(redraw = false) {
      if (!active) return;
      const { anchor, list, padding } = active;
      active = null;
      panel.close();
      if (list) list.style.paddingBlockEnd = padding;
      anchor.setAttribute("aria-expanded", "false");
      if (redraw) {
        draw();
        if (anchor.isConnected) anchor.focus({ preventScroll: true });
      }
    }

    async function open(anchor, id, msg) {
      const list = anchor.closest(".conv-msgs");
      const request = { anchor, list, padding: list?.style.paddingBlockEnd };
      active = request;
      anchor.setAttribute("aria-expanded", "true");
      panel.querySelector("[data-receipt-close]")?.setAttribute("aria-label", tx("common.close", "关闭"));
      heading.textContent = title(msg.group_read.read, msg.group_read.unread);
      content.innerHTML = `<p class="lark-receipt-status" role="status">${tx("lark.receiptLoading", "正在读取…")}</p>`;
      panel.showModal();
      place();
      try {
        const { group_readers: readers } = await action({ id, message_id: msg.id, action: "readers" });
        if (active !== request) return;
        if (!readers) throw new Error("receipt unavailable");
        const read = readers.read || [], unread = readers.unread || [];
        heading.textContent = title(read.length, unread.length);
        content.innerHTML = `<div class="lark-receipt-columns">
          ${column(tx("lark.read", "已读"), read, "lark-receipt-read")}
          ${column(tx("lark.unread", "未读"), unread, "lark-receipt-unread", read.length)}
        </div>`;
      } catch (err) {
        if (active !== request) return;
        console.debug("Inbox group read receipts:", err.message);
        content.innerHTML = `<p class="lark-receipt-status" role="status">${tx("lark.receiptFail", "暂时无法读取阅读状态")}</p>`;
      }
      place();
      keepAnchorVisible(request);
    }

    panel.addEventListener("cancel", (event) => { event.preventDefault(); close(true); });
    panel.addEventListener("click", (event) => {
      if (event.target === panel || event.target.closest("[data-receipt-close]")) close(true);
    });
    window.addEventListener("resize", place);
    return { open, close, interacting: () => panel.open };
  }

  window.duomuInboxGroupReceipts = { button, bind };
})();
