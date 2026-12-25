// Read-only person cards opened from the inbox's existing avatars.
(() => {
  const tx = (key, zh) => globalThis.DuomuI18n?.t(key, null, zh) ?? zh;
  const profileLang = () => globalThis.DuomuI18n?.getLang() ?? "zh";
  const triggerLabel = (name) => tx("profile.open", "查看名片") + " · " + name;
  const icon = (name) => window.duomuIcons.svg(name);
  const mobileQuery = "(max-width: 760px), (max-height: 500px) and (pointer: coarse)";
  const maxLeaders = 8;

  function trigger(conv, message, avatar, esc) {
    if (conv.ext !== "larkx" || conv.owner || conv.tags?.includes("bot")) return avatar;
    const dm = conv.kind === "dm";
    const name = message ? (message.sender_name || (dm ? conv.name : "")) : conv.name;
    const id = message ? (dm ? "" : (message.source_id || message.id || "")) : "";
    const otherMessage = !!message && !message.mine && !message.bot && !message.ref &&
      !["system", "recalled"].includes(message.view?.kind);
    const allowed = message
      ? otherMessage && !!message.profile_sender && (dm || (conv.kind === "group" && !!id))
      : dm;
    if (!name || !allowed) return avatar;
    const label = triggerLabel(name);
    return `<button type="button" class="profile-trigger" data-inbox-profile="${esc(id)}" data-profile-name="${esc(name)}"
      aria-haspopup="dialog" aria-expanded="false" aria-label="${esc(label)}" data-tip="${esc(label)}">${avatar}</button>`;
  }

  function createModel({ read, copy, change }) {
    let source, stack = [], current, requestedLang, sequence = 0;
    const update = (value) => { current = value; change(current); };
    async function load(entry) {
      const request = ++sequence, lang = profileLang();
      requestedLang = lang;
      update({ profile: entry.identity, status: "loading", feedback: "", back: stack.length > 1 });
      try {
        const profile = await read({ ...source, leaders: stack.slice(1).map((item) => item.id), lang });
        if (!profile || typeof profile !== "object") throw new Error("Missing profile");
        if (request === sequence) update({ ...current, status: "ready", profile: { ...entry.identity, ...profile } });
      } catch {
        if (request === sequence) update({ ...current, status: "error" });
      }
    }
    return {
      get current() { return current; },
      open(identity) {
        source = { id: identity.id, message_id: identity.message_id };
        stack = [{ identity: { name: identity.name, avatar: identity.avatar } }];
        return load(stack[0]);
      },
      close() { sequence++; source = current = undefined; stack = []; },
      retry() { return load(stack.at(-1)); },
      refreshLanguage() {
        if (source && requestedLang !== profileLang()) return load(stack.at(-1));
      },
      drill() {
        const leader = current?.profile.leader;
        if (!leader?.id || stack.length > maxLeaders || stack.some((entry) => entry.id === leader.id)) return;
        stack.push({ id: leader.id, identity: { name: leader.name } });
        return load(stack.at(-1));
      },
      back() {
        if (stack.length < 2) return;
        stack.pop();
        return load(stack.at(-1));
      },
      async copy() {
        const request = sequence, address = current?.profile.email;
        if (!address) return;
        let copied;
        try { copied = await copy(address); }
        catch { copied = false; }
        if (request === sequence) update({ ...current, feedback: copied ? "copied" : "copyFailed" });
      },
      clearFeedback() {
        if (current?.feedback) update({ ...current, feedback: "" });
      },
    };
  }

  function href(value, signature = false) {
    if (typeof value !== "string" || /[\\\s\u0000-\u001f\u007f]/.test(value)) return "";
    if (signature && /^mailto:[a-z0-9_+-]+(?:\.[a-z0-9_+-]+)*@(?:[a-z0-9](?:[a-z0-9-]*[a-z0-9])?\.)+[a-z]{2,}$/i.test(value)) return value;
    if (!/^https?:\/\/[^/]/i.test(value)) return "";
    try {
      const url = new URL(value);
      const allowed = url.protocol === "https:" || (signature && url.protocol === "http:");
      return allowed && url.hostname && !url.username && !url.password ? url.href : "";
    } catch {
      return "";
    }
  }

  function render({ profile: p, status, feedback, back }, esc) {
    const control = (action, label, glyph) => `<button type="button" class="icon-btn" data-profile-action="${action}"
      aria-label="${esc(label)}" data-tip="${esc(label)}">${icon(glyph)}</button>`;
    const button = (action, label, glyph, style = "ghost small") => `<button type="button" class="btn ${style}"
      data-profile-action="${action}">${icon(glyph)}${esc(label)}</button>`;
    const link = (value, label, style = "profile-link", glyph = "", signature = false) => {
      const url = href(value, signature);
      return url && label ? `<a class="${style}" href="${esc(url)}" target="_blank" rel="noopener noreferrer">${glyph ? icon(glyph) : ""}${esc(label)}</a>` : "";
    };
    const field = (title, value, controls = "") => value ? `<div class="profile-field"><dt>${esc(title)}</dt>
      <dd><span class="profile-value">${value}</span>${controls}</dd></div>` : "";
    const ready = status === "ready";
    const copied = feedback === "copied";
    const photo = (src, cls) => src ? `<img class="${cls}" src="${esc(src)}" alt="" referrerpolicy="no-referrer">` : "";
    const badges = ready ? [
      p.status && `<span class="pill info">${esc(p.status)}</span>`,
      p.medal && `<span class="pill plain">${esc(p.medal)}</span>`,
    ].filter(Boolean).join("") : "";
    const signatureLinkClass = "profile-signature-link";
    const plain = (value) => window.duomuInboxMessage.plainText(value, { email: true, linkClass: signatureLinkClass });
    const sigIcon = (src) => typeof src === "string" && src.startsWith("/api/inbox/avatar?") && !/[\s\u0000-\u001f\u007f]/.test(src)
      ? `<img class="profile-signature-icon" src="${esc(src)}" alt="" referrerpolicy="no-referrer">` : "";
    const sigPart = ({ text = "", url = "", icon: iconSrc = "" }) => {
      const img = sigIcon(iconSrc);
      if (url) {
        const safe = href(url, true);
        if (safe) {
          if (text) return `<a class="${signatureLinkClass}" href="${esc(safe)}" target="_blank" rel="noopener noreferrer">${img}${esc(text)}</a>`;
          if (img) return `<a class="${signatureLinkClass} is-icon-only" href="${esc(safe)}" target="_blank" rel="noopener noreferrer" aria-label="${esc(tx("profile.signatureLink", "签名链接"))}">${img}</a>`;
          return "";
        }
        return img + esc(text);
      }
      return img + (text ? plain(text) : "");
    };
    const legacyLink = link(p.signature_url, p.signature_label, signatureLinkClass);
    const signatureText = p.signature_parts?.length
      ? p.signature_parts.map(sigPart).join("")
      : plain(p.signature) + (legacyLink ? (p.signature ? " " : "") + legacyLink : "");
    const signature = signatureText ? `<p class="profile-signature">${signatureText}</p>` : "";
    const fields = ready ? [
      field(tx("profile.department", "所属部门"), esc(p.department || "")),
      field(tx("profile.leader", "直属上级"), p.leader?.id ?
        `<button type="button" class="profile-link" data-profile-action="drill">${esc(p.leader.name || tx("profile.leader", "直属上级"))}</button>` : ""),
      field(tx("profile.employeeType", "人员类型"), esc(p.employee_type || "")),
      field(tx("profile.email", "邮箱"), esc(p.email || ""), control("copy", tx("profile.copy", "复制邮箱"), copied ? "check" : "copy")),
      field(tx("profile.city", "城市"), esc(p.city || "")),
    ].join("") : "";
    const entries = ready ? (p.links || []).map((item) => link(item.url, item.label)).join("") : "";
    let body = ready ? signature + (fields ? `<dl class="profile-fields">${fields}</dl>` : "") + (entries ? `<div class="profile-links">${entries}</div>` : "") : "";
    if (status === "loading") body = `<div class="profile-loading" role="status" aria-label="${esc(tx("profile.loading", "正在加载个人信息"))}"><span></span><span></span><span></span></div>`;
    if (status === "error") body = `<p class="profile-error" role="status">${esc(tx("profile.error", "个人信息暂时无法加载"))}</p>`;
    const actions = [
      ready && p.dm_id && button("dm", tx("profile.dm", "打开私聊"), "message-circle", ""),
      ready && link(p.open_url, tx("profile.openLark", "在飞书打开"), "btn ghost small", "external-link"),
      status === "error" && button("retry", tx("profile.retry", "重试"), "refresh-cw"),
    ].filter(Boolean).join("");
    const note = copied ? tx("profile.copied", "已复制邮箱") : tx("profile.copyFailed", "无法复制邮箱");
    return `${ready ? photo(p.cover, "profile-cover") : ""}
      <div class="sheet-head"><div class="profile-identity"><div class="profile-face">${esc([...(p.name || "?")][0])}${photo(p.avatar, "inbox-pic")}</div>
        <div class="profile-title"><h2 id="inbox-profile-name" class="profile-name">${esc(p.name || "")}</h2>
        ${badges ? `<div class="profile-states">${badges}</div>` : ""}</div></div>
        <div class="profile-controls">${back ? control("back", tx("profile.back", "返回上一张名片"), "chevron-left") : ""}
        ${control("close", tx("profile.close", "关闭名片"), "x")}</div></div>
      <div class="sheet-body" aria-busy="${status === "loading"}">${body}</div>
      ${actions ? `<footer class="profile-actions">${actions}</footer>` : ""}
      <div class="profile-toast" role="status"${feedback ? "" : " hidden"}>${feedback ? esc(note) : ""}</div>`;
  }

  function bind(root, { esc, read, copy, openDM }) {
    const card = document.createElement("dialog");
    card.className = "sheet inbox-profile";
    card.setAttribute("aria-labelledby", "inbox-profile-name");
    document.body.append(card);
    const mobile = matchMedia(mobileQuery);
    let anchor, origin, observer, timer;
    const focus = (action) => card.querySelector(`[data-profile-action="${action}"]`)?.focus({ preventScroll: true });
    function place() {
      if (!card.open || mobile.matches || !anchor?.isConnected) return;
      const gap = 12, rect = anchor.getBoundingClientRect(), dock = root.querySelector(".conv-dock");
      const bounds = dock?.getBoundingClientRect();
      const bottom = Math.min(window.innerHeight - gap, bounds && bounds.top > rect.bottom ? bounds.top - gap : Infinity);
      const left = Math.max(gap, Math.min(window.innerWidth - card.offsetWidth - gap, rect.right + gap));
      const preferred = anchor.closest(".conv-head") ? rect.bottom + gap : rect.top;
      card.style.maxHeight = Math.max(0, bottom - gap) + "px";
      card.style.left = left + "px";
      card.style.top = Math.max(gap, Math.min(preferred, bottom - card.offsetHeight)) + "px";
    }
    const model = createModel({
      read,
      copy: (address) => copy(address, card),
      change(state) {
        const active = card.contains(document.activeElement) && document.activeElement.dataset.profileAction;
        const scroll = card.querySelector(".sheet-body")?.scrollTop || 0;
        card.innerHTML = render(state, esc);
        if (state.status !== "loading") card.querySelector(".sheet-body").scrollTop = scroll;
        card.querySelectorAll("img").forEach((img) => img.addEventListener("error", () => {
          img.hidden = true;
          if (img.parentElement?.classList.contains("is-icon-only")) img.parentElement.hidden = true;
          place();
        }, { once: true }));
        if (active) focus(card.querySelector(`[data-profile-action="${active}"]`) ? active : "close");
        clearTimeout(timer);
        if (state.feedback) timer = setTimeout(() => model.clearFeedback(), 1800);
        place();
      },
    });
    function close(restore = true) {
      if (!anchor) return;
      const previous = anchor;
      anchor = origin = null;
      observer?.disconnect();
      observer = null;
      model.close();
      clearTimeout(timer);
      previous.setAttribute("aria-expanded", "false");
      if (card.open) card.close();
      card.replaceChildren();
      if (restore && previous.isConnected) previous.focus({ preventScroll: true });
    }
    root.addEventListener("click", (event) => {
      const button = event.target.closest("[data-inbox-profile]");
      if (!button) return;
      event.stopPropagation();
      if (anchor === button) { close(); return; }
      close(false);
      const conv = button.closest("[data-conv-id]");
      if (!conv) return;
      anchor = button;
      const msg = button.closest("[data-msg-id]")?.dataset.msgId || "";
      origin = { conv: conv.dataset.convId, message: button.dataset.inboxProfile, msg };
      button.setAttribute("aria-expanded", "true");
      card.removeAttribute("style");
      void model.open({ id: conv.dataset.convId, message_id: button.dataset.inboxProfile, name: button.dataset.profileName,
        avatar: button.querySelector(".inbox-pic")?.getAttribute("src") });
      if (mobile.matches) card.showModal();
      else card.show();
      place();
      focus("close");
      observer = new MutationObserver(() => {
        if (!anchor || anchor.isConnected) return;
        const scope = origin.msg ? `[data-msg-id="${CSS.escape(origin.msg)}"]` : ".conv-head";
        const replacement = root.querySelector(`[data-conv-id="${CSS.escape(origin.conv)}"] ${scope} [data-inbox-profile="${CSS.escape(origin.message)}"]`);
        if (!replacement || replacement.dataset.profileName !== anchor.dataset.profileName) { close(false); return; }
        anchor = replacement;
        anchor.setAttribute("aria-expanded", "true");
        place();
      });
      observer.observe(root, { childList: true, subtree: true });
    });
    card.addEventListener("click", (event) => {
      if (event.target === card && mobile.matches) {
        const r = card.getBoundingClientRect();
        if (event.clientY < r.top) close();
        return;
      }
      const action = event.target.closest("[data-profile-action]")?.dataset.profileAction;
      if (action === "close") close();
      if (action === "back") { void model.back(); focus("close"); }
      if (action === "drill") { void model.drill(); focus("back"); }
      if (action === "retry") { void model.retry(); focus("close"); }
      if (action === "copy") void model.copy();
      if (action === "dm" && model.current?.profile.dm_id) {
        const id = model.current.profile.dm_id;
        close(false);
        openDM(id);
      }
    });
    card.addEventListener("cancel", (event) => { event.preventDefault(); close(); });
    document.addEventListener("pointerdown", (event) => {
      if (anchor && !mobile.matches && !card.contains(event.target) && !event.target.closest("[data-inbox-profile]")) close();
    });
    document.addEventListener("keydown", (event) => {
      if (anchor && !mobile.matches && event.key === "Escape") { event.preventDefault(); event.stopPropagation(); close(); }
    }, true);
    globalThis.DuomuI18n?.onChange(() => {
      for (const button of root.querySelectorAll("[data-inbox-profile]")) {
        const label = triggerLabel(button.dataset.profileName);
        button.setAttribute("aria-label", label);
        button.dataset.tip = label;
        button.removeAttribute?.("title");
      }
      void model.refreshLanguage();
    });
    root.addEventListener("scroll", place, true);
    mobile.addEventListener("change", () => close());
    window.addEventListener("resize", place);
  }

  window.duomuInboxProfile = { trigger, createModel, render, bind };
})();
