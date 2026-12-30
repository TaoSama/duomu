(() => {
  const tx = (k, zh, vars) => globalThis.DuomuI18n?.t(k, vars, zh) ?? (vars ? String(zh).replace(/\{(\w+)\}/g, (_, n) => vars[n] ?? "") : zh);
  const hour = 60 * 60 * 1000;
  const validID = (id) => /^[a-z0-9-]+$/.test(id || "");

  // Times from now on, leaving out those the item would not live to see.
  function snoozeOptions(now, end = Infinity) {
    const dateAt = (days, hour) => new Date(now.getFullYear(), now.getMonth(), now.getDate() + days, hour).getTime();
    const options = [
      [tx("wb.snooze1h", "一小时后"), now.getTime() + hour, hour / 1000],
      [tx("wb.snoozeTonight", "今晚"), dateAt(0, 20)],
      [tx("wb.snoozeTomorrow", "明早"), dateAt(1, 9)],
      [tx("wb.snoozeSat", "周六"), dateAt((6 - now.getDay() + 7) % 7 || 7, 9)],
    ];
    return options.filter(([, at]) => at > now.getTime() && at < end);
  }

  const askStorageKey = "duomu.workbench.asks";
  const answerWait = 90_000;
  const deliveryLabel = (s) => ({
    queued: tx("wb.askQueued", "已排队，等待 Duomu 回答…"),
    offline: tx("wb.askOffline", "Duomu 当前离线，已排队"),
    sending: tx("wb.askSending", "正在交给 Duomu…"),
    delivered: tx("wb.askDelivered", "已交给 Duomu，等待回答…"),
    failed: tx("wb.askFailed", "发送失败"),
    unknown: tx("wb.askUnknown", "发送结果未确认"),
  })[s];
  const assistantMessage = (html, { pending = false, cont = false } = {}) => {
    const iconSrc = typeof document !== "undefined" && document.documentElement?.dataset?.theme === "dark" ? "icon-dark.svg" : "icon.svg";
    return `<div class="say${cont ? " cont" : ""}${pending ? " wb-ask-status" : ""}"${pending ? ' role="status"' : ""}><span class="avatar">${cont ? "" : `<img src="${iconSrc}" alt="">`}</span><div class="msg assistant">${html}</div></div>`;
  };

  function mountAnswers({ api, $, esc }) {
    const section = () => $("#wb-assistant-sent");
    const list = () => $("#wb-assistant-turns");
    const retries = new Map();
    let known, active, epoch = 0, markdown;

    function remembered() {
      if (known) return known;
      known = new Map();
      try {
        const stored = JSON.parse(window.sessionStorage?.getItem(askStorageKey) || "[]");
        for (const [route, ids] of stored) {
          if (typeof route === "string" && Array.isArray(ids)) known.set(route, ids.filter((id) => typeof id === "string" && id));
        }
      } catch (err) { console.warn("reading workbench question IDs:", err); }
      return known;
    }

    function save() {
      try { window.sessionStorage?.setItem(askStorageKey, JSON.stringify([...remembered()])); }
      catch (err) { console.warn("saving workbench question IDs:", err); }
    }

    const isCurrent = (session) => active === session && !session.signal.aborted;
    const timedOut = (turn) => turn.state === "delivered" && turn.waitedMS >= answerWait;
    function status(turn) {
      const label = turn.after ? "" : timedOut(turn) ? tx("wb.askTimedOut", "暂未收到回复")
        : turn.readFailed ? tx("wb.askReadFail", "暂时无法读取回复…") : deliveryLabel(turn.state) || tx("wb.askLoading", "正在读取问题…");
      if (turn.statusText.textContent !== label) turn.statusText.textContent = label;
      turn.status.hidden = !label;
    }

    async function poll(session, turn) {
      let delay = 0;
      try {
        const data = await api(`/api/wb/asks/${encodeURIComponent(turn.id)}?after=${turn.after}`, { signal: session.signal });
        if (!isCurrent(session)) return;
        turn.readFailed = false;
        if (turn.question.textContent !== data.question) turn.question.textContent = data.question;
        turn.state = data.state;
        turn.waitedMS = data.waited_ms;
        const scroller = $(".wb-assistant-body");
        const follow = turn.el === list().lastElementChild && scroller.scrollHeight - scroller.scrollTop - scroller.clientHeight <= 24;
        for (const reply of (data.replies || []).slice().sort((a, b) => a.seq - b.seq)) {
          if (reply.seq <= turn.after) continue;
          markdown ||= window.duomuMarkdown.createRenderer({ externalContent: true, detectCodeLang: () => null });
          turn.replies.insertAdjacentHTML("beforeend", assistantMessage(markdown(reply.text), { cont: turn.after > 0 }));
          turn.after = reply.seq;
          if (follow) turn.replies.lastElementChild.scrollIntoView({ block: "nearest" });
        }
        turn.after = Math.max(turn.after, data.next || 0);
        if (turn.state !== "failed") delay = turn.after || timedOut(turn) ? 5000 : 2000;
      } catch (err) {
        if ([401, 403, 404, 410].includes(err.status) && session.epoch === epoch) {
          const ids = (remembered().get(session.route) || []).filter((id) => id !== turn.id);
          if (ids.length) remembered().set(session.route, ids);
          else remembered().delete(session.route);
          save();
          if (isCurrent(session)) { turn.el.remove(); session.turns.delete(turn.id); section().hidden = !session.turns.size; }
          return;
        }
        if (!isCurrent(session)) return;
        turn.readFailed = true;
        delay = 5000;
      }
      status(turn);
      if (delay) turn.timer = setTimeout(() => poll(session, turn), delay);
    }

    function add(session, id, question = "", state = "") {
      if (session.turns.has(id)) return;
      const el = document.createElement("div");
      el.className = "wb-ask-turn";
      el.innerHTML = `<div class="mine"><div class="msg user">${esc(question)}</div></div>${assistantMessage("", { pending: true })}<div class="wb-ask-replies" aria-live="polite"></div>`;
      const turn = { id, el, state, after: 0, status: el.querySelector(".wb-ask-status"),
        statusText: el.querySelector(".wb-ask-status .msg.assistant"),
        question: el.querySelector(".msg.user"), replies: el.querySelector(".wb-ask-replies") };
      session.turns.set(id, turn);
      list().append(el);
      section().hidden = false;
      status(turn);
      if (question) el.scrollIntoView({ block: "nearest" });
      void poll(session, turn);
    }

    function open(route, signal) {
      const session = active = { route, signal, epoch, turns: new Map() };
      list().replaceChildren();
      section().hidden = true;
      signal.addEventListener("abort", () => {
        for (const turn of session.turns.values()) clearTimeout(turn.timer);
        if (active !== session) return;
        active = null;
        list().replaceChildren();
        section().hidden = true;
      }, { once: true });
      for (const id of remembered().get(route) || []) add(session, id);
      return session;
    }

    async function submit(session, question, module, summary) {
      const key = JSON.stringify([session.route, module, question]);
      const body = retries.get(key) || { client_id: Array.from(crypto.getRandomValues(new Uint8Array(16)), (b) => b.toString(16).padStart(2, "0")).join(""),
        question, ...(module ? { module, summary } : {}) };
      let data;
      try { data = await api("/api/wb/asks", { body }); }
      catch (err) {
        if (session.epoch !== epoch) return;
        if (err.status && err.status < 500 && err.status !== 408) { retries.delete(key); throw err; }
        retries.set(key, body);
        throw new Error(tx("wb.askUncertainErr", "发送结果未确认，可再次发送同一问题以核对。"), { cause: err });
      }
      if (session.epoch !== epoch) return;
      retries.delete(key);
      const ids = remembered().get(session.route) || [];
      if (!ids.includes(data.id)) { remembered().set(session.route, [...ids, data.id]); save(); }
      if (active?.route === session.route && isCurrent(active)) add(active, data.id, question, data.state);
    }

    return { open, submit, clear() {
      epoch++;
      known = new Map();
      retries.clear();
      try { window.sessionStorage?.removeItem(askStorageKey); }
      catch (err) { console.warn("clearing workbench question IDs:", err); }
    } };
  }

  function mount({ api, $, esc, ico, toast, ask, busy, share, viewport, storage, decisions, item, module, readable, route, read, send, confirm, active, goHome, afterOverlayBack = (run) => run(), refresh }) {
    let snoozing = "", assisting, sending = false;
    const acting = new Set();
    const assistant = () => $("#wb-assistant");
    const snooze = () => $("#wb-snooze");
    const answers = mountAnswers({ api, $, esc });
    const formatDate = (at) => new Intl.DateTimeFormat(globalThis.DuomuI18n?.locale?.() || "zh-CN", {
      month: "numeric", day: "numeric", hour: "2-digit", minute: "2-digit", hourCycle: "h23",
    }).format(at);

    const failed = (err) => toast(globalThis.DuomuI18n?.localizeServerError?.(err) ?? err.message, "attn");

    async function handleReview(button) {
      const id = button.dataset.wbItem;
      const current = validID(id) ? item(id) : null;
      if (!active(id) || acting.has(id)) return;
      if (!current) { toast(tx("wb.triageGone", "这条待处理事项已不可用"), "attn"); refresh(); return; }
      const act = button.dataset.wbTriageAction;
      switch (act) {
        case "ack":
        case "ignore":
        case "resend":
        case "pick": {
          const choice = button.dataset.wbChoice;
          if (act === "pick" && !current.options?.includes(choice)) return;
          acting.add(id);
          busy(button, true);
          try {
            const settled = await (act === "pick" ? decisions.pick(current, choice) : decisions[act](id));
            if (settled && active(id)) goHome();
          } finally { acting.delete(id); busy(button, false); refresh(); }
          break;
        }
        case "snooze": {
          if (snooze().open) return;
          const choices = snoozeOptions(new Date(), current.snoozeHere ? undefined : Date.parse(current.expiresAt) || undefined);
          if (!choices.length) { toast(tx("wb.snoozeTooLate", "这件事快过期了，不能再稍后"), "attn"); return; }
          snoozing = id;
          $("#wb-snooze-options").innerHTML = choices.map(([label, at, seconds]) =>
            `<button class="wb-item" type="button" data-wb-snooze-at="${at}"${seconds ? ` data-wb-snooze-for="${seconds}"` : ""}><span>${label}</span><time>${esc(formatDate(at))}</time></button>`
          ).join("");
          snooze().showModal();
          break;
        }
        case "delegate": {
          acting.add(id);
          busy(button, true);
          try {
            const draft = $("#wb-triage-draft");
            const request = window.duomuWorkbenchText.preview(draft.value).trim();
            if (!request) { draft.focus(); toast(tx("wb.triageNeedDraft", "请填写要交给 Duomu 的草稿"), "attn"); return; }
            const text = window.duomuWorkbenchTodayData.handoffText(current.canonicalTitle || current.title, id, request);
            if (!(await ask({ title: tx("wb.triageDelegateTitle", "交给 Duomu？"), text, ok: tx("inbox.handoffBtn", "交给 Duomu") })) || !active(id) || !item(id)) return;
            await api("/api/super/say", { body: { text } });
            toast(tx("wb.triageDelegated", "已交给 Duomu"));
            if (active(id)) goHome();
          } finally { acting.delete(id); busy(button, false); }
          break;
        }
      }
    }

    async function chooseSnooze(event) {
      const option = event.target.closest("[data-wb-snooze-at]"), id = snoozing;
      const current = option && validID(id) && active(id) && !acting.has(id) ? item(id) : null;
      if (!current) return;
      const { wbSnoozeAt, wbSnoozeFor } = option.dataset;
      const when = wbSnoozeFor ? { for_sec: Number(wbSnoozeFor) } : { until: Number(wbSnoozeAt) };
      const button = $(`[data-wb-triage-action="snooze"][data-wb-item="${id}"]`);
      snooze().close();
      acting.add(id);
      busy(button, true);
      try {
        // Every device follows the hub, so nothing changes here until it has saved.
        const { until, undo } = await storage.save(id, when, current.snoozeHere);
        refresh();
        afterOverlayBack(() => { if (active(id)) goHome(); });
        toast(tx("wb.snoozedUntil", "{time} 再显示", { time: formatDate(until) }), "", { ms: 5000, action: { label: tx("common.undo", "撤销"),
          onClick: () => undo().catch(failed).finally(refresh) } });
      } catch (err) { failed(err); } finally { acting.delete(id); busy(button, false); }
    }

    const questionField = () => $("#wb-assistant-question");
    const currentRequest = (request) => assisting === request && assistant().open && route() === request.route;

    function markAssistant(open) {
      for (const button of $("#wb-acts").querySelectorAll("[data-wb-assist]")) button.setAttribute("aria-expanded", open);
    }

    function showAssistant() {
      if (viewport.matches) assistant().showModal();
      else {
        assistant().show();
        questionField().focus({ preventScroll: true });
      }
      markAssistant(true);
    }

    function closeAssistant() {
      assisting?.controller.abort();
      assisting = null;
      if (assistant().open) assistant().close();
      markAssistant(false);
    }

    async function openAssistant(question = "") {
      const current = module();
      const dialog = assistant();
      if (dialog.open) {
        if (question) questionField().value = question;
        questionField().focus({ preventScroll: true });
        return;
      }
      $("#wb-assistant-close").innerHTML = ico("x");
      $("#wb-assistant-send").innerHTML = ico("send");
      showAssistant();
      const loading = loadAssistant(readable(current) ? current : null, question);
      if (question) questionField().focus({ preventScroll: true });
      await loading;
    }

    function toggleAssistant() {
      if (assistant().open) closeAssistant();
      else return openAssistant();
    }

    function syncPage(current) {
      if (!assistant().open) return;
      if (assisting.id === null) {
        if (assisting.route !== route()) closeAssistant();
        return;
      }
      if (!current) { closeAssistant(); return; }
      if (assisting.id !== current.id) return loadAssistant(current);
      else showSharing(current);
    }

    function showSharing(current) {
      const manual = current.share === "off" ? tx("wb.assistantManual", "（你仍可手动发送）") : "";
      const sensitive = current.sensitive ? tx("wb.assistantSensitive", " · 敏感模块：只在你和 Duomu 的对话里可读") : "";
      $("#wb-assistant-sharing").textContent = tx("wb.shareDot", "给 Agent · {share}", { share: `${share[current.share]}${manual}${sensitive}` });
    }

    async function loadAssistant(current, question = "") {
      assisting?.controller.abort();
      const request = { id: current?.id ?? null, route: route(), controller: new AbortController() };
      assisting = request;
      $("#wb-assistant-title").innerHTML = ico("sparkles") + (current ? tx("wb.pageAssistant", "本页助手") : tx("wb.askDuomu", "问 Duomu"));
      $("#wb-assistant-source").textContent = current ? current.title : tx("wb.assistantNoData", "不附页面数据");
      const ctxEl = $(".wb-assistant-context");
      if (ctxEl?.setAttribute) {
        const collage = window.duomuWorkbenchCollage;
        if (current && collage?.washName) {
          const w = collage.washName(current);
          ctxEl.setAttribute("data-wb-wash", w);
          if (ctxEl.style?.setProperty) {
            ctxEl.style.setProperty("--tile-bg", `var(--wb-wash-${w})`);
            ctxEl.style.setProperty("--tile-ink", `var(--wb-wash-${w}-ink)`);
          }
        } else {
          ctxEl.removeAttribute?.("data-wb-wash");
          ctxEl.style?.removeProperty?.("--tile-bg");
          ctxEl.style?.removeProperty?.("--tile-ink");
        }
      }
      for (const selector of ["#wb-assistant-read-mark", "#wb-assistant-sharing", "#wb-assistant-preview", "#wb-assistant-share", ".wb-assistant-suggestions"]) {
        $(selector).hidden = !current;
      }
      $("#wb-assistant-time").hidden = true;
      request.answers = answers.open(request.route, request.controller.signal);
      questionField().value = question;
      questionField().placeholder = current ? tx("wb.assistantPhMod", "问这个模块，或让 Duomu 处理…") : tx("wb.assistantPhFree", "输入你的问题…");
      $("#wb-assistant-send").disabled = !!current;
      $("#wb-assistant-share").disabled = true;
      $(".wb-assistant-body").scrollTop = 0;
      if (!current) return;
      showSharing(current);
      const sug = $("#wb-assistant-suggestion");
      sug.textContent = tx("wb.assistantSummarize", "总结一下{title}", { title: current.title });
      sug._prompt = `总结一下${current.title}`;
      $("#wb-assistant-preview").textContent = tx("wb.assistantLoading", "正在读取模块摘要…");
      try {
        const data = await read(current.id, request.controller.signal);
        if (!currentRequest(request)) return;
        request.text = window.duomuWorkbenchText.preview(data.summary ?? data.text);
        $("#wb-assistant-preview").textContent = request.text || tx("wb.assistantEmpty", "模块没有返回可读摘要");
        $("#wb-assistant-send").disabled = $("#wb-assistant-share").disabled = !request.text;
        const stamp = $("#wb-assistant-time");
        const time = stamp.querySelector("time");
        const at = new Date(data.data_at || data.read_at || Date.now());
        request.timeKind = data.data_at ? "data" : "read";
        request.timeAt = at;
        time.dateTime = at.toISOString();
        time.textContent = data.data_at
          ? tx("wb.assistantDataAt", "数据时间 {time}", { time: formatDate(at) })
          : tx("wb.assistantReadAt", "读取于 {time}", { time: formatDate(at) });
        stamp.hidden = false;
      } catch (err) {
        if (currentRequest(request)) $("#wb-assistant-preview").textContent = err.message;
      }
    }

    async function submitAssistant(event) {
      event.preventDefault();
      const request = assisting;
      const question = questionField().value.trim();
      if (!request || !question || !currentRequest(request) || (request.id && !request.text)) return;
      const button = $("#wb-assistant-send");
      if (button.disabled || sending) return;
      sending = true;
      busy(button, true);
      try {
        await answers.submit(request.answers, question, request.id, request.text);
        if (currentRequest(request)) {
          if (questionField().value.trim() === question) {
            questionField().value = "";
            globalThis.duomuSheetGuard?.resetSheetEdits(assistant());
          }
        }
      } catch (err) { if (currentRequest(request)) toast(err.message, "attn"); }
      finally { sending = false; busy(button, false); }
    }

    async function sendCurrent() {
      const current = module();
      if (!current || sending) return;
      sending = true;
      try {
        const { text } = await read(current.id);
        if (module() !== current) return;
        if (current.kind === "extension" && !(await confirm(tx("wb.sendSummaryAsk", "发送摘要给 Duomu？"), text, tx("wb.assistantShare", "发送摘要")))) return;
        if (module() !== current) return;
        await send(current, text);
        toast(tx("wb.sentDuomuToast", "已发给 Duomu"));
      } finally { sending = false; }
    }

    snooze().addEventListener("click", chooseSnooze);
    $("#wb-assistant-close").addEventListener("click", closeAssistant);
    questionField().addEventListener("keydown", (e) => {
      if (e.key !== "Enter" || e.shiftKey || e.isComposing || e.keyCode === 229) return;
      e.preventDefault();
      if (!$("#wb-assistant-send").disabled) e.currentTarget.form.requestSubmit();
    });
    $("#wb-assistant-suggestion").addEventListener("click", (e) => {
      questionField().value = e.currentTarget._prompt || e.currentTarget.textContent;
      questionField().focus({ preventScroll: true });
    });
    $("#wb-assistant-share").addEventListener("click", () => {
      if (sending) return;
      closeAssistant();
      sendCurrent().catch((err) => toast(err.message, "attn"));
    });
    $("#v-wb").addEventListener("keydown", (e) => {
      if (e.key !== "Escape" || e.defaultPrevented || !assistant().open || $("dialog:modal")) return;
      e.preventDefault();
      closeAssistant();
    });
    assistant().addEventListener("click", (e) => {
      if (e.target === assistant() && viewport.matches) closeAssistant();
    });
    assistant().addEventListener("close", () => { if (!assistant().open) closeAssistant(); });
    assistant().addEventListener("submit", submitAssistant);
    viewport.addEventListener("change", () => {
      if (assistant().open) { assistant().close(); showAssistant(); }
    });
    function closeSnooze() { snoozing = ""; if (snooze().open) snooze().close(); }
    function refreshLang() {
      if (!assistant().open || !assisting) return;
      const current = assisting.id ? module() : null;
      $("#wb-assistant-title").innerHTML = ico("sparkles") + (current ? tx("wb.pageAssistant", "本页助手") : tx("wb.askDuomu", "问 Duomu"));
      $("#wb-assistant-source").textContent = current ? current.title : tx("wb.assistantNoData", "不附页面数据");
      const ctxEl = $(".wb-assistant-context");
      if (ctxEl?.setAttribute) {
        const collage = window.duomuWorkbenchCollage;
        if (current && collage?.washName) {
          const w = collage.washName(current);
          ctxEl.setAttribute("data-wb-wash", w);
          if (ctxEl.style?.setProperty) {
            ctxEl.style.setProperty("--tile-bg", `var(--wb-wash-${w})`);
            ctxEl.style.setProperty("--tile-ink", `var(--wb-wash-${w}-ink)`);
          }
        } else {
          ctxEl.removeAttribute?.("data-wb-wash");
          ctxEl.style?.removeProperty?.("--tile-bg");
          ctxEl.style?.removeProperty?.("--tile-ink");
        }
      }
      questionField().placeholder = current ? tx("wb.assistantPhMod", "问这个模块，或让 Duomu 处理…") : tx("wb.assistantPhFree", "输入你的问题…");
      if (!current) return;
      showSharing(current);
      const sug = $("#wb-assistant-suggestion");
      sug.textContent = tx("wb.assistantSummarize", "总结一下{title}", { title: current.title });
      sug._prompt = `总结一下${current.title}`;
      const time = assisting.timeAt && $("#wb-assistant-time time");
      if (time) time.textContent = assisting.timeKind === "data"
        ? tx("wb.assistantDataAt", "数据时间 {time}", { time: formatDate(assisting.timeAt) })
        : tx("wb.assistantReadAt", "读取于 {time}", { time: formatDate(assisting.timeAt) });
    }
    return { state: storage.read, migrate: storage.migrate, handleReview, openAssistant, toggleAssistant, sendCurrent, syncPage, closeSnooze, refreshLang,
      clearAnswers() { closeAssistant(); answers.clear(); }, close() { closeAssistant(); closeSnooze(); } };
  }
  function bindSearch(switcher, { enabled, open, ask, command }) {
    const query = switcher.querySelector("#wb-module-query"), body = switcher.querySelector("#wb-mobile-nav");
    let visible = [], selected = 0;
    function highlight(index, scroll = false) {
      visible[selected]?.classList.remove("is-current");
      selected = index;
      visible[selected]?.classList.add("is-current");
      if (scroll) visible[selected]?.scrollIntoView({ block: "nearest" });
    }
    function filter() {
      const text = query.value.trim().toLocaleLowerCase();
      for (const result of visible) result.classList.remove("is-current");
      visible = [];
      for (const result of body.querySelectorAll("[data-wb-search-result]")) {
        result.hidden = !result.dataset.wbSearchResult.toLocaleLowerCase().includes(text);
        if (!result.hidden) visible.push(result);
      }
      for (const group of switcher.querySelectorAll("[data-wb-search-group]")) {
        group.hidden = !group.querySelector("[data-wb-search-result]:not([hidden])");
      }
      body.querySelector("[data-wb-search-empty]").hidden = visible.length > 0;
      highlight(0);
      body.scrollTop = 0;
    }
    query.addEventListener("input", filter);
    query.addEventListener("keydown", (e) => {
      if (e.defaultPrevented || e.isComposing || e.keyCode === 229 || e.altKey || e.ctrlKey || e.metaKey || e.shiftKey) return;
      if (e.key === "ArrowDown" || e.key === "ArrowUp") {
        if (!visible.length) return;
        e.preventDefault();
        highlight((selected + (e.key === "ArrowDown" ? 1 : -1) + visible.length) % visible.length, true);
      } else if (e.key === "Enter") {
        e.preventDefault();
        if (visible.length) visible[selected].click();
        else if (query.value.trim()) {
          switcher.close();
          ask(query.value.trim());
        }
      }
    });
    switcher.addEventListener("click", (e) => {
      if (e.target === switcher || e.target.closest("[data-wb-close-switcher]")) { switcher.close(); return; }
      const row = e.target.closest("[data-wb-search-result]");
      if (!row || e.button || e.altKey || e.ctrlKey || e.metaKey || e.shiftKey) return;
      switcher.close();
      if (row.hasAttribute("data-wb-command")) command(row, query.value.trim());
    });
    document.addEventListener("keydown", (e) => {
      if (e.defaultPrevented || e.isComposing || e.keyCode === 229 || e.repeat || e.altKey || !enabled()) return;
      const cmd = !e.shiftKey && (e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k";
      if (cmd && switcher.open) { e.preventDefault(); switcher.close(); return; }
      if (document.querySelector("dialog:modal")) return;
      const typing = document.activeElement?.closest('input, textarea, select, [contenteditable]:not([contenteditable="false"]), [role="textbox"]');
      if (!cmd && (e.key !== "/" || e.metaKey || e.ctrlKey || typing)) return;
      e.preventDefault();
      open();
    });
    return {
      open(html) { if (switcher.open) return; body.innerHTML = html; query.value = ""; filter(); switcher.showModal(); query.focus(); },
      refreshLang(html) { if (!switcher.open) return; body.innerHTML = html; filter(); },
    };
  }
  window.duomuWorkbenchTools = { mount, mountAnswers, bindSearch, snoozeOptions };
})();
