// Row actions and touch gestures for the inbox list.
(() => {
  const UNDO_MS = 5000;
  const tx = (k, zh, vars) => globalThis.DuomuI18n?.t(k, vars, zh) ?? (vars ? String(zh).replace(/\{(\w+)\}/g, (_, n) => vars[n] ?? "") : zh);
  const SLOP = 10, HORIZONTAL_BIAS = 1.4, EDGE = 20;
  const SWIPE_MIN = 72, SWIPE_MAX = 96, SWIPE_FRACTION = .2;
  const position = (c) => ({ last_at: c.last_at, unread: c.unread || 0, app_unread: c.app_unread || 0 });
  const samePosition = (c, p) => c.last_at === p.last_at && (c.unread || 0) === p.unread && (c.app_unread || 0) === p.app_unread;
  const asRead = (c) => ({ ...c, unread: 0, at_me: false });

  function bind(root, {
    data, api, draw, commit, toast, active,
    row: rowSelector = ".inbox-row", rowID = (row) => row.dataset.conv, search = "[data-inbox-search]", canPin = true, saveRead, readBackLabel,
  }) {
    const pins = new Map(), reads = new Map(), seenReads = new Map();
    let pendingReadAll = null;
    let seenRetry;
    const conversation = (id) => data()?.convs.find((c) => c.id === id);
    function cancelRead(id) {
      const pending = reads.get(id);
      if (!pending) return;
      clearTimeout(pending.timer);
      reads.delete(id);
      pending.close();
    }

    function cancelReadAll({ runCommit = false } = {}) {
      const batch = pendingReadAll;
      if (!batch) return;
      pendingReadAll = null;
      clearTimeout(batch.timer);
      batch.close?.();
      if (runCommit) void batch.commit();
      else draw();
    }

    function pendingRead(c) {
      const pending = reads.get(c.id);
      if (pending && !samePosition(c, pending.pos)) {
        cancelRead(c.id);
        return null;
      }
      if (pending) return pending;
      if (pendingReadAll?.positions.has(c.id)) {
        const pos = pendingReadAll.positions.get(c.id);
        if (samePosition(c, pos)) return pendingReadAll;
      }
      return null;
    }

    function present(r) {
      if (!r?.convs || (!pins.size && !reads.size && !seenReads.size && !pendingReadAll)) return r;
      return { ...r, convs: r.convs.map((c) => {
        if (pins.has(c.id)) c = { ...c, pinned: pins.get(c.id) };
        const seen = seenReads.get(c.id);
        if (seen?.confirmed) c = seen.apply(c);
        return pendingRead(c) ? asRead(c) : c;
      }) };
    }

    function queueReadAll(convs, commitFn, { getText, onUndo } = {}) {
      if (!Array.isArray(convs) || !convs.length) return;
      if (pendingReadAll) cancelReadAll({ runCommit: true });
      const positions = new Map();
      for (const c of convs) {
        cancelRead(c.id);
        positions.set(c.id, position(c));
      }
      const batch = {
        positions,
        timer: 0,
        close: null,
        commit: async () => {
          const activeIds = [];
          const activePositions = {};
          for (const [id, pos] of positions) {
            const latest = conversation(id);
            if (latest && !samePosition(latest, pos)) continue;
            activeIds.push(id);
            activePositions[id] = pos;
          }
          try {
            if (activeIds.length) {
              await commitFn({ ids: activeIds, if_current_by_id: activePositions });
            }
          } finally {
            draw();
          }
        },
      };
      batch.timer = setTimeout(() => {
        if (pendingReadAll !== batch) return;
        pendingReadAll = null;
        batch.close?.();
        void batch.commit();
      }, UNDO_MS);
      const text = typeof getText === "function" ? getText() : tx("inbox.readAllDone", "{n} 个会话已读", { n: convs.length });
      batch.close = toast(text, "", {
        ms: UNDO_MS,
        getText: typeof getText === "function" ? getText : undefined,
        action: {
          label: tx("common.undo", "撤销"),
          getLabel: () => tx("common.undo", "撤销"),
          onClick: () => {
            if (pendingReadAll !== batch) return;
            pendingReadAll = null;
            clearTimeout(batch.timer);
            onUndo?.();
            draw();
          },
        },
      });
      pendingReadAll = batch;
      draw();
    }
    if (typeof addEventListener === "function") {
      addEventListener("pagehide", () => { if (pendingReadAll) cancelReadAll({ runCommit: true }); });
    }

    function forOpen(c) {
      const seen = c && seenReads.get(c.id);
      return seen ? seen.apply(c) : c;
    }

    async function seen(id, retry = false) {
      if (seenReads.has(id)) return;
      seenRetry = null;
      const before = conversation(id), pos = before && position(before);
      const apply = (current) => pos?.unread && samePosition(current, pos) ? asRead(current) : current;
      const pending = { apply, confirmed: false };
      seenReads.set(id, pending);
      try {
        if (retry) {
          await api("/api/inbox/read", { body: { ids: [id], if_current: pos } });
        } else {
          const { conv } = await api("/api/inbox/conv", { body: { id, seen: true } });
          if (!pos?.unread || conv?.id !== id || conv.unread || conv.last_at !== pos.last_at) return;
        }
        // A poll can still be in flight with the pre-read snapshot.
        pending.confirmed = true;
        draw(true);
        await commit(id, apply);
      } catch (err) {
        console.debug("Inbox read:", err.message);
        if (!retry && pos?.unread && active() === id && (!err.status || err.status >= 500)) seenRetry = { id, pos };
      } finally {
        seenReads.delete(id);
      }
    }

    function retrySeen(id) {
      const retry = seenRetry;
      seenRetry = null;
      const c = conversation(id);
      if (retry?.id === id && c && samePosition(c, retry.pos)) return seen(id, true);
    }

    async function pin(c, pinned, undo = true) {
      if (pins.has(c.id)) return;
      pins.set(c.id, pinned);
      draw();
      try {
        const saved = await api("/api/inbox/pin", { body: { id: c.id, pinned } });
        await commit(c.id, (current) => ({ ...current, pinned: saved.pinned }));
        if (undo) {
          toast(pinned ? tx("common.pinned", "已置顶") : tx("common.unpinned", "已取消置顶"), "", {
            ms: UNDO_MS, action: { label: tx("common.undo", "撤销"), onClick: () => pin(c, !pinned, false) },
          });
        }
      } catch (err) {
        toast(err.message, "attn");
      } finally {
        pins.delete(c.id);
        draw();
      }
    }

    function read(c) {
      const current = conversation(c.id), pos = position(c);
      if (!current || pendingRead(current) || !c.unread || !samePosition(current, pos)) return;
      const timer = setTimeout(async () => {
        try {
          if (saveRead) await saveRead(c);
          else {
            await api("/api/inbox/read", { body: { ids: [c.id], if_current: pos } });
            await commit(c.id, (current) => samePosition(current, pos) ? asRead(current) : current);
          }
        } catch (err) {
          if (reads.get(c.id) === pending) toast(err.message, "attn");
        } finally {
          if (reads.get(c.id) === pending) cancelRead(c.id);
          draw();
        }
      }, UNDO_MS);
      const rawSync = readBackLabel ? readBackLabel(c) : (c.kind === "doc" ? data()?.doc_read_back : data()?.read_back?.[c.ext]) && (globalThis.DuomuI18n?.localizeExtLabel?.(c.ext, c.label) || c.label);
      const sync = typeof rawSync === "string" ? rawSync.trim() : rawSync;
      const close = toast(sync ? tx("inbox.markedReadSync", "已标为已读 · 将同步{ch}", { ch: rawSync }) : tx("inbox.markedRead", "已标为已读"), "", {
        ms: UNDO_MS,
        getText: () => {
          const curRaw = readBackLabel ? readBackLabel(c) : (c.kind === "doc" ? data()?.doc_read_back : data()?.read_back?.[c.ext]) && (globalThis.DuomuI18n?.localizeExtLabel?.(c.ext, c.label) || c.label);
          const curSync = typeof curRaw === "string" ? curRaw.trim() : curRaw;
          return curSync ? tx("inbox.markedReadSync", "已标为已读 · 将同步{ch}", { ch: curRaw }) : tx("inbox.markedRead", "已标为已读");
        },
        action: {
          label: tx("common.undo", "撤销"),
          getLabel: () => tx("common.undo", "撤销"),
          onClick: () => {
            if (reads.get(c.id) === pending) cancelRead(c.id);
            draw();
          },
        },
      });
      const pending = { pos, timer, close };
      reads.set(c.id, pending);
      draw();
    }

    function act(id, action, snapshot = conversation(id)) {
      if (!snapshot) return;
      if (action === "pin") void pin(snapshot, !snapshot.pinned);
      else read(snapshot);
    }

    let touch = null, swallowClick = false;
    root.addEventListener("pointerdown", (e) => {
      if (!e.isPrimary) return;
      swallowClick = false;
      if (e.pointerType !== "touch" || e.clientX < EDGE || e.clientX > innerWidth - EDGE) return;
      const row = e.target.closest(rowSelector);
      if (!row || e.target.closest("[data-inbox-row-act]")) return;
      const conv = conversation(rowID(row));
      if (!conv) return;
      touch = { row, item: row.parentElement, conv, id: e.pointerId, x: e.clientX, y: e.clientY, dragging: false };
    });

    root.addEventListener("pointermove", (e) => {
      if (touch?.id !== e.pointerId) return;
      const dx = e.clientX - touch.x, dy = e.clientY - touch.y;
      if (!touch.dragging) {
        if (Math.abs(dy) >= SLOP && Math.abs(dy) >= Math.abs(dx)) { touch = null; return; }
        if (Math.abs(dx) < SLOP || Math.abs(dx) < HORIZONTAL_BIAS * Math.abs(dy)) return;
        if (!canPin && (dx < 0 || !touch.conv.unread)) { touch = null; return; }
        touch.dragging = true;
        touch.row.setPointerCapture(e.pointerId);
        root.querySelector(search + ":focus")?.blur();
      }
      const c = conversation(touch.conv.id);
      const maxRight = c && !pendingRead(c) && touch.conv.unread ? SWIPE_MAX : 0;
      touch.item.classList.add("dragging");
      touch.item.style.setProperty("--inbox-swipe-x", Math.max(canPin ? -SWIPE_MAX : 0, Math.min(maxRight, dx)) + "px");
    });

    function finish(e) {
      if (touch?.id !== e.pointerId) return;
      const { row, item, conv, x, dragging } = touch;
      touch = null;
      if (!dragging) return;
      item.classList.remove("dragging");
      item.style.removeProperty("--inbox-swipe-x");
      swallowClick = true;
      const dx = e.clientX - x;
      const threshold = Math.max(SWIPE_MIN, Math.min(SWIPE_MAX, row.offsetWidth * SWIPE_FRACTION));
      if (e.type === "pointerup" && (dx >= threshold || canPin && dx <= -threshold)) act(conv.id, dx < 0 ? "pin" : "read", conv);
      draw();
    }
    root.addEventListener("pointerup", finish);
    root.addEventListener("pointercancel", finish);
    root.addEventListener("lostpointercapture", (e) => {
      // Implicit capture moves from the hit element to the row during a drag.
      if (e.target === touch?.row) finish(e);
    });
    root.addEventListener("click", (e) => {
      if (!swallowClick || !e.detail) return;
      swallowClick = false;
      e.stopImmediatePropagation();
      e.preventDefault();
    }, true);

    return { present, act, cancelRead, queueReadAll, cancelReadAll, seen, forOpen, retrySeen, tracking: () => !!touch?.row.isConnected };
  }

  window.duomuInboxList = { bind };
})();
