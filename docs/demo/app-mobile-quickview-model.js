/* Pure selection rules for the compact quickview sections. */
collieApp.register(function* (shared) {
  "use strict";
  yield { get quickviewModel() { return model; } };

  const PENDING_LIMIT = 2;
  const ACTIVE_TASK_LIMIT = 2;
  const DONE_LIMIT = 1;

  function pendingPreview(items, expanded = false) {
    if (expanded) return items;
    const chosen = [];
    const confirm = items.find((item) => (item.kind || "confirm") === "confirm");
    const reply = items.find((item) => item.kind === "reply");
    if (confirm) chosen.push(confirm);
    if (reply) chosen.push(reply);
    for (const item of items) {
      if (chosen.length >= PENDING_LIMIT) break;
      if (!chosen.includes(item)) chosen.push(item);
    }
    return chosen;
  }

  function taskPreview(tasks, done, expanded = false) {
    if (expanded) return { tasks, done, hidden: 0 };
    const chosen = [];
    for (const state of ["wait", "work", "ship"]) {
      if (chosen.length >= ACTIVE_TASK_LIMIT) break;
      const row = tasks.find((item) => item.state === state);
      if (row && !chosen.includes(row)) chosen.push(row);
    }
    for (const row of tasks) {
      if (chosen.length >= ACTIVE_TASK_LIMIT) break;
      if (!chosen.includes(row)) chosen.push(row);
    }
    const selected = new Set(chosen);
    const shownDone = done.slice(0, DONE_LIMIT);
    return {
      tasks: tasks.filter((row) => selected.has(row)),
      done: shownDone,
      hidden: tasks.length - chosen.length + done.length - shownDone.length,
    };
  }

  const model = { pendingPreview, taskPreview };
});
