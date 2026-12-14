collieApp.register(function* (shared) {
  "use strict";
  yield {
    get describeSpec() { return describeSpec; },
    get timerSpec() { return timerSpec; },
    get timerSubmitThread() { return timerSubmitThread; },
    get timerTimezoneFields() { return timerTimezoneFields; },
    get timerUpdatePayload() { return timerUpdatePayload; },
    get resetTimerForm() { return resetTimerForm; },
    get timerEditing() { return timerEditing; }, set timerEditing(value) { timerEditing = value; },
    get editTimer() { return editTimer; },
    get renderCustomClocks() { return renderCustomClocks; },
    get setDayButtons() { return setDayButtons; },
    get setTimerSelect() { return setTimerSelect; },
    get syncTimerForm() { return syncTimerForm; },
    get updateTimerChannels() { return updateTimerChannels; },
    get timersHTML() { return timersHTML; },
    get resolveTimerConflict() { return resolveTimerConflict; },
  };

  // ───────────────────────────── timers: picked, not typed
  const WEEK = [["mon", "一"], ["tue", "二"], ["wed", "三"], ["thu", "四"], ["fri", "五"], ["sat", "六"], ["sun", "日"]];
  const dayLabel = (d, zh) => globalThis.CollieI18n?.t("tm.day." + d) ?? zh;
  const ALL_DAYS = WEEK.map(([c]) => c);
  const WEEKDAYS_LIST = ["mon", "tue", "wed", "thu", "fri"];
  const sameDays = (a, b) => a.length === b.length && a.every((x, i) => x === b[i]);
  const UNIT = { m: "分钟", h: "小时" };
  let timerEditing = "";
  let timerList = [];
  // describeSpec turns "weekly mon,thu 09:00,18:00" into "每周一、四 09:00、18:00".
  function describeSpec(spec) {
    const f = String(spec || "").trim().split(/\s+/);
    const sep = globalThis.CollieI18n?.isEn?.() ? ", " : "、";
    const fmtClocks = (s) => String(s || "").split(",").filter(Boolean).join(sep);
    const unitLabel = (u) => globalThis.CollieI18n?.t("tm.unit." + u) ?? ({ d: "天", h: "小时", m: "分钟", s: "秒" }[u] || "秒");
    const dur = (d) => {
      const m = /^(\d+(?:\.\d+)?)([mhs])$/.exec(d || "");
      if (!m) return d;
      const n = +m[1];
      if (m[2] === "h" && n >= 24 && n % 24 === 0) return `${n / 24} ${unitLabel("d")}`;
      if (m[2] === "m" && n >= 60 && n % 60 === 0) return `${n / 60} ${unitLabel("h")}`;
      return `${n} ${unitLabel(m[2])}`;
    };
    switch (f[0]) {
      case "daily": return globalThis.CollieI18n?.t("tm.descDaily", { clocks: fmtClocks(f[1]) }) ?? `每天 ${fmtClocks(f[1])}`;
      case "weekdays": return globalThis.CollieI18n?.t("tm.descWeekdays", { clocks: fmtClocks(f[1]) }) ?? `工作日 ${fmtClocks(f[1])}`;
      case "weekly": {
        const days = (f[1] || "").split(",").map((d) => {
          const w = WEEK.find((x) => x[0] === d);
          return w ? dayLabel(w[0], w[1]) : d;
        }).join(sep);
        return globalThis.CollieI18n?.t("tm.descWeekly", { days, clocks: fmtClocks(f[2]) }) ?? `每周${days} ${fmtClocks(f[2])}`;
      }
      case "every": return globalThis.CollieI18n?.t("tm.descEvery", { dur: dur(f[1]) }) ?? `每隔 ${dur(f[1])}`;
      case "in": return globalThis.CollieI18n?.t("tm.descIn", { dur: dur(f[1]) }) ?? `${dur(f[1])}后（一次）`;
      case "at": return globalThis.CollieI18n?.t("tm.descAt", { date: f[1], time: f[2] || "" }) ?? `${f[1]} ${f[2] || ""}（一次）`;
    }
    return spec;
  }
  const pad2 = (n) => String(n).padStart(2, "0");
  const normalizeClock = (s) => {
    const m = /^(\d{1,2}):(\d\d)$/.exec(String(s || "").trim());
    if (!m) return "";
    const h = +m[1], min = +m[2];
    return h >= 0 && h <= 23 && min >= 0 && min <= 59 ? `${pad2(h)}:${m[2]}` : "";
  };
  const localStamp = (d) => `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())}T${pad2(d.getHours())}:${pad2(d.getMinutes())}`;
  const formatRFC3339Local = (d) => {
    const off = -d.getTimezoneOffset();
    const sign = off < 0 ? "-" : "+";
    const abs = Math.abs(off);
    return `${localStamp(d)}:00${sign}${pad2(Math.floor(abs / 60))}:${pad2(abs % 60)}`;
  };
  const defaultSoon = () => { const d = new Date(Date.now() + 60 * 60 * 1000); d.setMinutes(0); return d; };
  const clockItemHTML = (val, idx, removable) => `<span class="tm-clock-item"><input type="time" data-custom-clock value="${(0, shared.esc)(val)}" aria-label="${globalThis.CollieI18n?.t("tm.clockAria", { n: idx + 1 }) ?? `触发时间 ${idx + 1}`}"><button type="button" class="tm-clock-rm" data-rm-clock aria-label="${globalThis.CollieI18n?.t("tm.rmClockAria") ?? "移除时间"}"${removable ? "" : " hidden"}>${(0, shared.ico)("x")}</button></span>`;
  function renderCustomClocks(f, clocks) {
    const box = f.querySelector(".tm-clocks"), add = f.querySelector("[data-add-clock]");
    if (!box || !add) return;
    box.querySelectorAll(".tm-clock-item").forEach((el) => el.remove());
    const list = clocks.length ? clocks : ["09:00"];
    add.insertAdjacentHTML("beforebegin", list.map((v, i) => clockItemHTML(v, i, list.length > 1)).join(""));
  }
  function parseEveryDuration(dur) {
    const m = /^(?:(\d+)h)?(?:(\d+)m)?(?:(\d+)s)?$/.exec(String(dur || "").trim());
    if (!m || (!m[1] && !m[2] && !m[3])) return null;
    const h = +(m[1] || 0), min = +(m[2] || 0), s = +(m[3] || 0);
    if (s !== 0) return null;
    const totalMin = h * 60 + min;
    if (totalMin < 1) return null;
    if (totalMin % 1440 === 0) return { n: totalMin / 1440, u: "d", exact: !m[2] };
    if (totalMin % 60 === 0) return { n: totalMin / 60, u: "h", exact: !m[2] };
    return { n: totalMin, u: "m", exact: !m[1] };
  }
  function setDayButtons(f, scope, selected) {
    const set = new Set(selected);
    f.querySelectorAll(`.tm-days[data-days="${scope}"] button`).forEach((b) => b.classList.toggle("on", set.has(b.dataset.day)));
  }
  function setTimerSelect(sel, value, fallbackLabel) {
    if (!sel) return;
    sel.querySelectorAll("option[data-temp-opt]").forEach((o) => o.remove());
    if (value && ![...sel.options].some((o) => o.value === value)) {
      const opt = document.createElement("option");
      opt.value = value;
      opt.textContent = fallbackLabel || value;
      opt.dataset.tempOpt = "1";
      sel.appendChild(opt);
    }
    sel.value = value || "";
    (0, shared.syncPick)(sel);
  }
  function timerScheduleState(f) {
    const mode = f.dataset.mode || "weekdays";
    if (mode === "daily" || mode === "weekdays") return `${mode}|${f.clock?.value || ""}`;
    if (mode === "weekly") {
      const days = [...f.querySelectorAll('.tm-days[data-days="weekly"] button.on')].map((b) => b.dataset.day).join(",");
      return `weekly|${days}|${f.clock?.value || ""}`;
    }
    if (mode === "custom") {
      const days = [...f.querySelectorAll('.tm-days[data-days="custom"] button.on')].map((b) => b.dataset.day).join(",");
      const clocks = [...f.querySelectorAll("[data-custom-clock]")].map((el) => el.value).join(",");
      return `custom|${days}|${clocks}`;
    }
    if (mode === "every") return `every|${f.every_n?.value || ""}|${f.every_u?.value || ""}`;
    return `once|${f.at?.value || ""}`;
  }
  function timerScheduleChanged(f) {
    if (!f.dataset.editId) return true;
    if (f.dataset.editSchedule !== undefined) return timerScheduleState(f) !== f.dataset.editSchedule;
    return f.dataset.scheduleTouched === "1";
  }
  // The spec the timer form describes, or an error to show.
  function timerSpec(f) {
    if (f.dataset.preservedSpec && !timerScheduleChanged(f)) return { spec: f.dataset.preservedSpec };
    const mode = f.dataset.mode, clock = f.clock.value;
    if (["daily", "weekdays", "weekly"].includes(mode) && !/^\d\d:\d\d$/.test(clock)) return { err: globalThis.CollieI18n?.t("tm.errTime") ?? "选一个时间" };
    if (mode === "daily") return { spec: `daily ${clock}` };
    if (mode === "weekdays") return { spec: `weekdays ${clock}` };
    if (mode === "weekly") {
      const days = [...f.querySelectorAll('.tm-days[data-days="weekly"] button.on')].map((b) => b.dataset.day);
      return days.length ? { spec: `weekly ${days.join(",")} ${clock}` } : { err: globalThis.CollieI18n?.t("tm.errDay") ?? "选至少一天" };
    }
    if (mode === "custom") {
      const days = [...f.querySelectorAll('.tm-days[data-days="custom"] button.on')].map((b) => b.dataset.day);
      if (!days.length) return { err: globalThis.CollieI18n?.t("tm.errDay") ?? "选至少一天" };
      const valid = [...new Set([...f.querySelectorAll("[data-custom-clock]")].map((el) => el.value).filter((v) => /^\d\d:\d\d$/.test(v)))].sort();
      if (!valid.length) return { err: globalThis.CollieI18n?.t("tm.errOneTime") ?? "选至少一个时间" };
      if (sameDays(days, ALL_DAYS)) return { spec: `daily ${valid.join(",")}` };
      if (sameDays(days, WEEKDAYS_LIST)) return { spec: `weekdays ${valid.join(",")}` };
      return { spec: `weekly ${days.join(",")} ${valid.join(",")}` };
    }
    if (mode === "every") {
      const n = Math.floor(+f.every_n.value);
      if (!(n >= 1)) return { err: globalThis.CollieI18n?.t("tm.errInterval") ?? "间隔至少 1" };
      const u = f.every_u.value;
      return { spec: u === "d" ? `every ${n * 24}h` : `every ${n}${u}` };
    }
    const at = f.at.value;
    if (!at) return { err: globalThis.CollieI18n?.t("tm.errDateTime") ?? "选一个日期和时间" };
    const d = new Date(at);
    if (!Number.isFinite(d.getTime())) return { err: globalThis.CollieI18n?.t("tm.errDateTime") ?? "选一个日期和时间" };
    if (localStamp(d) !== at.slice(0, 16)) return { err: globalThis.CollieI18n?.t("tm.errInvalidLocal") ?? "这个时间因夏令时调整不存在，请换一个时间" };
    if (d <= new Date()) return { err: globalThis.CollieI18n?.t("tm.errPast") ?? "这个时间已经过去了" };
    return { spec: `at ${at.replace("T", " ")}`, at: formatRFC3339Local(d) };
  }
  function syncTimerForm(f) {
    const mode = f.dataset.mode;
    f.querySelectorAll(".tm-mode button").forEach((b) => b.classList.toggle("on", b.dataset.mode === mode));
    f.querySelectorAll("[data-show]").forEach((el) => { el.hidden = !el.dataset.show.split(" ").includes(mode); });
    const customOn = f.querySelectorAll('.tm-days[data-days="custom"] button.on').length === 7;
    const allBtn = f.querySelector("[data-all-days]");
    if (allBtn) {
      allBtn.classList.toggle("on", customOn);
      allBtn.setAttribute("aria-pressed", String(customOn));
    }
    const items = f.querySelectorAll(".tm-clock-item");
    items.forEach((item, idx) => {
      const inp = item.querySelector("[data-custom-clock]");
      if (inp) inp.setAttribute("aria-label", globalThis.CollieI18n?.t("tm.clockAria", { n: idx + 1 }) ?? `触发时间 ${idx + 1}`);
      const rm = item.querySelector("[data-rm-clock]");
      if (rm) rm.hidden = items.length <= 1;
    });
    const r = timerSpec(f), target = f.target.selectedOptions[0]?.textContent || "Collie";
    const sum = f.querySelector(".tm-sum");
    sum.textContent = r.err ? r.err : (globalThis.CollieI18n?.t("tm.summaryTo", { spec: describeSpec(r.spec), target: target.replace(/（.*）/, "") }) ?? `${describeSpec(r.spec)} · 交给 ${target.replace(/（.*）/, "")}`);
    sum.classList.toggle("err", !!r.err);
  }
  function timerSubmitThread(f) {
    const chosen = f.channel?.value || "";
    if (chosen) return chosen;
    const prev = f.dataset.editThread || "";
    return prev && !prev.startsWith("ext:") ? prev : "";
  }
  function timerTimezoneFields(f) {
    let timezone = "";
    try { timezone = Intl.DateTimeFormat().resolvedOptions().timeZone || ""; } catch {}
    const ref = f.dataset.mode === "once" && f.at?.value ? new Date(f.at.value) : new Date();
    const tz_offset = -(Number.isFinite(ref.getTime()) ? ref : new Date()).getTimezoneOffset();
    return timezone ? { timezone, tz_offset } : { tz_offset };
  }
  function timerUpdatePayload(f, r) {
    const body = {};
    if (timerScheduleChanged(f)) {
      body.spec = r.spec;
      if (r.at) body.at = r.at;
      Object.assign(body, timerTimezoneFields(f));
    }
    if (f.text.value !== (f.dataset.editText ?? "")) body.text = f.text.value;
    if (f.title_text && f.title_text.value.trim() !== (f.dataset.editTitle ?? "")) body.title = f.title_text.value.trim();
    const target = f.target?.value || "";
    if (target !== (f.dataset.editTarget ?? "")) body.target = target;
    if (f.channel && (f.channel.value || "") !== (f.dataset.editChannel ?? "")) body.thread = timerSubmitThread(f);
    // What this form opened with, for each field it changes: a save over
    // someone else's newer edit of the same field is refused, not silent.
    const seen = { spec: f.dataset.preservedSpec, timezone: f.dataset.editTimezone, title: f.dataset.editTitle, text: f.dataset.editText, target: f.dataset.matchTarget, thread: f.dataset.editThread };
    const ifMatch = {};
    for (const k of Object.keys(seen)) if (k in body && seen[k] !== undefined) ifMatch[k] = seen[k];
    if (Object.keys(ifMatch).length) body.if_match = ifMatch;
    return body;
  }
  const TIMER_FIELD = {
    spec: ["tm.fieldSpec", "时间"], timezone: ["tm.fieldTimezone", "时区"], title: ["tm.fieldTitle", "标题"], text: ["tm.fieldText", "内容"],
    target: ["tm.fieldTarget", "交给谁"], thread: ["tm.fieldThread", "发到哪里"],
  };
  const CONFLICT_VALUE_MAX = 60;
  const FIELD_SHOWN = {
    spec: (t) => describeSpec(t.spec),
    timezone: (t) => t.timezone || (0, shared.tx)("tm.zoneDefault", "默认"),
    target: (t) => t.target || "Collie",
    thread: (t) => (t.thread?.startsWith("ext:") ? (0, shared.convName)(t.thread) : "Collie"),
  };
  const timerFieldValue = (t, k) => {
    const v = FIELD_SHOWN[k] ? FIELD_SHOWN[k](t) : String(t[k] ?? "");
    const chars = Array.from(v);
    return chars.length > CONFLICT_VALUE_MAX ? chars.slice(0, CONFLICT_VALUE_MAX).join("") + "…" : v;
  };
  // resolveTimerConflict asks what to do when the timer changed elsewhere
  // since this form opened it, showing what it is now. It returns the body
  // to save again over the newer values, or null: the form keeps what was
  // typed, with a way to load the newer values instead.
  async function resolveTimerConflict(f, conflict, body) {
    const t = (...args) => (0, shared.tx)(...args);
    const cur = conflict.timer;
    const changes = (conflict.fields || []).map((k) =>
      t("tm.conflictField", "{field}：{value}", { field: t(...(TIMER_FIELD[k] || [k, k])), value: timerFieldValue(cur, k) })).join("\n");
    const keep = await (0, shared.ask)({
      title: t("tm.conflictTitle", "这条定时在别处改过了"),
      text: t("tm.conflictText", "现在是：\n{changes}\n保存会用你的版本覆盖它。", { changes }),
      ok: t("tm.conflictKeep", "仍用我的修改保存"), warn: true,
    });
    if (keep) {
      const ifMatch = {};
      for (const k of Object.keys(body.if_match || {})) ifMatch[k] = cur[k] ?? "";
      return { ...body, if_match: ifMatch };
    }
    const i = timerList.findIndex((x) => x.id === cur.id);
    if (i >= 0) timerList[i] = cur; else timerList.push(cur);
    (0, shared.toast)(t("tm.conflictKept", "你的修改还在表单里，没有保存"), "", {
      action: { label: t("tm.conflictLoad", "载入最新"), onClick: () => {
        if (f.dataset.editId !== cur.id) return;
        editTimer(cur.id);
        (0, shared.toast)(t("tm.conflictLoaded", "已载入最新内容"));
      } },
    });
    return null;
  }
  function resetTimerForm(f) {
    timerEditing = "";
    delete f.dataset.editId;
    delete f.dataset.editThread;
    delete f.dataset.editText;
    delete f.dataset.editTitle;
    delete f.dataset.editTarget;
    delete f.dataset.matchTarget;
    delete f.dataset.editChannel;
    delete f.dataset.editSchedule;
    delete f.dataset.preservedSpec;
    delete f.dataset.editTimezone;
    delete f.dataset.scheduleTouched;
    f.dataset.mode = "weekdays";
    f.clock.value = "09:00";
    setDayButtons(f, "weekly", ["mon"]);
    setDayButtons(f, "custom", ["mon"]);
    renderCustomClocks(f, ["09:00"]);
    f.every_n.value = "2";
    f.every_u.value = "h";
    (0, shared.syncPick)(f.every_u);
    f.at.value = localStamp(defaultSoon());
    f.text.value = "";
    if (f.title_text) f.title_text.value = "";
    setTimerSelect(f.target, "");
    if (f.channel) {
      setTimerSelect(f.channel, "");
      f.channel.closest("label").hidden = !collieExt.timerChannels(shared.autoData.inbox);
    }
    const head = f.closest(".card")?.querySelector(".card-h");
    if (head) head.innerHTML = (0, shared.cardTitle)("alarm-clock", globalThis.CollieI18n?.t("tm.newTitle") ?? "新建定时");
    const cancel = f.querySelector("[data-cancel-edit]");
    if (cancel) cancel.hidden = true;
    const submit = f.querySelector('button[type="submit"]');
    if (submit) submit.textContent = globalThis.CollieI18n?.t("dev.add") ?? "添加";
    (0, shared.$$)("#auto-body li.row.is-editing").forEach((el) => el.classList.remove("is-editing"));
    syncTimerForm(f);
  }
  function editTimer(id) {
    const t = timerList.find((x) => x.id === id);
    const f = (0, shared.$)("#timer-form");
    if (!t || !f) return;
    timerEditing = t.id;
    f.dataset.editId = t.id;
    f.dataset.editThread = t.thread || "";
    f.dataset.preservedSpec = t.spec || "";
    f.dataset.editTimezone = t.timezone || "";
    delete f.dataset.scheduleTouched;
    const parts = String(t.spec || "").trim().split(/\s+/);
    if (parts[0] === "daily" || parts[0] === "weekdays") {
      const rawClocks = (parts[1] || "").split(",").filter(Boolean);
      const normClocks = rawClocks.map(normalizeClock);
      const allValid = normClocks.length > 0 && normClocks.every(Boolean);
      const clocks = allValid ? normClocks : normClocks.filter(Boolean);
      if (rawClocks.length > 1) {
        f.dataset.mode = "custom";
        setDayButtons(f, "custom", parts[0] === "daily" ? ALL_DAYS : WEEKDAYS_LIST);
        renderCustomClocks(f, clocks.length ? clocks : ["09:00"]);
      } else {
        f.dataset.mode = parts[0];
        f.clock.value = clocks[0] || "09:00";
      }
    } else if (parts[0] === "weekly") {
      const days = (parts[1] || "mon").split(",").filter(Boolean);
      const rawClocks = (parts[2] || "").split(",").filter(Boolean);
      const normClocks = rawClocks.map(normalizeClock);
      const allValid = normClocks.length > 0 && normClocks.every(Boolean);
      const clocks = allValid ? normClocks : normClocks.filter(Boolean);
      if (rawClocks.length > 1) {
        f.dataset.mode = "custom";
        setDayButtons(f, "custom", days);
        renderCustomClocks(f, clocks.length ? clocks : ["09:00"]);
      } else {
        f.dataset.mode = "weekly";
        setDayButtons(f, "weekly", days);
        f.clock.value = clocks[0] || "09:00";
      }
    } else if (parts[0] === "every") {
      f.dataset.mode = "every";
      const parsed = parseEveryDuration(parts[1]);
      if (parsed) {
        f.every_n.value = String(parsed.n);
        f.every_u.value = parsed.u;
        (0, shared.syncPick)(f.every_u);
      }
    } else if (parts[0] === "at" && parts[1]) {
      f.dataset.mode = "once";
      const nextMs = t.next_run ? Date.parse(t.next_run) : NaN;
      f.at.value = Number.isFinite(nextMs) ? localStamp(new Date(nextMs)) : `${parts[1]}T${parts[2] || "09:00"}`;
    } else if (parts[0] === "in") {
      f.dataset.mode = "once";
      const nextMs = t.next_run ? Date.parse(t.next_run) : NaN;
      if (Number.isFinite(nextMs) && nextMs > Date.now()) {
        f.at.value = localStamp(new Date(nextMs));
      }
    }
    f.text.value = t.text || "";
    f.dataset.editText = f.text.value;
    if (f.title_text) f.title_text.value = t.title || "";
    f.dataset.editTitle = t.title || "";
    setTimerSelect(f.target, t.target || "", t.target || "");
    f.dataset.editTarget = f.target?.value || "";
    f.dataset.matchTarget = t.target || "";
    if (f.channel) {
      const ch = t.thread?.startsWith("ext:") ? t.thread : "";
      if (ch) f.channel.closest("label").hidden = false;
      setTimerSelect(f.channel, ch, ch ? (0, shared.convName)(ch) : "");
      f.dataset.editChannel = f.channel.value || "";
    } else {
      f.dataset.editChannel = "";
    }
    f.dataset.editSchedule = timerScheduleState(f);
    const head = f.closest(".card")?.querySelector(".card-h");
    if (head) head.innerHTML = (0, shared.cardTitle)("alarm-clock", globalThis.CollieI18n?.t("tm.editTitle") ?? "编辑定时");
    const cancel = f.querySelector("[data-cancel-edit]");
    if (cancel) cancel.hidden = false;
    const submit = f.querySelector('button[type="submit"]');
    if (submit) submit.textContent = globalThis.CollieI18n?.t("set.save") ?? "保存";
    (0, shared.$$)("#auto-body li.row[data-timer-id]").forEach((el) => el.classList.toggle("is-editing", el.dataset.timerId === t.id));
    syncTimerForm(f);
    f.closest(".card")?.scrollIntoView({ behavior: "smooth", block: "start" });
  }

  function updateTimerChannels() {
    const select = (0, shared.$)("#timer-form select[name=channel]");
    if (!select) return;
    const form = select.closest?.("#timer-form") || (0, shared.$)("#timer-form");
    const channels = collieExt.timerChannels(shared.autoData.inbox);
    const html = `<option value="" data-sub="${(0, shared.esc)(globalThis.CollieI18n?.t("tm.collieChatSub") ?? "Collie 的对话")}">Collie</option>` + channels;
    const selected = select.value;
    const keepSelected = !!(selected && (form?.dataset.editId || timerEditing));
    if (select._html !== html) {
      select.innerHTML = select._html = html;
      if ([...select.options].some((o) => o.value === selected)) {
        select.value = selected;
      } else if (keepSelected) {
        setTimerSelect(select, selected, (0, shared.convName)(selected));
      } else {
        select.value = "";
      }
      if (shared.pickOpen === select) {
        if (channels || select.value) (0, shared.openPick)(select);
        else (0, shared.closePick)();
      }
    }
    const label = select.closest("label");
    if (label) label.hidden = !channels && !select.value;
    (0, shared.syncPick)(select);
    for (const row of (0, shared.$$)("[data-timer-thread]", (0, shared.$)("#auto-body"))) row.textContent = globalThis.CollieI18n?.t("tm.sendTo", { name: (0, shared.convName)(row.dataset.timerThread) }) ?? ("发到 " + (0, shared.convName)(row.dataset.timerThread));
  }

  function timersHTML(ts = []) {
    timerList = ts;
    timerEditing = "";
    const soon = defaultSoon();
    setTimeout(() => { const f = (0, shared.$)("#timer-form"); if (f) syncTimerForm(f); });
    const idN = (id) => +(/\d+$/.exec(id || "")?.[0] || 0);
    const ms = (s) => { const n = s ? Date.parse(s) : NaN; return n > 0 ? n : NaN; };
    const endMs = (t) => { const l = ms(t.last_run); return isNaN(l) ? ms(t.next_run) : l; };
    const active = ts.filter((t) => t.enabled).sort((a, b) => {
      const ta = ms(a.next_run), tb = ms(b.next_run);
      if (isNaN(ta) !== isNaN(tb)) return isNaN(ta) ? 1 : -1;
      return (ta - tb) || (idN(a.id) - idN(b.id));
    });
    const ended = ts.filter((t) => !t.enabled).sort((a, b) => {
      const ta = endMs(a), tb = endMs(b);
      if (isNaN(ta) !== isNaN(tb)) return isNaN(ta) ? 1 : -1;
      return (tb - ta) || (idN(b.id) - idN(a.id));
    });
    const timerRow = (t) => `<li class="row" data-timer-id="${(0, shared.esc)(t.id)}">
        <span class="badge ${t.enabled ? "queued" : "ignored"}">${t.enabled ? (globalThis.CollieI18n?.t("tm.enabled") ?? "启用") : (globalThis.CollieI18n?.t("tm.ended") ?? "已结束")}</span>
        <div>${t.title ? `<div class="tm-title">${(0, shared.esc)(t.title)}</div>` : ""}<div class="meta"><b title="${(0, shared.esc)(t.spec)}">${(0, shared.esc)(describeSpec(t.spec))}</b><span>→ ${(0, shared.esc)(t.target || "Collie")}</span>${t.thread?.startsWith("ext:") ? `<span data-timer-thread="${(0, shared.esc)(t.thread)}">${(0, shared.esc)(globalThis.CollieI18n?.t("tm.sendTo", { name: (0, shared.convName)(t.thread) }) ?? ("发到 " + (0, shared.convName)(t.thread)))}</span>` : ""}${t.enabled ? `<span>${globalThis.CollieI18n?.t("tm.nextRun", { time: (0, shared.sepTime)(t.next_run) }) ?? `下次 ${(0, shared.sepTime)(t.next_run)}`}</span>` : t.last_run ? `<span>${globalThis.CollieI18n?.t("tm.lastRun", { time: (0, shared.sepTime)(t.last_run) }) ?? `上次 ${(0, shared.sepTime)(t.last_run)}`}</span>` : ""}${t.owner ? `<span>${t.owner === "you" ? (globalThis.CollieI18n?.t("tm.ownerYou") ?? "你设的") : (globalThis.CollieI18n?.t("tm.ownerOther", { who: (0, shared.esc)(t.owner) }) ?? ((0, shared.esc)(t.owner) + " 设的"))}</span>` : ""}</div>
        <div class="text">${(0, shared.esc)(t.text)}</div></div>
        <div class="tm-row-acts">${t.enabled ? `<button type="button" class="btn small" data-edit-timer="${(0, shared.esc)(t.id)}">${globalThis.CollieI18n?.t("mem.edit") ?? "编辑"}</button>` : ""}<button type="button" class="btn small danger" data-del-timer="${(0, shared.esc)(t.id)}">${globalThis.CollieI18n?.t("mem.del") ?? "删除"}</button></div></li>`;
    return `<p class="panel-intro">${globalThis.CollieI18n?.t("tm.intro") ?? "到点会给 Collie（或某个 agent）发一条消息：每天的例行检查、过一会儿的跟进提醒。Collie 自己也会设定时来跟进。"}</p>
      <div class="card"><div class="card-h">${(0, shared.cardTitle)("alarm-clock", globalThis.CollieI18n?.t("tm.newTitle") ?? "新建定时")}</div>
        <form class="form tm-form" id="timer-form" data-mode="weekdays">
          <div class="tm-field">
            <span class="tm-lab">${globalThis.CollieI18n?.t("tm.when") ?? "什么时候"}</span>
            <div class="tm-when">
              <div class="seg tm-mode">${[["daily", "每天"], ["weekdays", "工作日"], ["weekly", "每周"], ["every", "每隔"], ["once", "一次"], ["custom", "自定义"]].map(([m, l]) => `<button type="button" data-mode="${m}">${globalThis.CollieI18n?.t("tm.mode." + m) ?? l}</button>`).join("")}</div>
              <div class="tm-days" data-days="weekly" data-show="weekly">${WEEK.map(([d, l], i) => `<button type="button" data-day="${d}" class="${i === 0 ? "on" : ""}">${dayLabel(d, l)}</button>`).join("")}</div>
              <div class="tm-days-wrap" data-show="custom">
                <div class="tm-days" data-days="custom">${WEEK.map(([d, l], i) => `<button type="button" data-day="${d}" class="${i === 0 ? "on" : ""}">${dayLabel(d, l)}</button>`).join("")}</div>
                <button type="button" class="chip-btn" data-all-days aria-pressed="false">${globalThis.CollieI18n?.t("tm.allDays") ?? "每天"}</button>
              </div>
              <input type="time" name="clock" value="09:00" data-show="daily weekdays weekly">
              <div class="tm-clocks" data-show="custom">
                ${clockItemHTML("09:00", 0, false)}
                <button type="button" class="btn small tm-add-clock" data-add-clock>${(0, shared.ico)("plus")}${globalThis.CollieI18n?.t("tm.addClock") ?? "添加时间"}</button>
              </div>
              <span class="tm-every" data-show="every"><input type="number" name="every_n" min="1" value="2"><select name="every_u" data-pick="compact" data-title="${(0, shared.esc)(globalThis.CollieI18n?.t("tm.unitTitle") ?? "单位")}"><option value="m">${globalThis.CollieI18n?.t("tm.unitMin") ?? "分钟"}</option><option value="h" selected>${globalThis.CollieI18n?.t("tm.unitHour") ?? "小时"}</option><option value="d">${globalThis.CollieI18n?.t("tm.unitDay") ?? "天"}</option></select></span>
              <span class="tm-once" data-show="once"><input type="datetime-local" name="at" value="${localStamp(soon)}"><span class="tm-chips">${[[globalThis.CollieI18n?.t("tm.chip30m") ?? "30 分钟后", 30], [globalThis.CollieI18n?.t("tm.chip1h") ?? "1 小时后", 60], [globalThis.CollieI18n?.t("tm.chip9am") ?? "明早 9 点", "am"]].map(([l, v]) => `<button type="button" class="chip-btn" data-at="${v}">${l}</button>`).join("")}</span></span>
            </div>
          </div>
          <label class="tm-text tm-title-field"><span class="tm-lab">${globalThis.CollieI18n?.t("tm.titleLabel") ?? "标题"}</span><input name="title_text" maxlength="40" autocomplete="off" placeholder="${(0, shared.esc)(globalThis.CollieI18n?.t("tm.titlePh") ?? "不填就按内容自动生成")}"></label>
          <label class="tm-text"><span class="tm-lab">${globalThis.CollieI18n?.t("tm.sayLabel") ?? "说什么"}</span><textarea name="text" rows="2" placeholder="${(0, shared.esc)(globalThis.CollieI18n?.t("tm.sayPh") ?? "例如：检查各个任务的进展，有卡住的告诉我")}" required></textarea></label>
          <div class="tm-foot">
            <label class="tm-target"${collieExt.timerChannels(shared.autoData.inbox) ? "" : " hidden"}><span class="tm-lab">${globalThis.CollieI18n?.t("tm.channelLabel") ?? "发到"}</span><select name="channel" data-pick="compact" data-title="${(0, shared.esc)(globalThis.CollieI18n?.t("tm.channelTitle") ?? "结果发到哪里")}"><option value="" data-sub="${(0, shared.esc)(globalThis.CollieI18n?.t("tm.collieChatSub") ?? "Collie 的对话")}">Collie</option>${collieExt.timerChannels(shared.autoData.inbox)}</select></label>
            <label class="tm-target"><span class="tm-lab">${globalThis.CollieI18n?.t("tm.targetLabel") ?? "交给"}</span><select name="target" data-pick="compact" data-title="${(0, shared.esc)(globalThis.CollieI18n?.t("tm.targetTitle") ?? "到点交给谁")}"><option value="" data-sub="${(0, shared.esc)(globalThis.CollieI18n?.t("tm.targetCollieSub") ?? "由它决定怎么处理")}">Collie</option>${shared.sup.workers.filter((w) => !w.ended).map((w) => `<option value="${(0, shared.esc)(w.name)}" data-sub="${(0, shared.esc)(shared.KIND_LABEL[w.kind] || w.kind)}">${(0, shared.esc)(w.name)}</option>`).join("")}</select></label>
            <span class="tm-sum muted"></span>
            <span class="tm-submit-group">
              <button type="button" class="btn small" data-cancel-edit hidden>${globalThis.CollieI18n?.t("common.cancel") ?? "取消"}</button>
              <button type="submit" class="btn primary small">${globalThis.CollieI18n?.t("dev.add") ?? "添加"}</button>
            </span>
          </div>
        </form></div>
      <div class="card"><ul class="rows">${active.length ? active.map(timerRow).join("") : `<li class="empty-row with-ico">${(0, shared.ico)("alarm-clock")}<div>${ended.length ? (globalThis.CollieI18n?.t("tm.noActive") ?? "没有启用中的定时") : (globalThis.CollieI18n?.t("tm.noTimers") ?? "还没有定时")}</div></li>`}</ul></div>
      ${ended.length ? `<details class="mem-done" data-ended-timers><summary class="mem-h">${globalThis.CollieI18n?.t("tm.ended") ?? "已结束"}<span class="muted">${globalThis.CollieI18n?.t("tm.endedCount", { n: ended.length }) ?? `${ended.length} 个`}</span></summary>
        <div class="card"><ul class="rows">${ended.map(timerRow).join("")}</ul></div></details>` : ""}`;
  }
  // Timer form: mode, days, multi-clocks and quick times are buttons; everything re-describes the spec.
  (0, shared.$)("#auto-body").addEventListener("click", (e) => {
    const f = e.target.closest("#timer-form");
    if (!f) return;
    const b = e.target.closest("button[type=button]");
    if (!b) return;
    if (b.hasAttribute("data-cancel-edit")) {
      resetTimerForm(f);
      return;
    }
    if (b.dataset.mode) f.dataset.mode = b.dataset.mode;
    if (b.dataset.day) b.classList.toggle("on");
    if (b.hasAttribute("data-all-days")) setDayButtons(f, "custom", ALL_DAYS);
    if (b.hasAttribute("data-add-clock")) {
      const inputs = [...f.querySelectorAll("[data-custom-clock]")];
      const last = inputs[inputs.length - 1]?.value || "09:00";
      const [h, m] = last.split(":").map(Number);
      const nextVal = `${pad2(((Number.isFinite(h) ? h : 9) + 3) % 24)}:${pad2(Number.isFinite(m) ? m : 0)}`;
      b.insertAdjacentHTML("beforebegin", clockItemHTML(nextVal, inputs.length, true));
    }
    if (b.hasAttribute("data-rm-clock")) {
      const items = f.querySelectorAll(".tm-clock-item");
      if (items.length > 1) b.closest(".tm-clock-item")?.remove();
    }
    if (b.dataset.at) {
      let d = new Date();
      if (b.dataset.at === "am") { d.setDate(d.getDate() + 1); d.setHours(9, 0, 0, 0); }
      else d = new Date(d.getTime() + +b.dataset.at * 60000);
      f.at.value = localStamp(d);
    }
    syncTimerForm(f);
  });
  (0, shared.$)("#auto-body").addEventListener("input", (e) => {
    const f = e.target.closest("#timer-form");
    if (!f) return;
    syncTimerForm(f);
  });
  (0, shared.$)("#auto-body").addEventListener("change", (e) => {
    const f = e.target.closest("#timer-form");
    if (!f) return;
    syncTimerForm(f);
  });

});
