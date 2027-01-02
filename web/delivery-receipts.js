(() => {
  const tx = (k, zh, v) => globalThis.DuomuI18n ? globalThis.DuomuI18n.t(k, v, zh)
    : v ? zh.replace(/\{(\w+)\}/g, (_, m) => v[m] ?? "") : zh;
  const states = {
    sending: ["run", "loader-circle", "rcpt.sending", "发送中…"],
    delivered: ["ok", "check", "rcpt.delivered", "已送达"],
    refused: ["bad", "circle-alert", "rcpt.refused", "这次模型没有回答"],
    interrupted: ["bad", "circle-alert", "rcpt.interrupted", "处理受阻"],
    in_session: ["ok", "check", "rcpt.in_session", "已送进会话"],
    unknown: ["warn", "circle-alert", "rcpt.unknown", "不确定送进去没有"],
    failed: ["bad", "circle-x", "rcpt.failed", "没送出"],
    queued: ["wait", "clock", "rcpt.queued", "排队"],
    offline: ["wait", "clock", "rcpt.offline", "等电脑上线后发送"],
  };
  const { svg } = duomuIcons;

  const rejectLabels = {
    network: "rcpt.reject.network",
    pane: "rcpt.reject.pane",
    generation: "rcpt.reject.generation",
    screen: "rcpt.reject.screen",
    log: "rcpt.reject.log",
    busy: "rcpt.reject.busy",
  };
  const rejectFallback = {
    network: "网络中断，确认证据未能回传",
    pane: "目标窗格已关闭或换代",
    generation: "已有新的重试，旧尝试不再确认",
    screen: "终端里没有看到这条消息",
    log: "会话日志锚点缺失或失效",
    busy: "窗格被占用，排队等待超时",
  };
  function rejectClassLabel(cls) {
    const key = rejectLabels[cls];
    return key ? tx(key, rejectFallback[cls]) : "";
  }

  function button(esc, action, label, id = "", attrs = "", trigger = "") {
    const trig = trigger ? ` data-receipt-trigger="${esc(trigger)}"` : "";
    return `<button type="button" data-receipt-action="${action}" data-receipt-id="${esc(id)}"${trig}${attrs ? " " + attrs : ""}>${label}</button>`;
  }

  function actionableFailedItems(e) {
    return (Array.isArray(e?.failed_items) ? e.failed_items : []).filter((it) => {
      const s = it?.receipt?.state;
      return s === "unknown" || s === "failed";
    });
  }

  function activeReceipt(e) {
    const items = actionableFailedItems(e);
    const r = e?.receipt;
    if (r && (r.state === "unknown" || r.state === "failed" || !items.length)) {
      return { r, items, trigger: r.trigger_id || e?.trigger_id || "" };
    }
    if (!items.length) return { r, items, trigger: e?.trigger_id || "" };
    const last = items[items.length - 1];
    return { r: last.receipt, items, trigger: last.trigger_id || last.receipt.trigger_id || "" };
  }

  function line(e, esc, time, href, silentAck) {
    const { r, trigger } = activeReceipt(e);
    if (!r || !states[r.state]) return "";
    const id = e.id || e.client_id;
    const act = (action, text, attrs = "", trig = "") => button(esc, action, text, id, attrs, trig);
    const at = r.finished || r.started || r.received || e.at;
    let extra = act("detail", time(at), `class="receipt-time" aria-label="${esc(tx("rcpt.detailAria", "投递详情"))}"`);
    const reasonText = r.reason ? (globalThis.DuomuI18n?.localizeServerText?.(r.reason) ?? r.reason) : "";
    const reason = reasonText ? `<span class="receipt-reason">${esc(reasonText)}</span>` : "";
    if (r.state === "unknown") {
      extra = (href ? act("check", esc(tx("rcpt.checkSession", "去会话核对"))) : "") + act("detail", esc(tx("rcpt.detail", "详情")));
    } else if (r.state === "failed") {
      extra = reason + (r.retry ? act("retry", esc(tx("common.retry", "重试")), "", trigger) : "") + act("delete", esc(tx("common.delete", "删除"))) + extra;
    } else if (r.state === "offline") {
      extra = reason + act("cancel", esc(tx("common.cancel", "取消"))) + extra;
    }
    return e.model_refused ? status("refused", extra) : status(r.state, extra, silentAck);
  }

  function status(state, extra = "", silentAck = false) {
    const [tone, icon, key, zh] = silentAck ? ["silent-ack", "check", "rcpt.silentAck", "已记下"] : states[state];
    return `<div class="delivery-receipt ${tone}" aria-live="polite">${svg(icon)}<span class="receipt-label">${tx(key, zh)}</span>${extra}</div>`;
  }

  function banner(items, esc) {
    const notice = globalThis.duomuInlineNotice?.("offline-receipts", items.map(r => r.trigger_id || r.entry_id));
    if (!items.length || notice?.hidden) return "";
    const names = [...new Set(items.map((r) => r.machine_name))];
    const who = names.length === 1 ? names[0] : tx("rcpt.targetComputer", "目标电脑");
    return `${svg("clock")}<span><b>${esc(tx("rcpt.offlineBanner", "{n} 条消息等 {who} 上线后发送", { n: items.length, who }))}</b>${esc(tx("rcpt.offlineBannerSub", " · 上线后按顺序送进原会话，你可以先取消"))}</span>${button(esc, "cancel-all", esc(tx("rcpt.cancelAll", "全部取消")), "", 'class="btn small ghost"')}${notice?.button || ""}`;
  }

  function detail(dialog, e, esc, time, href, silentAck) {
    const { r, items, trigger } = activeReceipt(e), id = e.id || e.client_id;
    const unknown = r.state === "unknown", failed = r.state === "failed";
    const step = (label, at) => [at ? "ok" : "skip", label, at];
    const reached = r.submitted || r.confirmed;
    const reasonText = r.reason ? (globalThis.DuomuI18n?.localizeServerText?.(r.reason) ?? r.reason) : "";
    const readBack = r.confirmed ? step(tx("rcpt.readBackOk", "回读：在会话里找到了这条消息"), r.confirmed)
      : unknown || failed ? [unknown ? "warn" : "bad", unknown && r.started ? tx("rcpt.readBackPrefix", "回读：{reason}", { reason: reasonText }) : reasonText, r.finished]
      : step(tx("rcpt.readBackWait", "回读确认"));
    // Surface which evidence gate refused the attempt so an "unknown" receipt
    // is diagnosable instead of only carrying a generic sentence. The screen
    // class restates what r.reason already says (typed in the box / not seen),
    // so appending it would duplicate or contradict the reason; only classes
    // that add a distinct dimension (network, pane, generation, log, busy) show.
    const rejectLabel = r.reject_class === "screen" ? "" : rejectClassLabel(r.reject_class);
    if (rejectLabel && readBack[1]) {
      readBack[1] = `${readBack[1]} · ${rejectLabel}`;
    }
    const steps = e.role === "user" ? [
      step(tx("rcpt.stepSent", "你发出"), e.at),
      step(tx("rcpt.stepHub", "hub 收到并存下"), r.received),
      step(reached || !r.started ? tx("rcpt.stepToDuomu", "交给 Duomu") : tx("rcpt.stepDelivering", "开始投递给 Duomu"), reached || r.started),
      readBack,
    ] : [
      step(tx("rcpt.stepDispatched", "Duomu 派出"), r.received || e.at),
      step(reached ? tx("rcpt.stepMachineGot", "{name} 收到", { name: r.machine_name }) : tx("rcpt.stepMachineWait", "电脑接收"), reached),
      step(r.confirmed ? (r.pane_id ? tx("rcpt.stepWrotePane", "写入会话（窗格 {pane}）", { pane: r.pane_id }) : tx("rcpt.stepWrote", "写入会话"))
        : r.submitted ? tx("rcpt.stepHerdr", "herdr 接受输入") : r.started ? tx("rcpt.stepTrying", "尝试写入会话") : tx("rcpt.stepWrote", "写入会话"), reached || r.started),
      readBack,
    ];
    if (e.model_refused) steps.push(["bad", tx("rcpt.refused", "这次模型没有回答")]);
    else if (r.state === "interrupted") steps.push(["bad", tx("rcpt.stepInterrupted", "Duomu 处理消息时出错")]);
    const itemList = items.length > 1 ? `<ul class="receipt-failed-items">${items.map((it) => {
      const ir = it.receipt;
      const label = it.preview ? `#${it.trigger_id}「${it.preview}」` : `#${it.trigger_id}`;
      const action = ir.state === "failed" ? "retry" : "resend";
      const btnText = ir.state === "failed" ? esc(tx("common.retry", "重试")) : esc(tx("rcpt.confirmResend", "确认没送到，重发"));
      const btn = ir.retry ? button(esc, action, btnText, id, 'class="btn small"', it.trigger_id) : "";
      return `<li><span class="receipt-failed-text">${esc(label)}</span>${btn}</li>`;
    }).join("")}</ul>` : "";
    const stepIcons = { ok: "circle-check", warn: "circle-alert", bad: "circle-x", skip: "circle-dot" };
    dialog.querySelector("h3").innerHTML = `${svg(unknown ? "circle-alert" : "check")} ${esc(unknown ? tx("rcpt.unknown", "不确定送进去没有") : tx("rcpt.title", "送达回执"))}`;
    dialog.querySelector(".sheet-body").innerHTML = `<div class="receipt-quote">${esc(e.text)}</div>
      <ol class="receipt-steps">${steps.map(([tone, text, at]) => `<li class="${tone}">${svg(stepIcons[tone])}<span>${esc(text)}</span><time>${at ? esc(time(at)) : "—"}</time></li>`).join("")}</ol>
      ${itemList}
      ${silentAck ? `<p class="receipt-note">${esc(tx("rcpt.silentNote", "Duomu 已记下这条消息。"))}</p>` : ""}
      <p class="receipt-note">${unknown ? tx("rcpt.unknownNote", "可能已经送进去了，只是确认没回来。Duomu <b>不会自动重发</b>。请先去会话里核对，确实没有再重发。") : esc(tx("rcpt.normalNote", "回执只说明消息到了哪一步，任务进展请看会话和任务卡。"))}</p>`;
    dialog.querySelector(".sheet-foot").innerHTML = unknown
      ? (href ? button(esc, "check", svg("terminal") + esc(tx("rcpt.openCheck", "打开会话核对")), id, 'class="btn"') : "") +
        (r.retry ? button(esc, "resend", esc(tx("rcpt.confirmResend", "确认没送到，重发")), id, 'class="btn"', trigger) : "")
      : `<button class="btn" type="submit">${esc(tx("rcpt.gotIt", "知道了"))}</button>`;
    if (!dialog.open) dialog.showModal();
  }

  window.duomuDeliveryReceipts = { line, banner, detail, status, active: activeReceipt };
})();
