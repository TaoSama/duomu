// The machine self-check's fixed groups, summary and expandable evidence.
(() => {
  const tx = (k, zh, v) => globalThis.DuomuI18n
    ? globalThis.DuomuI18n.t(k, v, zh)
    : v ? String(zh).replace(/\{(\w+)\}/g, (_, m) => v[m] ?? "") : zh;
  const groups = [
    ["diag.grp.connect", "连通", "globe", [["heartbeat", "diag.chk.heartbeat", "Hub 心跳"], ["claude-api", "diag.chk.claude-api", "Claude 模型服务"], ["codex-api", "diag.chk.codex-api", "OpenAI 模型服务"], ["agy-api", "diag.chk.agy-api", "Antigravity 模型服务"]]],
    ["diag.grp.proxy", "代理", "shield-check", [["proxy", "diag.chk.proxy", "HTTPS 代理"]]],
    ["diag.grp.cmd", "Agent 命令", "terminal", [["claude", null, "claude"], ["codex", null, "codex"], ["agy", null, "antigravity"]]],
    ["diag.grp.res", "版本与资源", "cpu", [["version", null, "Duomu"], ["disk", "diag.chk.disk", "磁盘"], ["memory", "diag.chk.memory", "内存"]]],
  ];
  const checkDefs = new Map(groups.flatMap(([, , , rows]) => rows.map(([id, key, zh]) => [id, { key, zh }])));
  const checkTitle = (id) => {
    const def = checkDefs.get(id);
    return def ? (def.key ? tx(def.key, def.zh) : def.zh) : id;
  };
  const progressTotal = checkDefs.size;
  const statusIcon = { ok: "circle-check", bad: "circle-x", warn: "triangle-alert", skip: "circle-dot", run: "loader-circle", off: "wifi-off" };
  const checkStates = new Set(["ok", "bad", "warn", "skip"]);
  const icon = (name) => window.duomuIcons.svg(name);
  const tzKey = () => `${new Date(Date.UTC(2026, 0, 1, 12)).getTimezoneOffset()}|${new Date(Date.UTC(2026, 6, 1, 12)).getTimezoneOffset()}|${new Date().getTimezoneOffset()}`;
  const reportStampFmt = new Map();
  let reportStampTz = "";
  const formatReportStamp = (at) => {
    const d = new Date(at);
    if (isNaN(d)) return "Invalid Date";
    const tz = tzKey();
    if (tz !== reportStampTz) { reportStampFmt.clear(); reportStampTz = tz; }
    const loc = globalThis.DuomuI18n?.locale?.() || undefined;
    const key = loc || "";
    let fmt = reportStampFmt.get(key);
    if (!fmt) {
      fmt = new Intl.DateTimeFormat(loc, {
        year: "numeric", month: "numeric", day: "numeric",
        hour: "2-digit", minute: "2-digit", second: "2-digit", hourCycle: "h23",
      });
      reportStampFmt.set(key, fmt);
    }
    return fmt.format(d);
  };
  let clockFmt = {}, clockTz = "";
  const clock = (at) => {
    const d = new Date(at);
    if (isNaN(d)) return "Invalid Date";
    const tz = tzKey();
    if (tz !== clockTz) { clockFmt = {}; clockTz = tz; }
    const en = !!globalThis.DuomuI18n?.isEn?.();
    const key = en ? "en" : "zh";
    const fmt = clockFmt[key] || (clockFmt[key] = new Intl.DateTimeFormat(en ? "en-US" : "zh-CN", {
      hour: "2-digit", minute: "2-digit", hourCycle: "h23",
    }));
    return fmt.format(d);
  };
  const normalizeSub = (id, sub) => (id === "proxy" && sub === "Collie 进程的代理环境") ? "Duomu 进程的代理环境" : sub;
  const normalizeEvidence = (id, evidence) => (id === "heartbeat" && Array.isArray(evidence))
    ? evidence.map(([ek, v]) => (ek === "方式" && v === "Collie 隧道往返") ? [ek, "Duomu 隧道往返"] : [ek, v])
    : (evidence || []);

  function summary(checks) {
    const byID = new Map(checks.map((c) => [c.id, c]));
    const ordered = [...checkDefs.keys()].map((id) => byID.get(id)).filter(Boolean);
    const bad = ordered.filter((c) => c.state === "bad"), warn = ordered.filter((c) => c.state === "warn");
    const models = bad.filter((c) => c.id.endsWith("-api"));
    const proxy = bad.find((c) => c.id === "proxy");
    const proxyModels = models.filter((c) => c.cause === "proxy-connect");
    const proxyIssue = proxyModels.length > 0;
    const first = bad[0] || warn[0];
    const colon = globalThis.DuomuI18n?.isEn?.() ? ": " : "：";
    const title = proxyIssue ? (proxy ? tx("diag.proxyNoResp", "Agent 连不上模型服务：代理没有响应") : tx("diag.proxyFail", "Agent 连不上模型服务：代理连接失败"))
      : first ? `${checkTitle(first.id)}${colon}${first.value}` : tx("diag.allOk", "一切正常");
    const status = bad.length ? "bad" : warn.length ? "warn" : "ok";
    const sep = globalThis.DuomuI18n?.isEn?.() ? ", " : "，";
    const count = [bad.length && tx("diag.badCount", "{n} 项异常", { n: bad.length }), warn.length && tx("diag.warnCount", "{n} 项注意", { n: warn.length })].filter(Boolean).join(sep)
      || (ordered.some((c) => c.state !== "ok") ? tx("diag.okPartial", "{n} 项通过", { n: ordered.filter((c) => c.state === "ok").length }) : tx("diag.okAll", "{n} 项都通过", { n: ordered.length }));
    const host = (proxy || checks.find((c) => c.id === "proxy"))?.evidence?.find(([k]) => k === "地址")?.[1] || "";
    return { status, title, count, host, proxyModels };
  }

  function copyReport(name, report) {
    const { title } = summary(report.checks);
    const checks = new Map(report.checks.map((c) => [c.id, c]));
    const stamp = formatReportStamp(report.at);
    return [tx("diag.reportSuffix", "{name} 自检", { name }), title, stamp, ...groups.flatMap(([gKey, gZh, , rows]) => [
      "", tx(gKey, gZh), ...rows.flatMap(([id, k, zh]) => {
        const c = checks.get(id);
        return c ? [`${k ? tx(k, zh) : zh} · ${c.value}`, ...normalizeEvidence(id, c.evidence).map(([ek, v]) => `  ${ek} · ${v}`)] : [];
      }),
    ])].join("\n");
  }

  function render(m, state, { esc, bytesText, updateCmd }) {
    const { report, partial, run, open, old, loading } = state;
    const btn = (act, text, i = "", cls = "small") => `<button type="button" class="btn ${cls}" data-diag-act="${act}">${i ? icon(i) : ""}${text}</button>`;
    const rerun = btn("run", tx("diag.rerun", "重新测"), "refresh-cw");
    const empty = (i, title, text, action = "") => `<section class="dg"><div class="dg-empty">${icon(i)}<h3>${title}</h3><p>${text}</p>${action}</div></section>`;
    if (!run && !report) {
      if (loading) return empty("loader-circle", tx("diag.loadingLast", "正在读取上次自检"), "");
      if (!m.online) return empty("wifi-off", tx("diag.offlineTitle", "{name} 离线，现在测不了", { name: esc(m.name) }), tx("diag.offlineEmpty", "这台电脑还没有自检结果。"));
      if (old) return empty("refresh-cw", tx("diag.oldTitle", "这台电脑的 Duomu 还不会自检"), tx("diag.oldText", "{name} 上是 {ver}，请更新后重试。", { name: esc(m.name), ver: esc(m.version || tx("diag.oldVerFallback", "旧版 Duomu")) }),
        `<button type="button" class="btn" data-copy="${esc(updateCmd)}">${icon("copy")}${tx("disk.copyUpdateCmd", "复制更新命令")}</button>`);
      return empty("list-checks", tx("diag.emptyTitle", "电脑在线，但 Agent 起不来？"), tx("diag.emptyText", "测一下这台电脑的 Agent 命令、代理、到模型服务的连通、Duomu 版本和资源。只读，十几秒。"),
        btn("run", tx("diag.runBtn", "测这台"), "play", "primary"));
    }

    const checks = run ? partial : report.checks;
    const { status, title, count, host, proxyModels } = summary(checks);
    let head = title, meta = "", actions = "", tone = status;
    if (run) {
      head = tx("diag.running", "正在测 {name}…", { name: m.name });
      meta = tx("diag.runningMeta", "已完成 {done} / {total} 项 · 只读检查", { done: checks.length, total: progressTotal });
      tone = "run";
      actions = btn("stop", tx("diag.stop", "停止"));
    } else if (!m.online) {
      head = tx("diag.offlineTitle", "{name} 离线，现在测不了", { name: m.name });
      meta = tx("diag.lastResultMeta", "下面是 {time} 那次的结果 · {title}", { time: clock(report.at), title });
      tone = "off";
      actions = `<button type="button" class="btn small" disabled>${icon("refresh-cw")}${tx("diag.rerun", "重新测")}</button>`;
    } else if (old) {
      head = tx("diag.oldTitle", "这台电脑的 Duomu 还不会自检");
      meta = tx("diag.lastResultMeta", "下面是 {time} 那次的结果 · {title}", { time: clock(report.at), title });
      tone = "warn";
      actions = `<button type="button" class="btn small" data-copy="${esc(updateCmd)}">${icon("copy")}${tx("disk.copyUpdateCmd", "复制更新命令")}</button>`;
    } else {
      meta = tx("diag.checkedMeta", "检查于 {time} · 用时 {sec} 秒 · {count}", { time: clock(report.at), sec: (report.ms / 1000).toFixed(1), count });
      actions = btn("copy", tx("diag.copyResult", "复制结果"), "copy") + rerun;
    }
    const listSep = globalThis.DuomuI18n?.isEn?.() ? ", " : "、";
    const proxyDetail = !run && m.online && !old && proxyModels.length ? `<div class="dg-next">
      <div><b>${tx("diag.whyTitle", "为什么电脑在线却起不来：")}</b>${host ? tx("diag.proxyHostFail", "HTTPS 代理（{host}）连接失败，", { host: esc(host) }) : tx("diag.proxyPlainFail", "HTTPS 代理连接失败，")}${tx("diag.unreachableTail", "{models}不可达。Hub 隧道仍有回应，所以电脑显示在线。", { models: esc(proxyModels.map((c) => checkTitle(c.id)).join(listSep)) })}</div>
      <div><b>${tx("diag.nextTitle", "可以先：")}</b>${tx("diag.nextText", "确认代理软件已启动，或核对代理设置并重开会话，然后点「重新测」。")}</div>
      <div class="dg-acts">${btn("command", tx("diag.copyVerify", "复制核对命令"), "terminal")}${btn("proxy", tx("diag.viewProxy", "查看代理检查"), "", "small ghost")}</div></div>` : "";
    const byID = new Map(checks.map((c) => [c.id, c]));
    const rows = groups.map(([gKey, gZh, i, defs]) => `<div class="dg-group"><h4>${icon(i)}${tx(gKey, gZh)}</h4>${defs.map(([id, k, zh]) => {
      const label = k ? tx(k, zh) : zh;
      const c = byID.get(id);
      if (!c && !run) return "";
      const s = !c ? "run" : checkStates.has(c.state) ? c.state : "skip";
      const sub = c?.free != null ? tx("diag.freeSpace", "剩 {size}", { size: bytesText(c.free) }) : normalizeSub(id, c?.sub) || (id === "heartbeat" ? tx("diag.heartbeatSub", "这台电脑和 hub 之间") : "");
      const evidence = normalizeEvidence(id, c?.evidence);
      const expanded = open.has(id) && !!c;
      return `<button type="button" class="dg-check" aria-expanded="${expanded}" aria-controls="dg-${id}" data-diag-check="${id}" ${c ? "" : "disabled"}>
        <span class="dg-status ${s}">${icon(statusIcon[s])}</span><span><span class="dg-title">${label}</span>${sub ? `<span class="dg-sub">${esc(sub)}</span>` : ""}</span>
        <span class="dg-value ${s}">${esc(c?.value || tx("diag.checking", "检查中"))}</span><span class="dg-chevron">${icon("chevron-right")}</span>
      </button><div class="dg-evidence" id="dg-${id}" ${expanded ? "" : "hidden"}>
        ${evidence.length ? `<dl>${evidence.map(([ek, v]) => `<dt>${esc(ek)}</dt><dd>${esc(v)}</dd>`).join("")}</dl>` : ""}
        ${id === "proxy" ? `<p>${tx("diag.proxyPrivacy", "只显示代理地址和端口。自检不使用或上传代理账号、密码和令牌。")}</p>` : ""}
        ${id === "disk" ? btn("disk", tx("diag.seeDisk", "看磁盘去向 ›")) : ""}
        ${id === "version" && c?.state === "warn" ? `<p>${tx("diag.verUpdateTip", "更新命令在电脑卡片的「详情」里。")}</p>` : ""}
      </div>`;
    }).join("")}</div>`).join("");

    return `<section class="dg"><div class="dg-sum">
      <span class="dg-badge ${tone}">${icon(tone === "ok" ? "check" : statusIcon[tone])}</span>
      <div class="dg-heading" aria-live="polite"><h3>${esc(head)}</h3><p>${esc(meta)}</p></div><div class="dg-acts">${actions}</div>
    </div>${proxyDetail}${rows}</section>`;
  }

  // A fixed, credential-free command. It checks the same path when run in
  // the node's shell with the same proxy environment as Duomu.
  const verifyCommand = "curl -I --max-time 10 https://api.anthropic.com";
  window.duomuDiagnostics = { render, copyReport, verifyCommand };
})();
