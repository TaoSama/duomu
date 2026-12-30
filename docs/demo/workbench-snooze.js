// "Later" on a workbench decision. The hub keeps it for every device, except
// for a dialog or a required choice: an agent waits on those, so putting one
// off stays in this browser. Marks an earlier version kept here for any other
// item are only waiting to be handed to the hub, and hide nothing meanwhile.
(() => {
  const retryAfter = 60_000;
  const localLifetime = 7 * 24 * 60 * 60 * 1000;

  // The mark that applies to an item, from what read() returns.
  const markOf = (marks, id, here) => here ? marks?.[id]?.here : marks?.[id];
  const isLater = (mark, now) => mark?.state === "snoozed" && !mark.due && mark.at > now;

  function mount({ api, hub, storage }) {
    let migrating = false, retryAt = 0;
    const stored = () => Object.entries(storage.read() || {})
      .filter(([, mark]) => mark?.state === "snoozed" && mark.at > Date.now() - localLifetime);
    function keep(entries) {
      const next = entries.length ? Object.fromEntries(entries) : null;
      const kept = next ? storage.write(next) !== false : (storage.clear(), !storage.read());
      if (!kept) throw Object.assign(new Error("没有保存成功，请稍后重试"), { code: "snooze_save" });
    }

    function read() {
      const marks = {};
      for (const [id, { until, due }] of Object.entries(hub.read()?.items || {})) if (until) marks[id] = { state: "snoozed", at: until, due: !!due };
      for (const [id, { at }] of stored()) marks[id] = { ...marks[id], here: { state: "snoozed", at, here: true } };
      return marks;
    }

    // A snapshot that came in meanwhile may already hold a later change.
    const take = (view) => { if (view && !(hub.read()?.rev >= view.rev)) hub.write(view); };
    async function post(body) {
      try {
        const { replaced = 0, ...view } = await api("/api/wb/snooze", { body });
        take(view);
        return { ...view.items[body.id], replaced };
      } catch (err) { take(err.data?.wb_snoozes); throw err; }
    }

    function put(id, at) {
      keep([...stored().filter(([key]) => key !== id), ...(at ? [[id, { state: "snoozed", at, local: true }]] : [])]);
    }

    // when: { for_sec } or { until } (unix ms). undo takes back this one only.
    async function save(id, when, here) {
      if (here) {
        const previous = read()[id]?.here?.at, until = when.until || Date.now() + when.for_sec * 1000;
        put(id, until);
        return { until, undo: async () => { if (read()[id]?.here?.at === until) put(id, previous); } };
      }
      const { until, rev, replaced } = await post({ id, ...when });
      return { until, undo: () => post({ id, undoes: rev, ...(replaced ? { until: replaced } : { cancel: true }) }) };
    }

    // Resolves to whether anything moved to the hub.
    async function migrate() {
      if (migrating || !hub.read() || !storage.read() || Date.now() < retryAt) return false;
      migrating = true;
      let moved = false;
      try {
        for (const [id, mark] of stored()) {
          if (mark.local) continue;
          let local = false;
          if (mark.at > Date.now()) {
            try { await post({ id, until: mark.at, migrate: true }); moved = true; }
            catch (err) {
              local = err.code === "snooze_local";
              // Settled, past, or gone by then: nothing left to bring over.
              if (!local && !["snooze_settled", "snooze_time", "snooze_expires"].includes(err.code)) throw err;
            }
          }
          if (!storage.read()) return moved; // signed out meanwhile
          keep(stored().flatMap(([key, now]) => key !== id ? [[key, now]] : local ? [[key, { ...now, local }]] : []));
        }
        if (!stored().length) storage.clear();
      } catch (err) {
        retryAt = Date.now() + retryAfter;
        console.warn("moving workbench snoozes to the hub:", err);
      } finally { migrating = false; }
      return moved;
    }

    return { read, save, migrate };
  }

  window.duomuWorkbenchSnooze = { mount, markOf, isLater };
})();
