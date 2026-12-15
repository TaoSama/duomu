// The archive controls use the app's confirmation dialog for all three states.
window.duomuArchiveDelete = ({ api, ask, busy, esc, machineName, kindLabels, deleted, remaining, focus }) => {
  const tx = (k, zh, v) => globalThis.DuomuI18n ? globalThis.DuomuI18n.t(k, v, zh)
    : v ? zh.replace(/\{(\w+)\}/g, (_, m) => v[m] ?? "") : zh;
  const dialog = document.querySelector("#ask");
  const details = dialog.querySelector("#archive-delete-details");
  const announcement = dialog.querySelector("#archive-delete-status");
  const title = dialog.querySelector("#ask-title");
  const confirm = dialog.querySelector("#ask-ok");
  const cancel = dialog.querySelector("[data-ask-cancel]");
  const confirmForm = dialog.querySelector("#ask-form");
  const machine = (row) => row.label || machineName(row.machine);
  const engine = (row) => kindLabels[row.kind] || row.kind;
  const size = (bytes) => bytes >= 1e9 ? `${(bytes / 1e9).toFixed(1)} GB`
    : bytes >= 1e6 ? `${(bytes / 1e6).toFixed(1)} MB`
    : bytes >= 1e3 ? `${(bytes / 1e3).toFixed(1)} KB` : `${bytes} B`;
  let active = false, running = false;

  confirmForm.addEventListener("submit", (event) => { if (running) event.preventDefault(); });
  dialog.addEventListener("cancel", (event) => { if (running) event.preventDefault(); });
  dialog.addEventListener("click", (event) => {
    if (running && event.target === dialog) event.stopImmediatePropagation();
  }, true);

  function show(html) {
    dialog.classList.add("archive-delete");
    details.innerHTML = html;
    details.hidden = false;
  }

  function clear() {
    details.hidden = true;
    details.replaceChildren();
    announcement.textContent = "";
    dialog.classList.remove("archive-delete");
    cancel.hidden = false;
    confirm.disabled = false;
    busy(confirm, false);
  }

  function groups(rows) {
    const byMachine = new Map();
    for (const row of rows) {
      if (!byMachine.has(row.machine)) byMachine.set(row.machine, []);
      byMachine.get(row.machine).push(row);
    }
    return [...byMachine.values()];
  }

  function space(rows, bulk) {
    const known = rows.filter((row) => Number.isFinite(row.bytes));
    if (!known.length) return bulk ? tx("archdel.spaceUnknownBulk", "预计释放空间未知") : tx("archdel.spaceUnknown", "磁盘占用未知");
    const total = size(known.reduce((sum, row) => sum + row.bytes, 0));
    const estimate = bulk ? tx("archdel.spaceBulk", "预计最多释放 {total}", { total }) : tx("archdel.spaceSingle", "磁盘占用约 {total}", { total });
    const unknown = rows.length - known.length;
    return unknown ? tx("archdel.spaceMoreUnknown", "{est}，另有 {n} 条占用未知", { est: estimate, n: unknown }) : estimate;
  }

  const summary = (left, right) => `<div class="delete-summary"><span>${left}</span><span>${right}</span></div>`;
  const deviceList = (devices, render) =>
    `<dl class="delete-devices">${devices.map((rows) => `<div>${render(rows)}</div>`).join("")}</dl>`;

  function scope(rows, devices, row) {
    const bulk = !row;
    const sep = globalThis.DuomuI18n?.isEn?.() ? ", " : "、";
    return `
      ${bulk ? `<p class="delete-sub">${esc(tx("archdel.scopeBulk", "范围包含所有电脑、所有引擎的已归档会话。"))}</p>` : `<p class="delete-name">${esc(row.name || rows[0].title || rows[0].id)}</p>`}
      ${summary(esc(tx("archdel.sessionCount", "{n} 条会话", { n: rows.length })), esc(space(rows, bulk)))}
      ${deviceList(devices, (items) => {
        const offline = items.every((item) => item.status === "offline");
        const engines = [...new Set(items.map(engine))].join(sep);
        return `<dt>${esc(machine(items[0]))}${offline ? ` <span class="delete-attn">${esc(tx("mach.offline", "离线"))}</span>` : ""}</dt><dd>${esc(engines)} · ${esc(tx("archdel.itemCount", "{n} 条", { n: items.length }))}</dd>`;
      })}
      ${rows.some((item) => item.status === "offline") ? `<p class="delete-sub">${esc(tx("archdel.offlineNote", "离线电脑上的会话将保留，可在电脑上线后重试。"))}</p>` : ""}
      <p class="delete-warning">${esc(bulk ? tx("archdel.warningBulk", "会话记录将从各自电脑的磁盘永久删除，无法恢复。") : tx("archdel.warningSingle", "会话记录将从这台电脑的磁盘永久删除，无法恢复。"))}</p>`;
  }

  function progress(rows, devices, outcomes, successes) {
    const counts = [tx("archdel.handled", "已处理 {done} / {total} 条", { done: outcomes.size, total: rows.length }), tx("archdel.deleted", "已删除 {n} 条", { n: successes.length })];
    announcement.textContent = counts.join(globalThis.DuomuI18n?.isEn?.() ? ", " : "，");
    show(`
      ${summary(esc(counts[0]), esc(counts[1]))}
      <progress aria-label="${esc(tx("archdel.progressAria", "删除进度"))}" max="${rows.length}" value="${outcomes.size}"></progress>
      ${deviceList(devices, (items) => {
        const handled = items.filter((item) => outcomes.has(item.id));
        const failed = handled.filter((item) => outcomes.get(item.id).status !== "deleted").length;
        const status = handled.length ? tx("archdel.deviceDone", "{done} / {total} 条已处理", { done: handled.length, total: items.length }) + (failed ? tx("archdel.deviceFailed", " · {n} 条未删除", { n: failed }) : "") : tx("archdel.waiting", "等待处理");
        return `<dt>${esc(machine(items[0]))}</dt><dd>${esc(status)}</dd>`;
      })}`);
  }

  function failureReason(item, outcome) {
    if (!outcome) return [tx("archdel.failVerify", "结果待核实"), tx("archdel.failVerifyRemedy", "刷新「已归档」查看当前状态。")];
    if (outcome.status === "offline") return [tx("menu.offline", "电脑离线"), tx("archdel.failOfflineRemedy", "电脑上线后，再从「已归档」重试。")];
    if (outcome.status === "occupied") {
      if (item.kind === "agy") return [tx("archdel.failOccupied", "会话被占用"), tx("archdel.failOccupiedAgy", "退出这台电脑上的 Antigravity 和 CLI 后重试。")];
      return [tx("archdel.failOccupied", "会话被占用"), item.kind === "codex" ? tx("archdel.failOccupiedCodex", "关闭占用该会话的 Codex 窗口或进程后重试。") : tx("archdel.failOccupiedOther", "关闭占用该会话的窗口或进程后重试。")];
    }
    return [tx("archdel.failGeneric", "删除失败"), outcome.message || tx("archdel.tryLater", "请稍后重试。")];
  }

  function result(rows, outcomes, successes) {
    const failed = rows.filter((item) => outcomes.get(item.id)?.status !== "deleted");
    const unknown = failed.filter((item) => !outcomes.has(item.id)).length;
    const measured = successes.filter((item) => Number.isFinite(item.bytes));
    const total = size(measured.reduce((sum, item) => sum + item.bytes, 0));
    const freed = measured.length === successes.length ? tx("archdel.freed", "释放约 {total}", { total })
      : measured.length ? tx("archdel.freedKnown", "已知释放约 {total}", { total }) : tx("archdel.freedUnknown", "释放空间未知");
    const released = !globalThis.DuomuI18n?.isEn?.() && measured.length === successes.length ? "已" + freed : freed;
    title.textContent = unknown ? tx("archdel.titleVerify", "删除结果待核实") : failed.length
      ? successes.length ? tx("archdel.titlePartial", "部分归档未能删除") : tx("archdel.titleFailed", "归档未能删除")
      : tx("archdel.titleDone", "归档已删除");
    const failures = failed.length - unknown;
    const notDeleted = [failures ? tx("archdel.notDeleted", "未删除 {n} 条", { n: failures }) : "", unknown ? tx("archdel.unverified", "待核实 {n} 条", { n: unknown }) : ""].filter(Boolean).join(" · ");
    const endPunct = globalThis.DuomuI18n?.isEn?.() ? ". " : "。 ";
    show(`
      ${summary(esc(tx("archdel.deleted", "已删除 {n} 条", { n: successes.length })), esc(failed.length ? notDeleted : freed))}
      ${failed.length ? `<p class="delete-sub">${successes.length ? `${esc(released)}${endPunct}` : ""}${esc(unknown ? tx("archdel.subVerify", "请刷新归档列表核实结果。") : tx("archdel.subStillArchived", "未删除的会话仍在「已归档」。"))}</p>
        <ul class="delete-errors">${failed.map((item) => {
          const [reason, remedy] = failureReason(item, outcomes.get(item.id));
          return `<li><strong>${esc(item.title || item.id)}</strong>
            <div class="delete-meta">${esc(machine(item))} · ${esc(engine(item))} · <span class="delete-attn">${esc(reason)}</span></div>
            <p>${esc(remedy)}</p></li>`;
        }).join("")}</ul>` : `<p class="delete-sub">${esc(tx("archdel.subDone", "会话已从所在电脑的磁盘删除。"))}</p>`}`);
    announcement.textContent = title.textContent;
    return failed.length > 0;
  }

  async function remove(rows, devices, token) {
    const outcomes = new Map();
    const successes = [];
    let rejection;
    running = true;
    progress(rows, devices, outcomes, successes);
    const dismiss = ask({ title: tx("archdel.deletingTitle", "正在删除归档"), ok: tx("archdel.deletingOk", "删除中…") });
    cancel.hidden = true;
    confirm.disabled = true;
    busy(confirm);
    title.tabIndex = -1;
    title.focus();

    try {
      await api("/api/session-lifecycle/delete", { hub: false, body: { token }, progress: (outcome) => {
        outcomes.set(outcome.id, outcome);
        if (outcome.status === "deleted") {
          successes.push(outcome);
          deleted(outcome);
        }
        progress(rows, devices, outcomes, successes);
      }, incomplete: tx("archdel.streamLost", "删除进度连接已中断") });
    } catch (err) {
      if (err.status === 401) {
        dialog.close("");
        await dismiss;
        throw err;
      }
      if (!outcomes.size && err.status >= 400 && err.status < 500) {
        rejection = err.message || tx("archdel.tryLater", "请稍后重试。");
      } else {
        // A lost response can follow a completed deletion. Only acknowledge streamed successes.
        console.warn("reading archive delete outcome", err);
      }
    }
    running = false;
    let hasFailures = false;
    if (rejection) {
      title.textContent = tx("archdel.notStarted", "未开始删除归档");
      announcement.textContent = `${title.textContent}${globalThis.DuomuI18n?.isEn?.() ? ". " : "。"}${rejection}`;
      show(`<p class="delete-sub">${esc(rejection)}</p>`);
    } else {
      hasFailures = result(rows, outcomes, successes);
    }
    busy(confirm, false, hasFailures ? tx("archdel.viewRemaining", "查看剩余归档") : tx("archdel.done", "完成"));
    confirm.disabled = false;
    confirm.focus();
    return (await dismiss) && hasFailures;
  }

  async function plan(row, trigger) {
    const query = row ? "?id=" + encodeURIComponent(row.lifecycle.id) : "";
    const label = trigger?.textContent;
    if (trigger) {
      trigger.disabled = true;
      busy(trigger, true, tx("archdel.reading", "正在读取…"));
    }
    try {
      return await api("/api/session-lifecycle/deletion-plan" + query, { hub: false });
    } finally {
      if (trigger) {
        trigger.disabled = false;
        busy(trigger, false, label);
      }
    }
  }

  return async (row, trigger) => {
    if (active) return;
    active = true;
    try {
      const { token, sessions: rows } = await plan(row, trigger);
      if (!rows.length) return;
      const devices = groups(rows);
      show(scope(rows, devices, row));
      const accepted = ask({ title: row ? tx("archdel.confirmSingle", "删除归档会话？") : tx("archdel.confirmBulk", "删除全部归档？"), ok: row ? tx("archdel.okSingle", "永久删除") : tx("archdel.okBulk", "确认删除"), warn: true });
      cancel.focus();
      if (await accepted) {
        const showRemaining = await remove(rows, devices, token);
        clear();
        if (showRemaining) await remaining();
        focus(null);
      } else if (trigger?.isConnected) trigger.focus();
      else focus(row);
    } catch (err) {
      if (err.status !== 401) throw err;
    } finally {
      running = active = false;
      clear();
    }
  };
};
