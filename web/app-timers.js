duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get describeSpec() { return describeSpec; },
    get timerSpec() { return timerSpec; },
    get timerTimezoneFields() { return timerTimezoneFields; },
    get timerUpdatePayload() { return timerUpdatePayload; },
    get resetTimerForm() { return resetTimerForm; },
    get timerEditing() { return timerEditing; }, set timerEditing(value) { timerEditing = value; },
    get editTimer() { return editTimer; },
    get newTimer() { return newTimer; },
    get renderCustomClocks() { return renderCustomClocks; },
    get setDayButtons() { return setDayButtons; },
    get setTimerSelect() { return setTimerSelect; },
    get syncTimerForm() { return syncTimerForm; },
    get updateTimerChannels() { return updateTimerChannels; },
    get timersHTML() { return timersHTML; },
    get timerFilter() { return timerFilter; }, set timerFilter(value) { timerFilter = value; },
    get setTimerFilter() { return setTimerFilter; },
    get patchTimersList() { return patchTimersList; },
    get applyUpdatedTimer() { return applyUpdatedTimer; },
    get timerById() { return timerById; },
    get resolveTimerConflict() { return resolveTimerConflict; },
    get openTimerHistory() { return openTimerHistory; },
    get closeTimerHistory() { return closeTimerHistory; },
    get toggleTimerHistory() { return toggleTimerHistory; },
  };

  // ───────────────────────────── timers: picked, not typed
  const isDuomuActor = (s) => globalThis.duomuActor ? globalThis.duomuActor.isDuomu(s) : /^(?:collie|router|duomu)$/i.test(String(s || "").trim());
  const displayActor = (s, fb = "") => {
    if (globalThis.duomuActor) return globalThis.duomuActor.display(s, fb);
    const v = String(s || "").trim();
    return !v ? fb : isDuomuActor(v) ? "Duomu" : v;
  };
  const WEEK = [["mon", "一"], ["tue", "二"], ["wed", "三"], ["thu", "四"], ["fri", "五"], ["sat", "六"], ["sun", "日"]];
  const dayLabel = (d, zh) => globalThis.DuomuI18n?.t("tm.day." + d) ?? zh;
  const ALL_DAYS = WEEK.map(([c]) => c);
  const WEEKDAYS_LIST = ["mon", "tue", "wed", "thu", "fri"];
  const sameDays = (a, b) => a.length === b.length && a.every((x, i) => x === b[i]);
  let timerEditing = "";
  let timerList = [];
  let timerFilter = "all";
  const VALID_TIMER_FILTERS = new Set(["all", "active", "paused", "closed"]);
  const timerById = (id) => timerList.find((t) => t.id === id) || null;
  const timerStatus = (t) => (!t?.enabled ? "closed" : t.paused ? "paused" : "active");
  // describeSpec turns "weekly mon,thu 09:00,18:00" into "每周一、四 09:00、18:00".
  function describeSpec(spec) {
    const f = String(spec || "").trim().split(/\s+/);
    const sep = globalThis.DuomuI18n?.isEn?.() ? ", " : "、";
    const fmtClocks = (s) => String(s || "").split(",").filter(Boolean).join(sep);
    const unitLabel = (u) => globalThis.DuomuI18n?.t("tm.unit." + u) ?? ({ d: "天", h: "小时", m: "分钟", s: "秒" }[u] || "秒");
    const dur = (d) => {
      const m = /^(\d+(?:\.\d+)?)([mhs])$/.exec(d || "");
      if (!m) return d;
      const n = +m[1];
      if (m[2] === "h" && n >= 24 && n % 24 === 0) return `${n / 24} ${unitLabel("d")}`;
      if (m[2] === "m" && n >= 60 && n % 60 === 0) return `${n / 60} ${unitLabel("h")}`;
      return `${n} ${unitLabel(m[2])}`;
    };
    switch (f[0]) {
      case "daily": return globalThis.DuomuI18n?.t("tm.descDaily", { clocks: fmtClocks(f[1]) }) ?? `每天 ${fmtClocks(f[1])}`;
      case "weekdays": return globalThis.DuomuI18n?.t("tm.descWeekdays", { clocks: fmtClocks(f[1]) }) ?? `工作日 ${fmtClocks(f[1])}`;
      case "weekly": {
        const days = (f[1] || "").split(",").map((d) => {
          const w = WEEK.find((x) => x[0] === d);
          return w ? dayLabel(w[0], w[1]) : d;
        }).join(sep);
        return globalThis.DuomuI18n?.t("tm.descWeekly", { days, clocks: fmtClocks(f[2]) }) ?? `每周${days} ${fmtClocks(f[2])}`;
      }
      case "every": return globalThis.DuomuI18n?.t("tm.descEvery", { dur: dur(f[1]) }) ?? `每隔 ${dur(f[1])}`;
      case "in": return globalThis.DuomuI18n?.t("tm.descIn", { dur: dur(f[1]) }) ?? `${dur(f[1])}后（一次）`;
      case "at": return globalThis.DuomuI18n?.t("tm.descAt", { date: f[1], time: f[2] || "" }) ?? `${f[1]} ${f[2] || ""}（一次）`;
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
  const clockItemHTML = (val, idx, removable) => `<span class="tm-clock-item input-group"><input type="time" data-custom-clock value="${(0, shared.esc)(val)}" aria-label="${globalThis.DuomuI18n?.t("tm.clockAria", { n: idx + 1 }) ?? `触发时间 ${idx + 1}`}"><button type="button" class="tm-clock-rm touch-hit" data-rm-clock aria-label="${globalThis.DuomuI18n?.t("tm.rmClockAria") ?? "移除时间"}"${removable ? "" : " hidden"}>${(0, shared.ico)("x")}</button></span>`;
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
    if (["daily", "weekdays", "weekly"].includes(mode) && !/^\d\d:\d\d$/.test(clock)) return { err: globalThis.DuomuI18n?.t("tm.errTime") ?? "选一个时间" };
    if (mode === "daily") return { spec: `daily ${clock}` };
    if (mode === "weekdays") return { spec: `weekdays ${clock}` };
    if (mode === "weekly") {
      const days = [...f.querySelectorAll('.tm-days[data-days="weekly"] button.on')].map((b) => b.dataset.day);
      return days.length ? { spec: `weekly ${days.join(",")} ${clock}` } : { err: globalThis.DuomuI18n?.t("tm.errDay") ?? "选至少一天" };
    }
    if (mode === "custom") {
      const days = [...f.querySelectorAll('.tm-days[data-days="custom"] button.on')].map((b) => b.dataset.day);
      if (!days.length) return { err: globalThis.DuomuI18n?.t("tm.errDay") ?? "选至少一天" };
      const valid = [...new Set([...f.querySelectorAll("[data-custom-clock]")].map((el) => el.value).filter((v) => /^\d\d:\d\d$/.test(v)))].sort();
      if (!valid.length) return { err: globalThis.DuomuI18n?.t("tm.errOneTime") ?? "选至少一个时间" };
      if (sameDays(days, ALL_DAYS)) return { spec: `daily ${valid.join(",")}` };
      if (sameDays(days, WEEKDAYS_LIST)) return { spec: `weekdays ${valid.join(",")}` };
      return { spec: `weekly ${days.join(",")} ${valid.join(",")}` };
    }
    if (mode === "every") {
      const n = Math.floor(+f.every_n.value);
      if (!(n >= 1)) return { err: globalThis.DuomuI18n?.t("tm.errInterval") ?? "间隔至少 1" };
      const u = f.every_u.value;
      return { spec: u === "d" ? `every ${n * 24}h` : `every ${n}${u}` };
    }
    const at = f.at.value;
    if (!at) return { err: globalThis.DuomuI18n?.t("tm.errDateTime") ?? "选一个日期和时间" };
    const d = new Date(at);
    if (!Number.isFinite(d.getTime())) return { err: globalThis.DuomuI18n?.t("tm.errDateTime") ?? "选一个日期和时间" };
    if (localStamp(d) !== at.slice(0, 16)) return { err: globalThis.DuomuI18n?.t("tm.errInvalidLocal") ?? "这个时间因夏令时调整不存在，请换一个时间" };
    if (d <= new Date()) return { err: globalThis.DuomuI18n?.t("tm.errPast") ?? "这个时间已经过去了" };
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
      if (inp) inp.setAttribute("aria-label", globalThis.DuomuI18n?.t("tm.clockAria", { n: idx + 1 }) ?? `触发时间 ${idx + 1}`);
      const rm = item.querySelector("[data-rm-clock]");
      if (rm) rm.hidden = items.length <= 1;
    });
    const r = timerSpec(f), target = f.target.selectedOptions[0]?.textContent || "Duomu";
    const sum = f.querySelector(".tm-sum");
    sum.textContent = r.err ? r.err : (globalThis.DuomuI18n?.t("tm.summaryTo", { spec: describeSpec(r.spec), target: target.replace(/（.*）/, "") }) ?? `${describeSpec(r.spec)} · 交给 ${target.replace(/（.*）/, "")}`);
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
    target: (t) => displayActor(t.target, "Duomu"),
    thread: (t) => (t.thread?.startsWith("ext:") ? (0, shared.convName)(t.thread) : "Duomu"),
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
      f.channel.closest("label").hidden = !duomuExt.timerChannels(shared.autoData.inbox);
    }
    const head = f.closest(".card")?.querySelector(".card-h");
    if (head) head.innerHTML = (0, shared.cardTitle)("alarm-clock", globalThis.DuomuI18n?.t("tm.newTitle") ?? "新建定时");
    const cancel = f.querySelector("[data-cancel-edit]");
    if (cancel) cancel.hidden = true;
    const submit = f.querySelector('button[type="submit"]');
    if (submit) submit.textContent = globalThis.DuomuI18n?.t("dev.add") ?? "添加";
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
    const editTargetVal = isDuomuActor(t.target) ? "" : (t.target || "");
    setTimerSelect(f.target, editTargetVal, editTargetVal);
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
    if (head) {
      const pausedHint = t.enabled && t.paused
        ? `<span class="tm-edit-hint">${(0, shared.esc)(globalThis.DuomuI18n?.t("tm.editPausedHint") ?? "保持已暂停状态")}</span>`
        : "";
      head.innerHTML = (0, shared.cardTitle)("alarm-clock", globalThis.DuomuI18n?.t("tm.editTitle") ?? "编辑定时") + pausedHint;
    }
    const cancel = f.querySelector("[data-cancel-edit]");
    if (cancel) cancel.hidden = false;
    const submit = f.querySelector('button[type="submit"]');
    if (submit) submit.textContent = globalThis.DuomuI18n?.t("set.save") ?? "保存";
    (0, shared.$$)("#auto-body li.row[data-timer-id]").forEach((el) => el.classList.toggle("is-editing", el.dataset.timerId === t.id));
    syncTimerForm(f);
    revealTimerForm(f);
  }
  // Rows off screen have only a guessed height, which would leave the scroll
  // short of the form; they keep their real ones until it ends.
  const REVEAL_MAX_MS = 2000; // for browsers without scrollend, or no way to go
  let endReveal = null;
  function revealTimerForm(f) {
    endReveal?.();
    const body = (0, shared.$)("#auto-body"), region = (0, shared.$)("#tm-list-region");
    const done = () => {
      clearTimeout(limit);
      body.removeEventListener("scrollend", done);
      region?.classList.remove("is-measured");
      endReveal = null;
    };
    const limit = setTimeout(done, REVEAL_MAX_MS);
    body.addEventListener("scrollend", done);
    endReveal = done;
    region?.classList.add("is-measured");
    f.closest(".card")?.scrollIntoView({ behavior: "smooth", block: "start" });
  }
  // A half-typed new timer stays as it is; an open edit gives way to a new
  // one, after asking when it has changes a save would send.
  async function newTimer() {
    let f = (0, shared.$)("#timer-form");
    if (!f) return;
    if (timerEditing && Object.keys(timerUpdatePayload(f, {})).length) {
      const discard = await (0, shared.ask)({
        title: (0, shared.tx)("mt.discardTitle", "放弃未保存修改？"), ok: (0, shared.tx)("mt.discardOk", "放弃修改"), warn: true,
      });
      if (!discard) return;
      f = (0, shared.$)("#timer-form"); // the page may have been drawn again meanwhile
      if (!f) return;
    }
    if (timerEditing) resetTimerForm(f);
    // Phones raise the keyboard only for a focus made during the tap itself.
    f.title_text.focus({ preventScroll: true });
    revealTimerForm(f);
  }

  function updateTimerChannels() {
    const select = (0, shared.$)("#timer-form select[name=channel]");
    if (!select) return;
    const form = select.closest?.("#timer-form") || (0, shared.$)("#timer-form");
    const channels = duomuExt.timerChannels(shared.autoData.inbox);
    const html = `<option value="" data-sub="${(0, shared.esc)(globalThis.DuomuI18n?.t("tm.duomuChatSub") ?? "Duomu 的对话")}">Duomu</option>` + channels;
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
    for (const row of (0, shared.$$)("[data-timer-thread]", (0, shared.$)("#auto-body"))) row.textContent = globalThis.DuomuI18n?.t("tm.sendTo", { name: (0, shared.convName)(row.dataset.timerThread) }) ?? ("发到 " + (0, shared.convName)(row.dataset.timerThread));
  }

  function timerListRegionHTML(ts = []) {
    const idN = (id) => +(/\d+$/.exec(id || "")?.[0] || 0);
    const ms = (s) => { const n = s ? Date.parse(s) : NaN; return n > 0 ? n : NaN; };
    const endMs = (t) => { const l = ms(t.last_run); return isNaN(l) ? ms(t.next_run) : l; };
    const active = ts.filter((t) => t.enabled && !t.paused).sort((a, b) => {
      const ta = ms(a.next_run), tb = ms(b.next_run);
      if (isNaN(ta) !== isNaN(tb)) return isNaN(ta) ? 1 : -1;
      return (ta - tb) || (idN(a.id) - idN(b.id));
    });
    const paused = ts.filter((t) => t.enabled && t.paused).sort((a, b) => {
      const ta = ms(a.paused_at), tb = ms(b.paused_at);
      if (isNaN(ta) !== isNaN(tb)) return isNaN(ta) ? 1 : -1;
      return (tb - ta) || (idN(b.id) - idN(a.id));
    });
    const closed = ts.filter((t) => !t.enabled).sort((a, b) => {
      const ta = endMs(a), tb = endMs(b);
      if (isNaN(ta) !== isNaN(tb)) return isNaN(ta) ? 1 : -1;
      return (tb - ta) || (idN(b.id) - idN(a.id));
    });
    const counts = { total: ts.length, active: active.length, paused: paused.length, closed: closed.length };
    const filter = VALID_TIMER_FILTERS.has(timerFilter) ? timerFilter : "all";
    const mainList = filter === "active" ? active : filter === "paused" ? paused : filter === "closed" ? closed : [...active, ...paused];

    const segs = [
      ["all", globalThis.DuomuI18n?.t("tm.filterAll") ?? "全部", counts.total],
      ["active", globalThis.DuomuI18n?.t("tm.filterActive") ?? "开启", counts.active],
      ["paused", globalThis.DuomuI18n?.t("tm.filterPaused") ?? "暂停", counts.paused],
      ["closed", globalThis.DuomuI18n?.t("tm.filterClosed") ?? "已关", counts.closed],
    ];

    const labels = {
      history: (0, shared.esc)(globalThis.DuomuI18n?.t("tm.historyBtn") ?? "历史"),
      edit: (0, shared.esc)(globalThis.DuomuI18n?.t("mem.edit") ?? "编辑"),
      del: (0, shared.esc)(globalThis.DuomuI18n?.t("mem.del") ?? "删除"),
    };
    const timerRow = (t) => {
      const st = timerStatus(t);
      const isSelected = historyState.openTimerId === t.id;
      const isEditing = timerEditing === t.id;
      const displayTitle = t.title || t.text || t.id;
      const targetLabel = displayActor(t.target, "Duomu");
      const ownerWho = displayActor(t.owner);
      const ownerLabel = !ownerWho ? ""
        : ownerWho === "you" ? (globalThis.DuomuI18n?.t("tm.ownerYou") ?? "你设的")
        : (globalThis.DuomuI18n?.t("tm.ownerOther", { who: ownerWho }) ?? `${ownerWho} 设的`);
      const metaParts = [`<span>→ ${(0, shared.esc)(targetLabel)}</span>`];
      if (t.thread?.startsWith("ext:")) {
        metaParts.push(`<span data-timer-thread="${(0, shared.esc)(t.thread)}">${(0, shared.esc)(globalThis.DuomuI18n?.t("tm.sendTo", { name: (0, shared.convName)(t.thread) }) ?? ("发到 " + (0, shared.convName)(t.thread)))}</span>`);
      }
      if (st === "active" && t.next_run) {
        metaParts.push(`<span class="tnum">${(0, shared.esc)(globalThis.DuomuI18n?.t("tm.nextRun", { time: (0, shared.sepTime)(t.next_run) }) ?? `下次 ${(0, shared.sepTime)(t.next_run)}`)}</span>`);
      } else if (st === "paused") {
        metaParts.push(`<span class="tm-paused-note">${(0, shared.esc)(globalThis.DuomuI18n?.t("tm.pausedNote") ?? "恢复后不补跑")}</span>`);
        if (t.last_run) metaParts.push(`<span class="tnum">${(0, shared.esc)(globalThis.DuomuI18n?.t("tm.lastRun", { time: (0, shared.sepTime)(t.last_run) }) ?? `上次 ${(0, shared.sepTime)(t.last_run)}`)}</span>`);
      } else if (t.last_run) {
        metaParts.push(`<span class="tnum">${(0, shared.esc)(globalThis.DuomuI18n?.t("tm.lastRun", { time: (0, shared.sepTime)(t.last_run) }) ?? `上次 ${(0, shared.sepTime)(t.last_run)}`)}</span>`);
      }
      if (ownerLabel) metaParts.push(`<span>${(0, shared.esc)(ownerLabel)}</span>`);
      const rightControl = st === "closed"
        ? `<span class="tm-closed-label">${(0, shared.esc)(globalThis.DuomuI18n?.t("tm.statusClosed") ?? "已关闭")}</span>`
        : `<div class="tm-switch-wrap">${st === "paused" ? `<span class="tm-switch-state">${(0, shared.esc)(globalThis.DuomuI18n?.t("tm.statusPaused") ?? "已暂停")}</span>` : ""}<button type="button" class="switch tm-switch" role="switch" aria-checked="${st === "active" ? "true" : "false"}" aria-label="${(0, shared.esc)(st === "active" ? (globalThis.DuomuI18n?.t("tm.pauseAria", { title: displayTitle }) ?? `暂停 ${displayTitle}`) : (globalThis.DuomuI18n?.t("tm.resumeAria", { title: displayTitle }) ?? `恢复 ${displayTitle}`))}" title="${(0, shared.esc)(st === "active" ? (globalThis.DuomuI18n?.t("tm.pauseTitle") ?? "点击暂停") : (globalThis.DuomuI18n?.t("tm.resumeTitle") ?? "点击恢复（不补跑）"))}" data-toggle-timer-pause="${(0, shared.esc)(t.id)}"></button></div>`;
      return `<li class="row tm-card is-${st}${isSelected ? " is-selected" : ""}${isEditing ? " is-editing" : ""}" data-timer-id="${(0, shared.esc)(t.id)}">
        <div class="tm-card-top">
          <div class="tm-title-group">
            <span class="tm-dot is-${st}" aria-hidden="true"></span>
            <span class="tm-card-title">${(0, shared.esc)(displayTitle)}</span>
            <span class="tm-sched-chip" title="${(0, shared.esc)(t.spec)}">${(0, shared.esc)(describeSpec(t.spec))}</span>
          </div>
          ${rightControl}
        </div>
        ${t.text ? `<div class="tm-card-body">${(0, shared.esc)(t.text)}</div>` : ""}
        <div class="tm-card-foot">
          <div class="tm-card-meta">${metaParts.join("")}</div>
          <div class="tm-row-acts">
            <button type="button" class="btn ghost small${isSelected ? " is-active" : ""}" data-open-history="${(0, shared.esc)(t.id)}" aria-expanded="${isSelected ? "true" : "false"}" aria-label="${labels.history}" data-tip="${labels.history}" data-tip-icon-only>${(0, shared.ico)("history")}<span class="tm-act-t">${labels.history}</span></button>
            ${st !== "closed" ? `<button type="button" class="btn ghost small" data-edit-timer="${(0, shared.esc)(t.id)}" aria-label="${labels.edit}" data-tip="${labels.edit}" data-tip-icon-only>${(0, shared.ico)("pencil")}<span class="tm-act-t">${labels.edit}</span></button>` : ""}
            <button type="button" class="btn ghost small danger" data-del-timer="${(0, shared.esc)(t.id)}" aria-label="${labels.del}" data-tip="${labels.del}" data-tip-icon-only>${(0, shared.ico)("trash-2")}<span class="tm-act-t">${labels.del}</span></button>
          </div>
        </div>
      </li>`;
    };

    const emptyText = !ts.length
      ? (globalThis.DuomuI18n?.t("tm.noTimers") ?? "还没有定时")
      : filter === "all"
        ? (globalThis.DuomuI18n?.t("tm.noActive") ?? "没有启用中的定时")
        : (globalThis.DuomuI18n?.t("tm.noMatch") ?? "当前筛选下没有定时任务");

    return `<div class="tm-filter-bar">
        <div class="seg tm-filter-seg" role="tablist" aria-label="${(0, shared.esc)(globalThis.DuomuI18n?.t("tm.filterAria") ?? "按状态筛选定时")}">
          ${segs.map(([k, label, n]) => `<button type="button" role="tab" class="${filter === k ? "on" : ""}" data-timer-filter="${k}" aria-selected="${filter === k ? "true" : "false"}" tabindex="${filter === k ? "0" : "-1"}">${(0, shared.esc)(label)}<span class="tm-seg-n">${n}</span></button>`).join("")}
        </div>
        ${ts.length ? `<button type="button" class="btn small" data-new-timer>${(0, shared.ico)("plus")}${(0, shared.esc)(globalThis.DuomuI18n?.t("tm.newTitle") ?? "新建定时")}</button>` : ""}
      </div>
      <div class="card"><ul class="rows">${mainList.length ? mainList.map(timerRow).join("") : `<li class="empty-row with-ico">${(0, shared.ico)("alarm-clock")}<div>${(0, shared.esc)(emptyText)}</div></li>`}</ul></div>
      ${filter === "all" && closed.length ? `<details class="mem-done" data-ended-timers><summary class="mem-h touch-hit">${(0, shared.esc)(globalThis.DuomuI18n?.t("tm.closedFold") ?? "已关闭")}<span class="muted tnum">${closed.length}</span></summary>
        <div class="card"><ul class="rows">${closed.map(timerRow).join("")}</ul></div></details>` : ""}`;
  }

  function renderTimerListRegion({ focusTab = false } = {}) {
    const region = (0, shared.$)("#tm-list-region");
    if (!region) return false;
    const endedOpen = !!region.querySelector("details[data-ended-timers][open]");
    const activeEl = typeof document !== "undefined" ? document.activeElement : null;
    let restoreSelector = "";
    if (focusTab) {
      restoreSelector = `[data-timer-filter="${timerFilter}"]`;
    } else if (activeEl && region.contains?.(activeEl)) {
      const escAttr = (v) => (typeof CSS !== "undefined" && CSS.escape ? CSS.escape(v) : String(v).replace(/["\\]/g, "\\$&"));
      if (activeEl.dataset?.timerFilter) restoreSelector = `[data-timer-filter="${timerFilter}"]`;
      else if (activeEl.dataset?.toggleTimerPause) restoreSelector = `[data-toggle-timer-pause="${escAttr(activeEl.dataset.toggleTimerPause)}"]`;
      else if (activeEl.dataset?.openHistory) restoreSelector = `[data-open-history="${escAttr(activeEl.dataset.openHistory)}"]`;
      else if (activeEl.dataset?.editTimer) restoreSelector = `[data-edit-timer="${escAttr(activeEl.dataset.editTimer)}"]`;
      else if (activeEl.dataset?.newTimer !== undefined) restoreSelector = "[data-new-timer]";
      else if (activeEl.dataset?.delTimer) restoreSelector = `[data-del-timer="${escAttr(activeEl.dataset.delTimer)}"]`;
    }
    region.innerHTML = timerListRegionHTML(timerList);
    if (endedOpen) {
      const d = region.querySelector("details[data-ended-timers]");
      if (d) d.open = true;
    }
    if (restoreSelector) {
      const nextFocus = region.querySelector(restoreSelector);
      nextFocus?.focus?.({ preventScroll: true });
    }
    return true;
  }

  function syncEditPausedHint() {
    if (!timerEditing) return;
    const f = (0, shared.$)("#timer-form");
    if (!f || f.dataset?.editId !== timerEditing) return;
    const head = f.closest?.(".card")?.querySelector?.(".card-h");
    if (!head) return;
    const t = timerList.find((x) => x.id === timerEditing);
    const pausedHint = t && t.enabled && t.paused
      ? `<span class="tm-edit-hint">${(0, shared.esc)(globalThis.DuomuI18n?.t("tm.editPausedHint") ?? "保持已暂停状态")}</span>`
      : "";
    head.innerHTML = (0, shared.cardTitle)("alarm-clock", globalThis.DuomuI18n?.t("tm.editTitle") ?? "编辑定时") + pausedHint;
  }

  function patchTimersList(ts = []) {
    timerList = Array.isArray(ts) ? ts : [];
    if (historyState.openTimerId && !timerList.some((t) => t.id === historyState.openTimerId)) {
      closeTimerHistory({ silent: true });
    }
    const ok = renderTimerListRegion();
    if (!ok) return false;
    placeTimerList();
    syncEditPausedHint();
    if (historyState.openTimerId) renderTimerHistoryDrawer();
    return true;
  }

  // The list leads once there is a timer; until then the form does. The list is
  // the one that moves, so the form keeps its focus and what was typed.
  function placeTimerList() {
    const region = (0, shared.$)("#tm-list-region");
    const formCard = (0, shared.$)("#timer-form")?.closest?.(".card");
    if (!formCard) return;
    if (timerList.length) {
      if (region.nextElementSibling !== formCard) formCard.before(region);
    } else if (region.previousElementSibling !== formCard) formCard.after(region);
  }

  function normalizeAuthoritativeTimer(updated) {
    const out = { ...updated, paused: Boolean(updated.paused) };
    if (!out.paused || !updated.paused_at) delete out.paused_at;
    else out.paused_at = updated.paused_at;
    return out;
  }

  function applyUpdatedTimer(updated) {
    if (!updated?.id) return false;
    const normalized = normalizeAuthoritativeTimer(updated);
    const idx = timerList.findIndex((t) => t.id === normalized.id);
    const nextList = idx >= 0
      ? timerList.map((t, i) => (i === idx ? normalized : t))
      : [...timerList, normalized];
    if (shared.autoData?.timers?.timers) {
      const counts = { total: nextList.length, active: 0, paused: 0, closed: 0 };
      for (const item of nextList) counts[timerStatus(item)]++;
      shared.autoData.timers = { ...shared.autoData.timers, timers: nextList, summary: counts };
      const body = (0, shared.$)("#auto-body");
      if (body) body._sig = "";
      if (typeof shared.updateMobileBadges === "function") shared.updateMobileBadges();
    }
    return patchTimersList(nextList);
  }

  function setTimerFilter(next, opts = {}) {
    const valid = VALID_TIMER_FILTERS.has(next) ? next : "all";
    if (timerFilter === valid) {
      if (opts.focusTab) {
        (0, shared.$)("#tm-list-region")?.querySelector?.(`[data-timer-filter="${valid}"]`)?.focus?.({ preventScroll: true });
      }
      return;
    }
    timerFilter = valid;
    renderTimerListRegion({ focusTab: !!opts.focusTab });
  }

  function timersHTML(ts = []) {
    timerList = ts;
    timerEditing = "";
    if (historyState.openTimerId && !ts.some((t) => t.id === historyState.openTimerId)) {
      closeTimerHistory({ silent: true });
    }
    const soon = defaultSoon();
    setTimeout(() => {
      const f = (0, shared.$)("#timer-form");
      if (f) syncTimerForm(f);
      if (historyState.openTimerId) renderTimerHistoryDrawer();
    });
    const list = `<div id="tm-list-region">${timerListRegionHTML(ts)}</div>`;
    return `<p class="panel-intro">${globalThis.DuomuI18n?.t("tm.intro") ?? "到点会给 Duomu（或某个 agent）发一条消息：每天的例行检查、过一会儿的跟进提醒。Duomu 自己也会设定时来跟进。"}</p>
      ${ts.length ? list : ""}
      <div class="card"><div class="card-h">${(0, shared.cardTitle)("alarm-clock", globalThis.DuomuI18n?.t("tm.newTitle") ?? "新建定时")}</div>
        <form class="form tm-form" id="timer-form" data-mode="weekdays">
          <div class="tm-field set-row set-row-flush set-row-has-seg">
            <div class="set-row-main">
              <span class="set-row-title">${globalThis.DuomuI18n?.t("tm.when") ?? "什么时候"}</span>
              <div class="set-row-ctrl">
                <div class="seg tm-mode">${[["daily", "每天"], ["weekdays", "工作日"], ["weekly", "每周"], ["every", "每隔"], ["once", "一次"], ["custom", "自定义"]].map(([m, l]) => `<button type="button" data-mode="${m}">${globalThis.DuomuI18n?.t("tm.mode." + m) ?? l}</button>`).join("")}</div>
              </div>
            </div>
            <div class="tm-when">
              <div class="tm-days" data-days="weekly" data-show="weekly">${WEEK.map(([d, l], i) => `<button type="button" data-day="${d}" class="touch-hit${i === 0 ? " on" : ""}">${dayLabel(d, l)}</button>`).join("")}</div>
              <div class="tm-days-wrap" data-show="custom">
                <div class="tm-days" data-days="custom">${WEEK.map(([d, l], i) => `<button type="button" data-day="${d}" class="touch-hit${i === 0 ? " on" : ""}">${dayLabel(d, l)}</button>`).join("")}</div>
                <button type="button" class="chip-btn" data-all-days aria-pressed="false">${globalThis.DuomuI18n?.t("tm.allDays") ?? "每天"}</button>
              </div>
              <label class="tm-input-hit" data-show="daily weekdays weekly"><input type="time" name="clock" value="09:00"></label>
              <div class="tm-clocks" data-show="custom">
                ${clockItemHTML("09:00", 0, false)}
                <button type="button" class="btn small tm-add-clock" data-add-clock>${(0, shared.ico)("plus")}${globalThis.DuomuI18n?.t("tm.addClock") ?? "添加时间"}</button>
              </div>
              <span class="tm-every" data-show="every"><label class="tm-input-hit"><input type="number" name="every_n" min="1" value="2"></label><select name="every_u" data-pick="compact" data-title="${(0, shared.esc)(globalThis.DuomuI18n?.t("tm.unitTitle") ?? "单位")}"><option value="m">${globalThis.DuomuI18n?.t("tm.unitMin") ?? "分钟"}</option><option value="h" selected>${globalThis.DuomuI18n?.t("tm.unitHour") ?? "小时"}</option><option value="d">${globalThis.DuomuI18n?.t("tm.unitDay") ?? "天"}</option></select></span>
              <span class="tm-once" data-show="once"><label class="tm-input-hit"><input type="datetime-local" name="at" value="${localStamp(soon)}"></label><span class="tm-chips">${[[globalThis.DuomuI18n?.t("tm.chip30m") ?? "30 分钟后", 30], [globalThis.DuomuI18n?.t("tm.chip1h") ?? "1 小时后", 60], [globalThis.DuomuI18n?.t("tm.chip9am") ?? "明早 9 点", "am"]].map(([l, v]) => `<button type="button" class="chip-btn" data-at="${v}">${l}</button>`).join("")}</span></span>
            </div>
          </div>
          <label class="tm-text tm-title-field"><span class="tm-lab">${globalThis.DuomuI18n?.t("tm.titleLabel") ?? "标题"}</span><input name="title_text" maxlength="40" autocomplete="off" placeholder="${(0, shared.esc)(globalThis.DuomuI18n?.t("tm.titlePh") ?? "不填就按内容自动生成")}"></label>
          <label class="tm-text"><span class="tm-lab">${globalThis.DuomuI18n?.t("tm.sayLabel") ?? "说什么"}</span><textarea name="text" rows="2" placeholder="${(0, shared.esc)(globalThis.DuomuI18n?.t("tm.sayPh") ?? "例如：检查各个任务的进展，有卡住的告诉我")}" required></textarea></label>
          <div class="tm-foot">
            <label class="tm-target set-row-field"${duomuExt.timerChannels(shared.autoData.inbox) ? "" : " hidden"}><span class="set-row-key">${globalThis.DuomuI18n?.t("tm.channelLabel") ?? "发到"}</span><span class="set-row-val"><select name="channel" data-pick="compact" data-title="${(0, shared.esc)(globalThis.DuomuI18n?.t("tm.channelTitle") ?? "结果发到哪里")}"><option value="" data-sub="${(0, shared.esc)(globalThis.DuomuI18n?.t("tm.duomuChatSub") ?? "Duomu 的对话")}">Duomu</option>${duomuExt.timerChannels(shared.autoData.inbox)}</select></span></label>
            <label class="tm-target set-row-field"><span class="set-row-key">${globalThis.DuomuI18n?.t("tm.targetLabel") ?? "交给"}</span><span class="set-row-val"><select name="target" data-pick="compact" data-title="${(0, shared.esc)(globalThis.DuomuI18n?.t("tm.targetTitle") ?? "到点交给谁")}"><option value="" data-sub="${(0, shared.esc)(globalThis.DuomuI18n?.t("tm.targetDuomuSub") ?? "由它决定怎么处理")}">Duomu</option>${shared.sup.workers.filter((w) => !w.ended).map((w) => `<option value="${(0, shared.esc)(w.name)}" data-sub="${(0, shared.esc)(shared.KIND_LABEL[w.kind] || w.kind)}">${(0, shared.esc)(w.name)}</option>`).join("")}</select></span></label>
            <span class="tm-sum muted"></span>
            <span class="tm-submit-group set-row-acts">
              <button type="button" class="btn small" data-cancel-edit hidden>${globalThis.DuomuI18n?.t("common.cancel") ?? "取消"}</button>
              <button type="submit" class="btn primary small">${globalThis.DuomuI18n?.t("dev.add") ?? "添加"}</button>
            </span>
          </div>
        </form></div>
      ${ts.length ? "" : list}`;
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
  const TIMER_FILTER_ORDER = ["all", "active", "paused", "closed"];
  const timerListHost = (0, shared.$)("#auto-body");
  timerListHost.addEventListener("keydown", (e) => {
    const tab = e.target?.closest?.("[data-timer-filter]");
    if (!tab) return;
    const curIdx = TIMER_FILTER_ORDER.indexOf(tab.dataset.timerFilter);
    if (curIdx < 0) return;
    let nextIdx = -1;
    if (e.key === "ArrowRight") nextIdx = (curIdx + 1) % TIMER_FILTER_ORDER.length;
    else if (e.key === "ArrowLeft") nextIdx = (curIdx - 1 + TIMER_FILTER_ORDER.length) % TIMER_FILTER_ORDER.length;
    else if (e.key === "Home") nextIdx = 0;
    else if (e.key === "End") nextIdx = TIMER_FILTER_ORDER.length - 1;
    if (nextIdx < 0) return;
    e.preventDefault();
    setTimerFilter(TIMER_FILTER_ORDER[nextIdx], { focusTab: true });
  });

  // ───────────────────────────── timer history slide-over drawer
  const historyState = {
    openTimerId: "",
    filter: "all",
    expandedErrors: new Set(),
    loading: false,
    error: "",
    data: null,
    seq: 0,
  };
  const htx = (key, zh, vars) => (0, shared.tx)(key, zh, vars);

  function formatCompactDuration(ms) {
    const n = Number(ms);
    if (!Number.isFinite(n) || n < 0) return "";
    if (n < 1000) return "<1s";
    const totalSec = Math.floor(n / 1000);
    if (totalSec < 60) return `${totalSec}s`;
    const mins = Math.floor(totalSec / 60);
    const secs = totalSec % 60;
    if (mins < 60) return secs ? `${mins}m ${secs}s` : `${mins}m`;
    const hrs = Math.floor(mins / 60);
    const remMins = mins % 60;
    return remMins ? `${hrs}h ${remMins}m` : `${hrs}h`;
  }

  function formatRunDuration(run) {
    if (!run) return "";
    if (run.status === "running") {
      const firedMs = run.fired_at ? Date.parse(run.fired_at) : NaN;
      if (!Number.isFinite(firedMs)) return "";
      const elapsed = Math.max(0, Date.now() - firedMs);
      const dur = formatCompactDuration(elapsed < 1000 ? 1000 : elapsed);
      return dur ? htx("tm.historyRunningDur", "已运行 {dur}", { dur }) : "";
    }
    const dur = formatCompactDuration(run.duration_ms);
    return dur ? htx("tm.historyDur", "耗时 {dur}", { dur }) : "";
  }

  function runStatusLabel(st) {
    if (st === "running") return htx("tm.historyStatusRunning", "运行中");
    if (st === "failed") return htx("tm.historyStatusFailed", "失败");
    return htx("tm.historyStatusOK", "成功");
  }

  function syncHistoryRowState() {
    const id = historyState.openTimerId;
    (0, shared.$$)("#auto-body li.row[data-timer-id]").forEach((row) => {
      const on = !!id && row.dataset.timerId === id;
      row.classList.toggle("is-selected", on);
      const btn = row.querySelector("[data-open-history]");
      if (btn) {
        btn.classList.toggle("is-active", on);
        btn.setAttribute("aria-expanded", on ? "true" : "false");
      }
    });
  }

  function ensureHistoryDrawer() {
    const host = (0, shared.$)("#v-auto");
    if (!host) return null;
    let drawer = host.querySelector("#th-drawer");
    if (!drawer) {
      drawer = document.createElement("aside");
      drawer.className = "th-drawer";
      drawer.id = "th-drawer";
      drawer.setAttribute("role", "dialog");
      drawer.setAttribute("aria-modal", "false");
      drawer.setAttribute("aria-labelledby", "th-title");
      drawer.hidden = true;
      drawer.innerHTML = `<header class="th-head">
          <div class="th-head-text">
            <h2 class="th-title" id="th-title"></h2>
            <div class="th-spec" id="th-spec"></div>
          </div>
          <button type="button" class="icon-btn" data-close-history aria-label="${(0, shared.esc)(htx("tm.historyCloseAria", "关闭执行历史"))}" title="${(0, shared.esc)(htx("common.close", "关闭"))}">${(0, shared.ico)("x")}</button>
        </header>
        <div class="th-subhead">
          <div class="th-summary-line" id="th-summary-line"></div>
          <div class="th-filters" id="th-filters" role="group" aria-label="${(0, shared.esc)(htx("tm.historyFilterAria", "按执行状态筛选"))}"></div>
        </div>
        <div class="th-body" id="th-body"></div>`;
      host.appendChild(drawer);
      drawer.addEventListener("click", (e) => {
        const closeBtn = e.target.closest("[data-close-history]");
        if (closeBtn) {
          closeTimerHistory({ restoreFocus: true });
          return;
        }
        const filterBtn = e.target.closest("[data-history-filter]");
        if (filterBtn) {
          historyState.filter = filterBtn.dataset.historyFilter || "all";
          renderTimerHistoryDrawer();
          return;
        }
        const errBtn = e.target.closest("[data-toggle-error]");
        if (errBtn) {
          const rid = errBtn.dataset.toggleError;
          if (historyState.expandedErrors.has(rid)) historyState.expandedErrors.delete(rid);
          else historyState.expandedErrors.add(rid);
          renderTimerHistoryDrawer();
          return;
        }
        const retryBtn = e.target.closest("[data-history-retry]");
        if (retryBtn && historyState.openTimerId) {
          void fetchTimerHistory(historyState.openTimerId);
          return;
        }
        const jumpBtn = e.target.closest("[data-jump-ref]");
        if (jumpBtn) {
          jumpToHistorySession(jumpBtn.dataset.jumpRef || "", jumpBtn.dataset.jumpLabel || "");
        }
      });
    }
    return drawer;
  }

  function jumpToHistorySession(ref, label) {
    const targetRef = String(ref || "").trim();
    const displayLabel = displayActor(label || targetRef, "Duomu");
    if (!targetRef || targetRef === "chat:main" || (targetRef.startsWith("worker:") && isDuomuActor(targetRef.slice("worker:".length)))) {
      closeTimerHistory();
      location.hash = duomuMainRoute.home;
      return;
    }
    if (targetRef.startsWith("worker:")) {
      const name = targetRef.slice("worker:".length);
      const workers = (shared.sup?.workers || []).filter((w) => w && w.name === name);
      workers.sort((a, b) => {
        if (!!a.ended !== !!b.ended) return a.ended ? 1 : -1;
        return Date.parse(b.created_at || "") - Date.parse(a.created_at || "");
      });
      let href = "";
      for (const w of workers) {
        href = (0, shared.workerHref)(w);
        if (href) break;
      }
      if (!href) {
        const past = (shared.hist || []).find((h) => h && h.name === name && h.id);
        if (past) href = `#/h/${encodeURIComponent(past.id)}`;
      }
      if (href) {
        closeTimerHistory();
        location.hash = href;
      } else {
        (0, shared.toast)(htx("tm.historyJumpMissing", "未找到原会话「{label}」", { label: displayLabel }), "attn");
      }
      return;
    }
    if (targetRef.startsWith("ext:")) {
      const rest = targetRef.slice("ext:".length);
      const idx = rest.indexOf(":");
      if (idx > 0 && idx < rest.length - 1) {
        const channel = rest.slice(0, idx);
        const chatId = rest.slice(idx + 1);
        closeTimerHistory();
        location.hash = `#/inbox/${encodeURIComponent(channel)}/${encodeURIComponent(chatId)}`;
        return;
      }
    }
    (0, shared.toast)(htx("tm.historyJumpMissing", "未找到原会话「{label}」", { label: displayLabel }), "attn");
  }

  function renderTimerHistoryDrawer() {
    const host = (0, shared.$)("#v-auto");
    const drawer = ensureHistoryDrawer();
    if (!host || !drawer) return;
    const timer = timerList.find((t) => t.id === historyState.openTimerId);
    if (!timer) {
      host.classList.remove("th-drawer-open");
      drawer.classList.remove("open");
      drawer.hidden = true;
      shared.syncBackLayer?.(drawer, false);
      syncHistoryRowState();
      return;
    }
    host.classList.add("th-drawer-open");
    drawer.hidden = false;
    shared.syncBackLayer?.(drawer, true, () => closeTimerHistory({ restoreFocus: true }));
    requestAnimationFrame(() => {
      if (historyState.openTimerId === timer.id) drawer.classList.add("open");
    });

    const titleEl = drawer.querySelector("#th-title");
    const specEl = drawer.querySelector("#th-spec");
    const sumEl = drawer.querySelector("#th-summary-line");
    const filtersEl = drawer.querySelector("#th-filters");
    const bodyEl = drawer.querySelector("#th-body");
    const closeBtn = drawer.querySelector("[data-close-history]");
    if (closeBtn) {
      closeBtn.setAttribute("aria-label", htx("tm.historyCloseAria", "关闭执行历史"));
      closeBtn.title = htx("common.close", "关闭");
    }
    if (filtersEl) filtersEl.setAttribute("aria-label", htx("tm.historyFilterAria", "按执行状态筛选"));

    titleEl.textContent = timer.title || timer.text || timer.id;
    const st = timerStatus(timer);
    const stLabel = st === "active"
      ? htx("tm.statusActive", "开启中")
      : st === "paused"
        ? htx("tm.statusPaused", "已暂停")
        : htx("tm.statusClosed", "已关闭");
    const specParts = [describeSpec(timer.spec), htx("tm.historySpecTarget", "交给 {target}", { target: displayActor(timer.target, "Duomu") }), stLabel];
    if (timer.thread?.startsWith("ext:")) {
      specParts.splice(2, 0, htx("tm.sendTo", "发到 {name}", { name: (0, shared.convName)(timer.thread) }));
    }
    specEl.innerHTML = specParts.map((p) => `<span>${(0, shared.esc)(p)}</span>`).join('<span aria-hidden="true">·</span>');

    const data = historyState.data;
    const maxRuns = data?.retention?.max_runs || 20;
    const maxDays = data?.retention?.max_days || 30;
    const runs = Array.isArray(data?.runs) ? data.runs : [];
    const counts = data?.counts || {
      total: runs.length,
      running: runs.filter((r) => r.status === "running").length,
      ok: runs.filter((r) => r.status === "ok").length,
      failed: runs.filter((r) => r.status === "failed").length,
    };

    if (!counts.total) {
      sumEl.innerHTML = `<span>${(0, shared.esc)(htx("tm.historySummaryEmpty", "近 {max} 次 · 暂无记录", { max: maxRuns }))}</span><span class="th-summary-note">${(0, shared.esc)(htx("tm.historySummaryNoteEmpty", "保留最近 {max} 条（{days} 天内）", { max: maxRuns, days: maxDays }))}</span>`;
    } else {
      const runningTail = counts.running > 0 ? htx("tm.historySummaryRunning", " · 运行中 {running}", { running: counts.running }) : "";
      sumEl.innerHTML = `<span>${(0, shared.esc)(htx("tm.historySummary", "近 {max} 次 · 成功 {ok} / 失败 {failed}", { max: maxRuns, ok: counts.ok, failed: counts.failed }) + runningTail)}</span><span class="th-summary-note">${(0, shared.esc)(htx("tm.historySummaryNote", "最多保留 {max} 条", { max: maxRuns }))}</span>`;
    }

    const filters = [
      ["all", htx("tm.historyFilterAll", "全部"), counts.total],
      ["running", htx("tm.historyStatusRunning", "运行中"), counts.running],
      ["ok", htx("tm.historyStatusOK", "成功"), counts.ok],
      ["failed", htx("tm.historyStatusFailed", "失败"), counts.failed],
    ];
    filtersEl.innerHTML = filters.map(([key, label, count]) =>
      `<button type="button" class="log-chip${historyState.filter === key ? " on" : ""}" data-history-filter="${key}" aria-pressed="${historyState.filter === key ? "true" : "false"}">${(0, shared.esc)(label)}<span class="chip-n">${count}</span></button>`
    ).join("");

    if (historyState.loading && !data) {
      bodyEl.innerHTML = `<div class="th-empty" aria-busy="true" role="status"><span class="spinner small" aria-hidden="true"></span><div class="th-empty-sub">${(0, shared.esc)(htx("tm.historyLoading", "正在读取执行历史…"))}</div></div>`;
      syncHistoryRowState();
      return;
    }
    if (historyState.error && !data) {
      bodyEl.innerHTML = `<div class="th-empty">${(0, shared.ico)("history")}<div class="th-empty-title th-state-err">${(0, shared.esc)(htx("tm.historyLoadFail", "读取执行历史失败"))}</div><div class="th-empty-sub">${(0, shared.esc)(historyState.error)}</div><button type="button" class="btn small" data-history-retry>${(0, shared.esc)(htx("auto.retry", "重试"))}</button></div>`;
      syncHistoryRowState();
      return;
    }

    const filtered = historyState.filter === "all" ? runs : runs.filter((r) => r.status === historyState.filter);
    if (!filtered.length) {
      const noRuns = !runs.length;
      bodyEl.innerHTML = `<div class="th-empty">${(0, shared.ico)("history")}<div class="th-empty-title">${(0, shared.esc)(noRuns ? htx("tm.historyEmptyTitle", "还没有执行记录") : htx("tm.historyFilterEmptyTitle", "当前筛选下没有记录"))}</div><div class="th-empty-sub">${(0, shared.esc)(noRuns ? htx("tm.historyEmptySub", "这条定时尚未触发，首次运行后将自动保留最近 {max} 条摘要（{days} 天内）。", { max: maxRuns, days: maxDays }) : htx("tm.historyFilterEmptySub", "可切换上方状态胶囊查看其他执行记录。"))}</div></div>`;
      syncHistoryRowState();
      return;
    }

    const jumpText = htx("tm.historyJump", "看会话");
    const jumpTitle = htx("tm.historyJumpTitle", "打开原会话查看完整过程");
    const errShow = htx("tm.historyErrShow", "查看报错");
    const errHide = htx("tm.historyErrHide", "收起报错");
    const errRegion = htx("tm.historyErrRegion", "失败报错详情");
    const runningFallback = htx("tm.historyRunningFallback", "任务正在执行中…");

    bodyEl.innerHTML = `<ul class="th-list">${filtered.map((r) => {
      const rid = String(r.id);
      const isFailed = r.status === "failed" && !!r.error_line;
      const isOpen = isFailed && historyState.expandedErrors.has(rid);
      const when = r.fired_at ? (0, shared.sepTime)(r.fired_at) : "";
      const whenFull = r.fired_at ? (0, shared.fullTime)(r.fired_at) : "";
      const dur = formatRunDuration(r);
      const summary = r.summary || (r.status === "running" ? runningFallback : "");
      return `<li class="th-item" data-run-id="${(0, shared.esc)(rid)}">
        <div class="th-item-top">
          <div class="th-item-meta">
            <span class="th-st is-${(0, shared.esc)(r.status)}"><i class="th-dot" aria-hidden="true"></i>${(0, shared.esc)(runStatusLabel(r.status))}</span>
            ${when ? `<span${whenFull ? ` title="${(0, shared.esc)(whenFull)}"` : ""}>${(0, shared.esc)(when)}</span>` : ""}
            ${dur ? `<span>${(0, shared.esc)(dur)}</span>` : ""}
          </div>
          <button type="button" class="th-jump" data-jump-ref="${(0, shared.esc)(r.worker_or_thread_ref || "")}" data-jump-label="${(0, shared.esc)(r.ref_label || "")}" title="${(0, shared.esc)(jumpTitle)}">${(0, shared.esc)(jumpText)}${(0, shared.ico)("arrow-up-right")}</button>
        </div>
        ${summary ? `<p class="th-summary">${(0, shared.esc)(summary)}</p>` : ""}
        ${isFailed ? `<div class="th-err-wrap">
          <button type="button" class="th-err-toggle" data-toggle-error="${(0, shared.esc)(rid)}" aria-expanded="${isOpen ? "true" : "false"}">
            ${(0, shared.ico)("chevron-down")}<span>${(0, shared.esc)(isOpen ? errHide : errShow)}</span>
          </button>
          ${isOpen ? `<div class="th-err-box" role="region" aria-label="${(0, shared.esc)(errRegion)}"><pre class="th-err-line">${(0, shared.esc)(r.error_line)}</pre></div>` : ""}
        </div>` : ""}
      </li>`;
    }).join("")}</ul>`;
    syncHistoryRowState();
  }

  async function fetchTimerHistory(id) {
    const seq = ++historyState.seq;
    historyState.loading = true;
    historyState.error = "";
    renderTimerHistoryDrawer();
    try {
      const resp = await (0, shared.api)(`/api/super/timers/${encodeURIComponent(id)}/history`);
      if (seq !== historyState.seq || historyState.openTimerId !== id) return;
      historyState.data = resp;
      historyState.loading = false;
      historyState.error = "";
      renderTimerHistoryDrawer();
    } catch (err) {
      if (seq !== historyState.seq || historyState.openTimerId !== id) return;
      historyState.loading = false;
      historyState.error = err?.message || htx("tm.historyLoadFail", "读取执行历史失败");
      renderTimerHistoryDrawer();
    }
  }

  function openTimerHistory(id) {
    if (!id) return;
    historyState.openTimerId = id;
    historyState.filter = "all";
    historyState.expandedErrors.clear();
    historyState.data = null;
    historyState.error = "";
    const bodyEl = (0, shared.$)("#th-body");
    if (bodyEl) bodyEl.scrollTop = 0;
    syncHistoryRowState();
    const row = (0, shared.$)(`#auto-body li.row[data-timer-id="${CSS.escape(id)}"]`);
    if (row) row.scrollIntoView({ block: "nearest" });
    void fetchTimerHistory(id);
  }

  function closeTimerHistory({ restoreFocus = false, silent = false, ifTimerId = "" } = {}) {
    if (ifTimerId && historyState.openTimerId !== ifTimerId) return;
    const prevId = historyState.openTimerId;
    if (!prevId && silent) return;
    historyState.seq++;
    historyState.openTimerId = "";
    historyState.filter = "all";
    historyState.expandedErrors.clear();
    historyState.loading = false;
    historyState.error = "";
    historyState.data = null;
    const host = (0, shared.$)("#v-auto");
    const drawer = host?.querySelector("#th-drawer");
    host?.classList.remove("th-drawer-open");
    if (drawer) {
      drawer.classList.remove("open");
      drawer.hidden = true;
      shared.syncBackLayer?.(drawer, false);
    }
    syncHistoryRowState();
    if (restoreFocus && prevId) {
      (0, shared.$)(`#auto-body [data-open-history="${CSS.escape(prevId)}"]`)?.focus({ preventScroll: true });
    }
  }

  function toggleTimerHistory(id) {
    if (!id) return;
    if (historyState.openTimerId === id) {
      closeTimerHistory({ restoreFocus: true });
    } else {
      openTimerHistory(id);
    }
  }

  if (typeof document !== "undefined" && typeof document.addEventListener === "function") {
    document.addEventListener("keydown", (e) => {
      if (e.key !== "Escape" || !historyState.openTimerId) return;
      if (document.querySelector?.("dialog[open]")) return;
      e.preventDefault();
      closeTimerHistory({ restoreFocus: true });
    });
  }

});
