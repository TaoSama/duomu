import { readAppSource } from "./app-source.cjs";
import assert from "node:assert/strict";
import { test } from "node:test";
import vm from "node:vm";

const source = readAppSource();
const start = source.indexOf("  // ───────────────────────────── timers: picked, not typed");
const end = source.indexOf("  function timersHTML(", start);
assert.ok(start >= 0 && end > start, "expected timers logic block in app source");
const snippet = source.slice(start, end);

function makeClassList(initial = []) {
  const set = new Set(initial);
  return {
    add: (c) => set.add(c),
    remove: (c) => set.delete(c),
    toggle: (c, force) => (force === undefined ? (set.has(c) ? set.delete(c) : set.add(c)) : (force ? set.add(c) : set.delete(c))),
    contains: (c) => set.has(c),
  };
}

function makeButton(attrs = {}, classes = []) {
  const dataset = { ...attrs };
  const el = {
    dataset,
    classList: makeClassList(classes),
    hidden: false,
    textContent: "",
    attrs: {},
    setAttribute(k, v) { this.attrs[k] = String(v); },
  };
  return el;
}

function makeSelect(options, initial = "") {
  const opts = options.map(([value, textContent]) => ({
    value,
    textContent,
    dataset: {},
    remove() { const i = opts.indexOf(this); if (i >= 0) opts.splice(i, 1); },
  }));
  let htmlText = "";
  const label = { hidden: false };
  const sel = {
    value: initial,
    options: opts,
    get innerHTML() { return htmlText; },
    set innerHTML(v) {
      htmlText = String(v);
      opts.length = 0;
      for (const m of htmlText.matchAll(/<option value="([^"]*)"[^>]*>([^<]*)<\/option>/g)) {
        opts.push({
          value: m[1],
          textContent: m[2],
          dataset: {},
          remove() { const i = opts.indexOf(this); if (i >= 0) opts.splice(i, 1); },
        });
      }
    },
    get selectedOptions() { return [opts.find((o) => o.value === this.value) || opts[0]].filter(Boolean); },
    querySelectorAll: (q) => q === "option[data-temp-opt]" ? opts.filter((o) => o.dataset.tempOpt) : [],
    appendChild(opt) { opts.push(opt); },
    closest: (q) => q === "label" ? label : q === "#timer-form" ? sel._form || null : null,
    _label: label,
  };
  return sel;
}

function makeHarness(initialTimers = []) {
  const days = ["mon", "tue", "wed", "thu", "fri", "sat", "sun"];
  const modeButtons = ["daily", "weekdays", "weekly", "every", "once", "custom"].map((m) => makeButton({ mode: m }));
  const weeklyButtons = days.map((d, i) => makeButton({ day: d }, i === 0 ? ["on"] : []));
  const customButtons = days.map((d, i) => makeButton({ day: d }, i === 0 ? ["on"] : []));
  const allDaysBtn = makeButton({});
  const cancelBtn = makeButton({});
  cancelBtn.hidden = true;
  const submitBtn = { textContent: "添加" };
  const sumEl = { textContent: "", classList: makeClassList() };
  const cardHead = { innerHTML: "" };
  const card = { querySelector: (q) => q === ".card-h" ? cardHead : null, scrollIntoView() {} };

  let clockItems = [];
  const makeClockItem = (val) => {
    const inp = { value: val, attrs: {}, setAttribute(k, v) { this.attrs[k] = String(v); } };
    const rm = { hidden: false };
    return {
      _inp: inp,
      _rm: rm,
      querySelector: (q) => q === "[data-custom-clock]" ? inp : q === "[data-rm-clock]" ? rm : null,
      remove() { const i = clockItems.indexOf(this); if (i >= 0) clockItems.splice(i, 1); },
    };
  };
  clockItems.push(makeClockItem("09:00"));

  const addBtn = {
    insertAdjacentHTML(_pos, html) {
      for (const m of html.matchAll(/value="([^"]*)"/g)) clockItems.push(makeClockItem(m[1]));
    },
  };
  const clocksBox = {
    querySelectorAll: (q) => q === ".tm-clock-item" ? [...clockItems] : [],
  };

  const showEls = [
    { dataset: { show: "weekly" }, hidden: false },
    { dataset: { show: "custom" }, hidden: false },
    { dataset: { show: "daily weekdays weekly" }, hidden: false },
    { dataset: { show: "every" }, hidden: false },
    { dataset: { show: "once" }, hidden: false },
  ];

  const rows = initialTimers.map((t) => ({ dataset: { timerId: t.id }, classList: makeClassList() }));
  const channelSelect = makeSelect([["", "Duomu"], ["ext:chat:1", "示例群聊"]], "");
  let channelOptionsHTML = '<option value="ext:chat:1">示例群聊</option>';
  const form = {
    dataset: { mode: "weekdays" },
    clock: { value: "09:00" },
    every_n: { value: "2" },
    every_u: makeSelect([["m", "分钟"], ["h", "小时"], ["d", "天"]], "h"),
    at: { value: "2099-01-01T09:00" },
    text: { value: "" },
    target: makeSelect([["", "Duomu"], ["worker-a", "worker-a"]], ""),
    channel: channelSelect,
    closest: (q) => q === ".card" ? card : null,
    querySelector(q) {
      if (q === ".tm-clocks") return clocksBox;
      if (q === "[data-add-clock]") return addBtn;
      if (q === "[data-all-days]") return allDaysBtn;
      if (q === ".tm-sum") return sumEl;
      if (q === "[data-cancel-edit]") return cancelBtn;
      if (q === 'button[type="submit"]') return submitBtn;
      return null;
    },
    querySelectorAll(q) {
      if (q === ".tm-mode button") return modeButtons;
      if (q === "[data-show]") return showEls;
      if (q === '.tm-days[data-days="weekly"] button') return weeklyButtons;
      if (q === '.tm-days[data-days="weekly"] button.on') return weeklyButtons.filter((b) => b.classList.contains("on"));
      if (q === '.tm-days[data-days="custom"] button') return customButtons;
      if (q === '.tm-days[data-days="custom"] button.on') return customButtons.filter((b) => b.classList.contains("on"));
      if (q === "[data-custom-clock]") return clockItems.map((x) => x._inp);
      if (q === ".tm-clock-item") return [...clockItems];
      return [];
    },
  };
  channelSelect._form = form;

  const api = vm.runInNewContext(
    `${snippet}\ntimerList = initialTimers;\n({ describeSpec, timerSpec, syncTimerForm, editTimer, resetTimerForm, timerSubmitThread, timerTimezoneFields, timerUpdatePayload, updateTimerChannels, setDayButtons, renderCustomClocks });`,
    {
      initialTimers,
      Date,
      Intl,
      Object,
      Set,
      String,
      Number,
      Math,
      document: {
        createElement: () => ({ value: "", textContent: "", dataset: {}, remove() {} }),
      },
      esc: (s) => String(s ?? ""),
      ico: () => "",
      cardTitle: (_i, title) => title,
      syncPick: () => {},
      openPick: () => {},
      closePick: () => {},
      pickOpen: null,
      convName: (id) => id,
      duomuExt: { timerChannels: () => channelOptionsHTML },
      autoData: { inbox: {} },
      setTimeout: () => 0,
      clearTimeout: () => {},
      $: (q) => q === "#auto-body" ? { addEventListener() {}, removeEventListener() {} } : q === "#timer-form" ? form : q === "#timer-form select[name=channel]" ? form.channel : null,
      $$: (q) => q === "#auto-body li.row[data-timer-id]" ? rows : q === "#auto-body li.row.is-editing" ? rows.filter((r) => r.classList.contains("is-editing")) : [],
    },
  );

  return {
    api, form, weeklyButtons, customButtons, allDaysBtn, cancelBtn, submitBtn, cardHead, sumEl, rows,
    getClocks: () => clockItems.map((x) => x._inp.value),
    setChannelOptionsHTML: (html) => { channelOptionsHTML = html; },
  };
}

test("describeSpec formats single and multi-clock schedules", () => {
  const { api } = makeHarness();
  assert.equal(api.describeSpec("daily 09:00"), "每天 09:00");
  assert.equal(api.describeSpec("daily 10:35,13:30,16:30"), "每天 10:35、13:30、16:30");
  assert.equal(api.describeSpec("weekdays 10:10,16:10"), "工作日 10:10、16:10");
  assert.equal(api.describeSpec("weekly tue,fri 10:10,16:10"), "每周二、五 10:10、16:10");
  assert.equal(api.describeSpec("every 48h"), "每隔 2 天");
  assert.equal(api.describeSpec("every 1h30m"), "每隔 1h30m");
  assert.equal(api.describeSpec("in 30m"), "30 分钟后（一次）");
});

test("timerSpec maps custom days and deduplicated sorted clocks without polluting weekly", () => {
  const h = makeHarness();
  h.form.dataset.mode = "custom";
  h.api.setDayButtons(h.form, "custom", ["tue", "fri"]);
  h.api.renderCustomClocks(h.form, ["16:10", "10:10", "16:10"]);
  assert.equal(h.api.timerSpec(h.form).spec, "weekly tue,fri 10:10,16:10");

  // All 7 days -> daily; Mon-Fri -> weekdays.
  h.api.setDayButtons(h.form, "custom", ["mon", "tue", "wed", "thu", "fri", "sat", "sun"]);
  assert.equal(h.api.timerSpec(h.form).spec, "daily 10:10,16:10");
  h.api.setDayButtons(h.form, "custom", ["mon", "tue", "wed", "thu", "fri"]);
  assert.equal(h.api.timerSpec(h.form).spec, "weekdays 10:10,16:10");

  // Weekly mode stays strictly on Monday.
  h.form.dataset.mode = "weekly";
  h.form.clock.value = "08:30";
  assert.equal(h.api.timerSpec(h.form).spec, "weekly mon 08:30");
});

test("editTimer preserves non-ext non-main threads while allowing ext threads to switch back to Duomu", () => {
  const timers = [
    { id: "m1", spec: "daily 08:00", text: "topic timer", thread: "chat:topic-x", target: "", enabled: true },
    { id: "m2", spec: "daily 09:00", text: "ext timer", thread: "ext:chat:1", target: "", enabled: true },
  ];
  const h = makeHarness(timers);

  // Editing chat:topic-x keeps chat:topic-x when channel dropdown stays on Duomu ("").
  h.api.editTimer("m1");
  assert.equal(h.form.channel.value, "");
  assert.equal(h.api.timerSubmitThread(h.form), "chat:topic-x");
  // Explicitly picking an ext channel overrides it.
  h.form.channel.value = "ext:chat:1";
  assert.equal(h.api.timerSubmitThread(h.form), "ext:chat:1");

  // Editing an ext channel and switching back to Duomu ("") sends "" (so hub resets to chat:main).
  h.api.editTimer("m2");
  assert.equal(h.form.channel.value, "ext:chat:1");
  h.form.channel.value = "";
  assert.equal(h.api.timerSubmitThread(h.form), "");

  // Reset clears editThread.
  h.api.resetTimerForm(h.form);
  assert.equal(h.form.dataset.editThread, undefined);
  assert.equal(h.api.timerSubmitThread(h.form), "");
});

test("editTimer backfills multi-clock, in, every 48h and preserves composite every 1h30m", () => {
  const future = new Date(Date.now() + 2 * 3600 * 1000);
  const timers = [
    { id: "m1", spec: "weekly tue,fri 10:10,16:10", text: "multi", thread: "chat:main", target: "", enabled: true },
    { id: "m2", spec: "in 30m", text: "follow up", thread: "chat:main", target: "", enabled: true, next_run: future.toISOString() },
    { id: "m3", spec: "every 48h", text: "two days", thread: "chat:main", target: "", enabled: true },
    { id: "m4", spec: "every 1h30m", text: "composite", thread: "chat:main", target: "", enabled: true },
  ];
  const h = makeHarness(timers);

  // Multi-clock backfills custom without mutating weeklyDays (still mon).
  h.api.editTimer("m1");
  assert.equal(h.form.dataset.mode, "custom");
  assert.deepEqual(h.getClocks(), ["10:10", "16:10"]);
  assert.deepEqual(h.weeklyButtons.filter((b) => b.classList.contains("on")).map((b) => b.dataset.day), ["mon"]);

  // in 30m backfills next_run into the once picker and preserves "in 30m" until schedule values change.
  h.api.editTimer("m2");
  assert.equal(h.form.dataset.mode, "once");
  assert.match(h.form.at.value, /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}$/);
  assert.equal(h.api.timerSpec(h.form).spec, "in 30m");
  h.form.at.value = "2099-07-01T15:30";
  assert.equal(h.api.timerSpec(h.form).spec, "at 2099-07-01 15:30");

  // every 48h displays 2 days.
  h.api.editTimer("m3");
  assert.equal(h.form.dataset.mode, "every");
  assert.equal(h.form.every_n.value, "2");
  assert.equal(h.form.every_u.value, "d");

  // every 1h30m displays 90 minutes and preserves original spec verbatim until schedule values change.
  h.api.editTimer("m4");
  assert.equal(h.form.dataset.mode, "every");
  assert.equal(h.form.every_n.value, "90");
  assert.equal(h.form.every_u.value, "m");
  assert.equal(h.api.timerSpec(h.form).spec, "every 1h30m");
  h.form.every_n.value = "60";
  assert.equal(h.api.timerSpec(h.form).spec, "every 60m");
});

test("editTimer normalizes single-digit CLI hours and never drops clocks on text-only save", () => {
  const timers = [
    { id: "c1", spec: "daily 9:00,13:30", text: "cli multi", thread: "chat:main", target: "", enabled: true },
    { id: "c2", spec: "daily 9:00", text: "cli single", thread: "chat:main", target: "", enabled: true },
    { id: "c3", spec: "weekly tue,fri 9:05,16:10", text: "cli weekly", thread: "chat:main", target: "", enabled: true },
    { id: "c4", spec: "daily bad,13:30", text: "corrupt fallback", thread: "chat:main", target: "", enabled: true },
  ];
  const h = makeHarness(timers);

  h.api.editTimer("c1");
  assert.equal(h.form.dataset.mode, "custom");
  assert.deepEqual(h.getClocks(), ["09:00", "13:30"]);
  assert.equal(h.api.timerSpec(h.form).spec, "daily 9:00,13:30");
  h.api.renderCustomClocks(h.form, ["09:00", "14:00"]);
  assert.equal(h.api.timerSpec(h.form).spec, "daily 09:00,14:00");

  h.api.editTimer("c2");
  assert.equal(h.form.dataset.mode, "daily");
  assert.equal(h.form.clock.value, "09:00");
  assert.equal(h.api.timerSpec(h.form).spec, "daily 9:00");
  h.form.clock.value = "09:15";
  assert.equal(h.api.timerSpec(h.form).spec, "daily 09:15");

  h.api.editTimer("c3");
  assert.equal(h.form.dataset.mode, "custom");
  assert.deepEqual(h.getClocks(), ["09:05", "16:10"]);
  assert.equal(h.api.timerSpec(h.form).spec, "weekly tue,fri 9:05,16:10");
  h.api.renderCustomClocks(h.form, ["09:05", "16:30"]);
  assert.equal(h.api.timerSpec(h.form).spec, "weekly tue,fri 09:05,16:30");

  // Unnormalizable legacy clock preserves original spec instead of dropping silently.
  h.api.editTimer("c4");
  assert.equal(h.api.timerSpec(h.form).spec, "daily bad,13:30");
});

test("text-only edit submits only text and keeps ext channel across updateTimerChannels", () => {
  const timers = [
    {
      id: "m5",
      spec: "in 30m",
      text: "old reminder",
      thread: "ext:larkx:oc_old",
      target: "worker-a",
      enabled: true,
      next_run: "2099-12-08T13:19:49+08:00",
    },
  ];
  const h = makeHarness(timers);
  h.api.editTimer("m5");
  assert.equal(h.form.channel.value, "ext:larkx:oc_old");
  assert.equal(h.form.channel._label.hidden, false);

  // Async channel refresh without ext:larkx:oc_old must NOT wipe the editing channel or hide its field.
  h.setChannelOptionsHTML('<option value="ext:chat:1">示例群聊</option>');
  h.api.updateTimerChannels();
  assert.equal(h.form.channel.value, "ext:larkx:oc_old");
  assert.equal(h.form.channel._label.hidden, false);

  // Even when no active channels are returned, keep the editing channel intact.
  h.setChannelOptionsHTML("");
  h.api.updateTimerChannels();
  assert.equal(h.form.channel.value, "ext:larkx:oc_old");
  assert.equal(h.form.channel._label.hidden, false);

  // Changing only text omits spec, thread, target, and timezone from the update payload.
  h.form.text.value = "new reminder text";
  const r = h.api.timerSpec(h.form);
  assert.equal(r.spec, "in 30m");
  assert.deepEqual(JSON.parse(JSON.stringify(h.api.timerUpdatePayload(h.form, r))), { text: "new reminder text", if_match: { text: "old reminder" } });

  // Explicitly switching channel back to Duomu sends thread: "".
  h.form.channel.value = "";
  assert.deepEqual(JSON.parse(JSON.stringify(h.api.timerUpdatePayload(h.form, r))),
    { text: "new reminder text", thread: "", if_match: { text: "old reminder", thread: "ext:larkx:oc_old" } });
});

test("schedule-touched edit submits spec with explicit timezone metadata and RFC3339 at only for changed fields", () => {
  const timers = [
    {
      id: "m6",
      spec: "in 30m",
      text: "unchanged",
      thread: "ext:chat:1",
      target: "worker-a",
      enabled: true,
      next_run: "2099-12-08T13:19:49+08:00",
    },
  ];
  const h = makeHarness(timers);
  h.api.editTimer("m6");
  h.form.at.value = "2099-07-01T15:30";
  const r = h.api.timerSpec(h.form);
  assert.equal(r.spec, "at 2099-07-01 15:30");
  assert.match(r.at, /^2099-07-01T15:30:00[+-]\d{2}:\d{2}$/);
  const body = h.api.timerUpdatePayload(h.form, r);
  assert.equal(body.spec, "at 2099-07-01 15:30");
  assert.equal(body.at, r.at);
  assert.equal(body.tz_offset, -new Date("2099-07-01T15:30").getTimezoneOffset());
  assert.equal("text" in body, false);
  assert.equal("thread" in body, false);
  assert.equal("target" in body, false);
});
