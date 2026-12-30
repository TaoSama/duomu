(() => {
  const tx = (k, zh, vars) => globalThis.DuomuI18n?.t(k, vars, zh) ?? (vars ? String(zh).replace(/\{(\w+)\}/g, (_, n) => vars[n] ?? "") : zh);
  const fmtCache = new Map();
  let lastTz = "";
  const readTzKey = () => {
    let iana = "";
    try { iana = new Intl.DateTimeFormat().resolvedOptions().timeZone || ""; } catch {}
    const winter = new Date(Date.UTC(2026, 0, 1, 12)).getTimezoneOffset();
    const summer = new Date(Date.UTC(2026, 6, 1, 12)).getTimezoneOffset();
    return `${iana}|${winter}|${summer}|${new Date().getTimezoneOffset()}`;
  };
  const formatTime = (ms, tz = readTzKey()) => {
    if (tz !== lastTz) { fmtCache.clear(); lastTz = tz; }
    const locale = globalThis.DuomuI18n?.locale?.() || "zh-CN";
    let fmt = fmtCache.get(locale);
    if (!fmt) {
      fmt = new Intl.DateTimeFormat(locale, { hour: "2-digit", minute: "2-digit", hourCycle: "h23" });
      fmtCache.set(locale, fmt);
    }
    return fmt.format(ms);
  };

  function ensureDraftListeners(section) {
    if (!section || section._wbDraftListeners || typeof section.addEventListener !== "function") return;
    section._wbDraftListeners = true;
    section.addEventListener("compositionstart", (e) => {
      if (e.target?.id === "wb-triage-draft") e.target._wbComposing = true;
    }, true);
    section.addEventListener("compositionend", (e) => {
      if (e.target?.id === "wb-triage-draft") e.target._wbComposing = false;
    }, true);
    section.addEventListener("blur", (e) => {
      const el = e.target;
      if (el?.id !== "wb-triage-draft" || el._wbPendingDefault === undefined) return;
      const next = el._wbPendingDefault;
      delete el._wbPendingDefault;
      if (el.value === el.defaultValue) {
        el.defaultValue = next;
        el.value = next;
      } else {
        el.defaultValue = next;
      }
    }, true);
  }

  function sync(target) {
    for (const details of target.querySelectorAll("[data-wb-triage-quote]")) {
      const quote = details.previousElementSibling;
      details.hidden = !details.open && quote.scrollHeight <= quote.clientHeight + 1;
    }
  }

  function buildParts({ esc, ico, item, tz }) {
    const back = `<a class="wb-triage-back" href="#/wb" data-wb-home>${ico("chevron-left")}${tx("wb.pageToday", "今天")}</a>`;
    if (!item) {
      const inner = `<div class="wb-triage-content">${back}<h2 id="wb-triage-title">${tx("wb.triageGone", "这条待处理事项已不可用")}</h2></div>`;
      return {
        missing: true,
        itemId: "",
        inner,
        html: `<section class="wb-triage" tabindex="-1" aria-labelledby="wb-triage-title">${inner}</section>`,
      };
    }

    const activeTz = tz || readTzKey();
    const { id, title, source, at, body, quote, href } = item;
    const formatText = window.duomuWorkbenchText;
    const url = /^#\/d\/(?:pane\/)?[\w~.@%-]+$/.test(href || "") ? esc(href) : "";
    const when = Date.parse(at);
    const stamp = Number.isFinite(when) ? `<time datetime="${esc(at)}">${formatTime(when, activeTz)}</time>` : esc(at);
    const shownSource = source ? String(source).replace(/^Collie(?=$|\s|·)/i, "Duomu") : "";
    const sourceName = shownSource ? `${ico(shownSource.startsWith("Duomu") ? "wb-duomu" : "message-square-text")}<span>${esc(shownSource)}</span>` : "";
    const review = item.review?.state !== "snoozed" ? "" : item.review.here ? tx("wb.triageLocalSnoozed", "本机已稍后") : tx("wb.triageSnoozed", "已稍后");
    const handed = Date.parse(item.handedAt || "");
    const handedText = Number.isFinite(handed) ? `${tx("wb.triageDelegated", "已交给 Duomu")} ${formatTime(handed, activeTz)}` : "";
    const sourceLine = [sourceName, stamp, handedText && `<span>${handedText}</span>`, review && `<span>${review}</span>`].filter(Boolean)
      .join('<span class="wb-triage-sep" aria-hidden="true">·</span>');
    // Without what it asks on screen, a dialog offers no answer.
    const dialog = item.isWorker ? item.dialog || { missing: true } : null;
    const choices = dialog || item.unsent ? [] : (item.options || []).filter(Boolean);
    const worker = item.isWorker || /worker|会话确认|Session prompt/i.test(source || "");
    const sourceRole = worker ? tx("wb.triageWorker", "这是 worker 发起的确认。") : tx("wb.triageNormal", "这项确认正在等你处理。");
    const nextStep = choices.length ? tx("wb.triageChoices", "有 {n} 个选项，请在原决策里选择。", { n: choices.length }) : tx("wb.triageNoChoices", "打开原决策核对内容后再确认。");
    const judgment = sourceRole + nextStep;
    const draft = choices.length
      ? `请帮我比较这 ${choices.length} 个选项，说明你的建议和依据，等我确认。`
      : "请帮我核对这项待确认的内容，整理关键信息，等我确认。";
    const quoteParts = [body && !dialog ? formatText.markup(body, esc) : ""];
    if (quote?.text && quote.text.trim() !== body?.trim()) {
      const quoteWho = /^(?:collie|router|duomu)$/i.test(String(quote.who || "").trim()) ? "Duomu" : (quote.who || "");
      quoteParts.push([formatText.markup(quoteWho, esc), formatText.markup(quote.text, esc)].filter(Boolean).join("\n"));
    }
    const original = quoteParts.filter(Boolean).join("\n\n");
    const options = choices.map((choice) =>
      `<li><button type="button" class="btn" data-wb-triage-action="pick" data-wb-item="${esc(id)}" data-wb-choice="${esc(choice)}">${esc(choice)}</button></li>`).join("");
    const label = formatText.title(title) || tx("wb.briefSrcPending", "待确认");
    // The original already opens with the title: say it once.
    const flat = (text) => text.replace(/\s+/g, " ").trim();
    const opening = flat(label.replace(/…$/, "")), whole = body && !dialog ? flat(formatText.preview(body)) : "";
    const quoted = whole.startsWith(opening) && (label.endsWith("…") || !/^[\p{L}\p{N}_-]/u.test(whole.slice(opening.length)));
    const context = item.context.map(({ label, text }) => `<div class="wb-triage-fact">
      <dt>${esc(label)}</dt><dd>${formatText.markup(text, esc)}</dd></div>`).join("");
    const action = (name, label) => `<button type="button" class="btn ghost" data-wb-triage-action="${name}" data-wb-item="${esc(id)}">${label}</button>`;
    // The chat card's own buttons: a report is acknowledged, a question without
    // a required choice can be ignored, a terminal dialog only takes a choice.
    const settle = item.unsent ? action("resend", tx("wb.capRetry", "重试")) : dialog ? "" : choices.length
      ? (item.requireChoice ? "" : action("ignore", tx("chat.dismiss", "忽略")))
      : item.check ? action("ack", tx("chat.ack", "已看")) : "";
    const draftLabel = tx("wb.triageDraftLabel", "交给 Duomu 的草稿");
    const dialogHTML = !dialog ? "" : dialog.html || (dialog.loading
      ? `<p class="wb-triage-dialog-note" role="status">${tx("common.loading", "加载中…")}</p>`
      : `<p class="wb-triage-dialog-note" role="status">${tx("wb.triageDialogGone", "这里读不到要确认的内容")}</p>`);
    const beforeDraft = `${back}
      ${sourceLine || url ? `<div class="wb-triage-source">${sourceLine}
        ${url ? `<a class="wb-triage-original" href="${url}">${tx("wb.triageOpenOrig", "在原处打开")}${ico("external-link")}</a>` : ""}
      </div>` : ""}
      <h2 id="wb-triage-title"${quoted ? ' class="visually-hidden"' : ""}>${esc(label)}</h2>
      ${item.unsent ? `<p class="wb-triage-dialog-note" role="status">${esc(tx("wb.triageUnsent", "已选「{choice}」，没有收到 Hub 的确认", { choice: item.unsent }))}</p>` : ""}
      ${original ? `<blockquote class="wb-triage-quote">
        <p id="wb-triage-quote-text">${original}</p>
        <details data-wb-triage-quote="${esc(id)}" hidden><summary aria-controls="wb-triage-quote-text">
          <span class="wb-triage-expand">${tx("common.expand", "展开")}</span><span class="wb-triage-collapse">${tx("common.collapse", "收起")}</span>
        </summary></details>
      </blockquote>` : ""}
      ${dialog ? dialogHTML : `<section class="wb-triage-judgment">
        <h3>${ico("sparkles")}${tx("wb.triageJudgment", "Duomu 的判断")}</h3><p>${esc(judgment)}</p>
      </section>`}`;
    const draftBlock = `<div class="wb-triage-draft">
        <label for="wb-triage-draft">${draftLabel}</label>
        <textarea id="wb-triage-draft" rows="2" data-item="${esc(id)}">${esc(draft)}</textarea>
      </div>`;
    const afterDraft = `${url ? `<div class="wb-triage-actions" role="group" aria-label="${esc(tx("wb.triageActsAria", "待处理操作"))}">
        <a class="btn primary" href="${url}">${dialog && !dialog.html ? tx("wb.triageOpenSession", "去会话里看") : tx("wb.triageOpenDecision", "打开决策")}</a>
        ${item.unsent ? "" : action("delegate", tx("inbox.handoffBtn", "交给 Duomu"))}
        <span class="wb-triage-actions-spacer"></span>
        ${item.unsent ? "" : action("snooze", tx("wb.triageLater", "稍后"))}${settle}
      </div>` : ""}
      ${context || options ? `<section class="wb-triage-context"><h3>${tx("wb.triageContext", "上下文")}</h3>
        ${options ? `<div class="wb-triage-fact"><span>${tx("wb.triageOptions", "选项")}</span><ul class="wb-triage-options" aria-label="${esc(tx("wb.triageOptionsAria", "决策选项"))}">${options}</ul></div>` : ""}
        ${context ? `<dl>${context}</dl>` : ""}</section>` : ""}`;
    const inner = `<div class="wb-triage-content">
      ${beforeDraft}
      ${draftBlock}
      ${afterDraft}
    </div>`;
    return {
      missing: false,
      itemId: id,
      beforeDraft,
      draftLabel,
      defaultDraft: draft,
      afterDraft,
      inner,
      html: `<section class="wb-triage" tabindex="-1" aria-labelledby="wb-triage-title">${inner}</section>`,
    };
  }

  function render(args) {
    return buildParts(args).html;
  }

  // Update a mounted <section class="wb-triage"> without detaching or recreating
  // the live #wb-triage-draft textarea when editing the same decision item.
  function patch(section, args) {
    ensureDraftListeners(section);
    const parts = buildParts(args);
    if (section._triageHTML === parts.html) return false;
    const openQuotes = new Set(
      [...section.querySelectorAll("details[open][data-wb-triage-quote]")].map((node) => node.dataset.wbTriageQuote)
    );
    const contentEl = section.querySelector(".wb-triage-content");
    const draftBox = contentEl?.querySelector(".wb-triage-draft");
    const draftEl = draftBox?.querySelector("#wb-triage-draft[data-item]");
    if (!parts.missing && contentEl && draftBox && draftEl?.dataset.item === parts.itemId && typeof document?.createElement === "function") {
      if (section._triageBefore !== parts.beforeDraft) {
        const beforeNodes = [];
        let cur = contentEl.firstElementChild;
        while (cur && cur !== draftBox) {
          beforeNodes.push(cur);
          cur = cur.nextElementSibling;
        }
        for (const node of beforeNodes) node.remove();
        const box = document.createElement("div");
        box.innerHTML = parts.beforeDraft;
        for (const child of [...box.children]) contentEl.insertBefore(child, draftBox);
        section._triageBefore = parts.beforeDraft;
      }
      const labelEl = draftBox.querySelector('label[for="wb-triage-draft"]');
      if (labelEl && labelEl.textContent !== parts.draftLabel) labelEl.textContent = parts.draftLabel;
      if (draftEl.value === draftEl.defaultValue && draftEl.defaultValue !== parts.defaultDraft) {
        if (document.activeElement === draftEl || draftEl._wbComposing) {
          draftEl._wbPendingDefault = parts.defaultDraft;
        } else {
          delete draftEl._wbPendingDefault;
          draftEl.defaultValue = parts.defaultDraft;
          draftEl.value = parts.defaultDraft;
        }
      } else if (draftEl.defaultValue === parts.defaultDraft) {
        delete draftEl._wbPendingDefault;
      }
      if (section._triageAfter !== parts.afterDraft) {
        const afterNodes = [];
        let cur = draftBox.nextElementSibling;
        while (cur) {
          afterNodes.push(cur);
          cur = cur.nextElementSibling;
        }
        for (const node of afterNodes) node.remove();
        const box = document.createElement("div");
        box.innerHTML = parts.afterDraft;
        for (const child of [...box.children]) contentEl.append(child);
        section._triageAfter = parts.afterDraft;
      }
      for (const quote of section.querySelectorAll("details[data-wb-triage-quote]")) {
        quote.open = openQuotes.has(quote.dataset.wbTriageQuote);
      }
      section._triageHTML = parts.html;
      return true;
    }
    section.innerHTML = parts.inner;
    section._triageHTML = parts.html;
    section._triageBefore = parts.beforeDraft || "";
    section._triageAfter = parts.afterDraft || "";
    for (const quote of section.querySelectorAll("details[data-wb-triage-quote]")) {
      quote.open = openQuotes.has(quote.dataset.wbTriageQuote);
    }
    return true;
  }

  window.duomuWorkbenchTriage = { render, patch, sync };
})();
