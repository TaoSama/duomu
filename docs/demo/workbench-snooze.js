// "Later" on a workbench decision. The hub keeps it, so what this page shows is
// the hub's record; marks an earlier version kept in this browser are handed to
// the hub once and then forgotten.
(() => {
  const retryAfter = 60_000;

  function mount({ api, hub, storage }) {
    let migrating = false, retryAt = 0;
    const waiting = () => Object.entries(storage.read() || {})
      .filter(([, mark]) => mark?.state === "snoozed" && mark.at > Date.now());

    function read() {
      const marks = Object.fromEntries(waiting());
      for (const [id, { until, due }] of Object.entries(hub.read()?.items || {})) marks[id] = { state: "snoozed", at: until, due: !!due };
      return marks;
    }

    async function post(body) {
      const view = await api("/api/wb/snooze", { body });
      // A snapshot that came in meanwhile may already hold a later change.
      if (!(hub.read()?.rev >= view.rev)) hub.write(view);
      return view.items[body.id];
    }

    async function migrate() {
      if (migrating || !hub.read() || !storage.read() || Date.now() < retryAt) return;
      migrating = true;
      try {
        for (const [id, { at }] of waiting()) {
          try { await post({ id, until: at, migrate: true }); }
          catch (err) {
            // Settled or already past: nothing left to bring over.
            if (err.code !== "snooze_settled" && err.code !== "snooze_time") throw err;
          }
          const left = storage.read();
          if (!left) return; // signed out meanwhile
          delete left[id];
          storage.write(left);
        }
        storage.clear();
      } catch (err) {
        retryAt = Date.now() + retryAfter;
        console.warn("moving workbench snoozes to the hub:", err);
      } finally { migrating = false; }
    }

    return {
      read, migrate,
      // when: { for_sec } or { until } (unix ms), or { cancel: true }
      save: (id, when) => post({ id, ...when }),
    };
  }

  window.duomuWorkbenchSnooze = { mount };
})();
