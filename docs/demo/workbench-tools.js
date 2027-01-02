(() => {
  const tx = (k, zh, vars) => globalThis.DuomuI18n?.t(k, vars, zh) ?? (vars ? String(zh).replace(/\{(\w+)\}/g, (_, n) => vars[n] ?? "") : zh);
  const triageDateFmt = new Map();
  let triageDateTz = "";
  const formatTriageDate = (at) => {
    const tz = `${new Date(Date.UTC(2026, 0, 1, 12)).getTimezoneOffset()}|${new Date(Date.UTC(2026, 6, 1, 12)).getTimezoneOffset()}|${new Date().getTimezoneOffset()}`;
    if (tz !== triageDateTz) { triageDateFmt.clear(); triageDateTz = tz; }
    const locale = globalThis.DuomuI18n?.locale?.() || "zh-CN";
    let fmt = triageDateFmt.get(locale);
    if (!fmt) {
      fmt = new Intl.DateTimeFormat(locale, {
        month: "numeric", day: "numeric", hour: "2-digit", minute: "2-digit", hourCycle: "h23",
      });
      triageDateFmt.set(locale, fmt);
    }
    return fmt.format(at);
  };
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
        // This try did not arrive, but an earlier one may have: its ID stays.
        if (err.code === "ha_fenced") throw err;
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

  function mount({ api, handOffOnce, $, esc, ico, toast, ask, busy, share, viewport, storage, decisions, item, module, readable, route, read, confirmSummary, active, goHome, afterOverlayBack = (run) => run(), refresh }) {
    let snoozing = "", assisting, confirming, sending = false;
    const acting = new Set();
    let draftEdit = {}; // changes with every edit of the draft, and on leaving the item
    globalThis.document?.addEventListener?.("input", (e) => { if (e.target?.id === "wb-triage-draft") draftEdit = {}; });
    globalThis.addEventListener?.("hashchange", () => { draftEdit = {}; });
    const assistant = () => $("#wb-assistant");
    const snooze = () => $("#wb-snooze");
    const answers = mountAnswers({ api, $, esc });
    const formatDate = formatTriageDate;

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
            const edit = draftEdit;
            const text = window.duomuWorkbenchTodayData.handoffText(current.canonicalTitle || current.title, id, request);
            if (!(await ask({ title: tx("wb.triageDelegateTitle", "交给 Duomu？"), text, ok: tx("inbox.handoffBtn", "交给 Duomu") })) || !active(id) || !item(id)) return;
            if (!(await handOffOnce(`workbench ${id}`, [edit, request], () => text))) return;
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

    function dropRequest() {
      confirming?.abort();
      assisting?.controller.abort();
    }

    function closeAssistant() {
      dropRequest();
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
      // Rebuilding the questions on every refresh could swallow a tap, so only a new title does it.
      if ($("#wb-assistant-source").textContent !== current.title) showContext(assisting, current);
      else showSharing(current);
    }

    function showSharing(current) {
      const manual = current.share === "off" ? tx("wb.assistantManual", "（你仍可手动发送）") : "";
      const sensitive = current.sensitive ? tx("wb.assistantSensitive", " · 隐私内容：只在你和 Duomu 的对话里使用") : "";
      $("#wb-assistant-sharing").textContent = tx("wb.shareDot", "允许 Duomu 查看 · {share}", { share: `${share[current.share]}${manual}${sensitive}` });
    }

    // Everything in the panel that depends on the module and the language, not on the answers.
    function showContext(request, current) {
      $("#wb-assistant-title").innerHTML = ico("sparkles") + tx("wb.askDuomu", "问 Duomu");
      $("#wb-assistant-source").textContent = current ? current.title : tx("wb.assistantNoData", "不附页面数据");
      const context = $(".wb-assistant-context"), wash = current && window.duomuWorkbenchCollage?.washName?.(current);
      if (wash) {
        context.setAttribute("data-wb-wash", wash);
        context.style.setProperty("--tile-bg", `var(--wb-wash-${wash})`);
        context.style.setProperty("--tile-ink", `var(--wb-wash-${wash}-ink)`);
      } else context.removeAttribute?.("data-wb-wash");
      questionField().placeholder = current ? tx("wb.assistantPhMod", "问这个模块，或让 Duomu 处理…") : tx("wb.assistantPhFree", "输入你的问题…");
      if (!current) return;
      showSharing(current);
      $("#wb-assistant-questions").innerHTML = [
        tx("wb.assistantSummarize", "总结一下{title}", { title: current.title }),
        tx("wb.assistantUnusual", "有没有异常"),
        tx("wb.assistantTodo", "要我做什么"),
      ].map((question) => `<button type="button" class="btn small"><span>${esc(question)}</span></button>`).join("");
      showSummary(request);
    }

    function showSummary(request) {
      $("#wb-assistant-preview").textContent = request.error || request.text
        || (request.loaded ? tx("wb.assistantEmpty", "没有可以发送的内容") : tx("wb.assistantLoading", "正在读取…"));
      $("#wb-assistant-retry").hidden = !request.error;
      $("#wb-assistant-suggestions").disabled = $("#wb-assistant-send").disabled = !request.text;
      const stamp = $("#wb-assistant-time");
      stamp.hidden = !request.at;
      if (!request.at) return;
      const time = stamp.querySelector("time");
      time.dateTime = request.at.toISOString();
      time.textContent = request.dated
        ? tx("wb.assistantDataAt", "{time} 的数据", { time: formatDate(request.at) })
        : tx("wb.assistantReadAt", "读取于 {time}", { time: formatDate(request.at) });
    }

    async function loadAssistant(current, question = "") {
      dropRequest();
      const request = { id: current?.id ?? null, extension: current?.kind === "extension", route: route(), controller: new AbortController() };
      assisting = request;
      for (const selector of ["#wb-assistant-read-mark", "#wb-assistant-sharing", "#wb-assistant-preview", "#wb-assistant-suggestions"]) {
        $(selector).hidden = !current;
      }
      $("#wb-assistant-time").hidden = $("#wb-assistant-retry").hidden = true;
      request.answers = answers.open(request.route, request.controller.signal);
      questionField().value = question;
      $("#wb-assistant-send").disabled = !!current;
      $(".wb-assistant-body").scrollTop = 0;
      showContext(request, current);
      if (current) await readSummary(request);
    }

    async function readSummary(request) {
      request.error = "";
      showSummary(request);
      try {
        const data = await read(request.id, request.controller.signal);
        if (!currentRequest(request)) return;
        request.text = window.duomuWorkbenchText.preview(data.summary ?? data.text);
        request.loaded = true;
        request.dated = !!data.data_at;
        request.at = new Date(data.data_at || data.read_at || Date.now());
      } catch (err) {
        if (!currentRequest(request)) return;
        request.error = err.message;
      }
      showSummary(request);
    }

    async function submitQuestion(question) {
      const request = assisting;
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

    // Sends at once and leaves a half-written question alone. An extension's summary is shown for approval first.
    async function askCommon(button) {
      const request = assisting, question = button.textContent;
      if (sending || !request?.text || !currentRequest(request)) return;
      if (request.extension) {
        const index = [...$("#wb-assistant-questions").children].indexOf(button);
        const approval = confirming = new AbortController();
        const approved = await confirmSummary(request.text, approval.signal);
        if (confirming === approval) confirming = null;
        if (!currentRequest(request)) return;
        // The buttons are rebuilt when the language changes, so find it again by position.
        if (!approved) { $("#wb-assistant-questions").children[index]?.focus({ preventScroll: true }); return; }
      }
      return submitQuestion(question);
    }

    snooze().addEventListener("click", chooseSnooze);
    $("#wb-assistant-close").addEventListener("click", closeAssistant);
    questionField().addEventListener("keydown", (e) => {
      if (e.key !== "Enter" || e.shiftKey || e.isComposing || e.keyCode === 229) return;
      e.preventDefault();
      if (!$("#wb-assistant-send").disabled) e.currentTarget.form.requestSubmit();
    });
    // The second click of a double click is not another question.
    $("#wb-assistant-suggestions").addEventListener("click", (e) => {
      const button = e.target.closest("button");
      if (button && !(e.detail > 1)) void askCommon(button);
    });
    $("#wb-assistant-retry").addEventListener("click", () => {
      if (!assisting) return;
      if (!viewport.matches) questionField().focus({ preventScroll: true });
      void readSummary(assisting);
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
    assistant().addEventListener("submit", (e) => {
      e.preventDefault();
      return submitQuestion(questionField().value.trim());
    });
    viewport.addEventListener("change", () => {
      if (!assistant().open) return;
      confirming?.abort(); // the panel is about to be shown above it
      assistant().close();
      showAssistant();
    });
    function closeSnooze() { snoozing = ""; if (snooze().open) snooze().close(); }
    function refreshLang() {
      if (assistant().open && assisting) showContext(assisting, assisting.id ? module() : null);
    }
    return { state: storage.read, migrate: storage.migrate, handleReview, openAssistant, toggleAssistant, syncPage, closeSnooze, refreshLang,
      clearAnswers() { closeAssistant(); answers.clear(); }, close() { closeAssistant(); closeSnooze(); } };
  }
  window.duomuWorkbenchTools = { mount, mountAnswers, snoozeOptions };
})();
