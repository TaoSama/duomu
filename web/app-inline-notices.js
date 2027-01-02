// Reuse the top alerts' bounded "until change" records. Page-specific notices
// have a separate key so a hub snapshot cannot prune another page's incidents.
(() => {
  "use strict";
  const model = window.duomuTopAlerts;
  const key = "duomu.inlineNotices.snoozed.v1";
  const read = () => model.readSnoozed(undefined, key);
  const write = records => model.writeSnoozed(records, undefined, key);
  let encoder, records;
  // Keep diagnostic text, conversation names and model IDs out of storage.
  const digest = value => globalThis.duomuXferHash.createSha256().update((encoder ??= new TextEncoder()).encode(value)).hex();
  const noticeId = id => id.includes(":") ? id.split(":")[0] + ":" + digest(id) : id;
  window.addEventListener("storage", event => {
    if (event.key === key || event.key === null) records = read();
  });

  function forget(id) {
    if (!records[id]) return;
    const latest = read();
    if (latest[id]?.signature === records[id].signature) {
      delete latest[id];
      write(latest);
    }
    records = latest;
  }

  document.addEventListener("click", event => {
    const button = event.target.closest("[data-notice-close]");
    const banner = button?.closest("[data-inline-notice]");
    if (!banner) return;
    event.stopPropagation();
    const item = { id: button.dataset.noticeClose, signature: button.dataset.noticeState, rank: model.SEV_RANK.info };
    records = model.snoozeItem(read(), item, "change");
    write(records);
    banner.hidden = true;
    banner.dispatchEvent(new Event("noticeclose"));
  }, true);

  // Only an observed recovery should pass null. A missing snapshot is not a recovery.
  globalThis.duomuInlineNotice = (name, state) => {
    records ??= read();
    const id = noticeId(name);
    if (state == null) {
      forget(id);
      return { hidden: false, button: "" };
    }
    const signature = digest(JSON.stringify(state));
    if (records[id]?.signature !== signature) forget(id);
    const label = window.duomuMarkdown.esc(DuomuI18n.t("alert.dismissNotice"));
    return {
      hidden: records[id]?.signature === signature,
      button: `<button type="button" class="icon-btn" data-notice-close="${window.duomuMarkdown.esc(id)}" data-notice-state="${signature}" aria-label="${label}" title="${label}">${window.duomuIcons.svg("x")}</button>`,
    };
  };

  // Lists can observe several independent recoveries in one authoritative refresh.
  globalThis.duomuInlineNotice.reconcile = (group, active) => {
    records ??= read();
    const ids = new Set(active.map(noticeId));
    for (const id of Object.keys(records)) {
      if (id.startsWith(group + ":") && !ids.has(id)) forget(id);
    }
  };
})();
