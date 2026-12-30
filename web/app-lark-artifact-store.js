/* Feishu artifact reader state machine: tab lifecycle, generation/epoch
 * invalidation and the external-artifact enable gate. Pure apart from the
 * injected request sink; loaded after app-lark-artifact-core.js. */
(() => {
  "use strict";
  const C = globalThis.duomuLarkCore;
  if (!C) return;
  const { taskTabKey, messageTabKey, linkTabKey, childTabKey, firstCell, anchorFromShareURL } = C;

  function createStore(deps = {}) {
    const request = deps.request; // async (body, {signal}) => response JSON
    const now = deps.now || (() => Date.now());
    const tabs = new Map();      // key -> committed tab (body retained only here)
    const order = [];            // tab keys in open order
    const children = new Map(); // childKey -> child response (from parent docs)
    const inflight = new Map();  // key -> epoch token
    let generation = 0;          // bumped on close-all / disable / reset
    let activeKey = null;
    let visible = false;
    let enabled = true;
    let error = null;            // failed request metadata only; never a response body
    const listeners = new Set();

    function snapshot() {
      return {
        visible, enabled, activeKey, error, generation,
        keys: order.slice(),
        tabs: [...order].map((k) => tabs.get(k)).filter(Boolean),
        childKeys: [...children.keys()],
      };
    }
    function emit() { const s = snapshot(); listeners.forEach((fn) => fn(s)); }
    function subscribe(fn) { listeners.add(fn); return () => listeners.delete(fn); }

    function isStale(key, gen, token) {
      return gen !== generation || inflight.get(key) !== token || !enabled;
    }
    function bumpKey(key) {
      const previous = inflight.get(key);
      previous?.controller.abort();
      const token = { n: (previous?.n || 0) + 1, controller: new AbortController() };
      inflight.set(key, token);
      return token;
    }

    function tabFromResponse(key, res, meta = {}) {
      const existing = tabs.get(key);
      const isChild = !!res?.parent;
      const parentKey = meta.parentKey || (isChild ? taskTabKey(res.parent.artifact, res.parent.share) : null);
      // Preserve the share anchor even if the hub omits location fields: the
      // share URL itself carries range=<cell> or #<block>.
      const anchorURL = res.url || meta.shareMeta?.url || meta.source?.url || "";
      const anchor = anchorFromShareURL(anchorURL);
      const range = res.location?.requested_range || res.location?.actual_range;
      const cell = existing?.cell || firstCell(range) || anchor.cell || null;
      const blockId = res.location?.block_id || anchor.blockId || existing?.blockId || "";
      return {
        key,
        kind: res.kind || meta.kind || "",
        format: res.format || (res.content != null ? "xml" : ""),
        title: res.title || meta.title || (res.format === "xml" ? C.docTitle?.(res.content) : "") || res.location?.sheet_title || "",
        response: res,
        source: meta.source || existing?.source || null,
        shareMeta: meta.shareMeta || existing?.shareMeta || null,
        parentKey,
        childKeys: existing?.childKeys || [],
        scrollY: existing?.scrollY || 0,
        scrollX: existing?.scrollX || 0,
        gridY: existing?.gridY || 0,
        cell,
        blockId,
        // Arm the one-shot block reveal from the location or the share anchor.
        pendingBlock: existing?.pendingBlock || blockId || null,
        createdAt: existing?.createdAt || now(),
      };
    }

    async function open(req) {
      if (!enabled) return null;
      const { key, body, source, shareMeta, title, kind } = req;
      // Reopening a committed tab just activates it; keep its view state.
      if (tabs.has(key)) { activeKey = key; visible = true; error = null; emit(); return tabs.get(key); }
      const gen = generation;
      const token = bumpKey(key);
      error = null;
      visible = true;
      activeKey = key;
      emit();
      let res;
      try {
        res = await request(body, { signal: token.controller.signal });
      } catch (err) {
        if (isStale(key, gen, token)) return null;
        inflight.delete(key);
        // Failure never commits a tab or body.
        const pa = err?.data?.permission_apply && typeof err.data.permission_apply === "object"
          ? err.data.permission_apply : null;
        error = {
          key,
          status: err?.status || 0,
          code: err?.code || "",
          message: err?.message || "read-failed",
          request: req,
          permissionApply: pa,
          permForm: {
            perm: pa?.applied?.perm === "edit" ? "edit" : "view",
            remark: "",
            submitting: false,
            reapplying: false,
            error: "",
          },
        };
        if (activeKey === key) activeKey = order[order.length - 1] || null;
        emit();
        return null;
      }
      if (isStale(key, gen, token)) return null; // late response after close/disable
      inflight.delete(key);
      if (!res || typeof res !== "object" || typeof res.content !== "string") {
        error = { key, status: 502, message: "bad-response", request: req };
        emit();
        return null;
      }
      const tab = tabFromResponse(key, res, { source, shareMeta, title, kind });
      tab.request = req; // re-read with another worksheet (openSheet)
      tabs.set(key, tab);
      if (!order.includes(key)) order.push(key);
      // A late background load must not steal the active tab after the user
      // switched away; the commit still lands in its own tab.
      if (activeKey === key || activeKey == null) activeKey = key;
      error = null;
      // Cache embedded children; they are only reachable from this doc response.
      for (const child of res.embedded_sheets || []) {
        const ck = childTabKey(child);
        children.set(ck, child);
        if (!tab.childKeys.includes(ck)) tab.childKeys.push(ck);
      }
      emit();
      return tab;
    }

    const openTask = (p) => open({
      key: taskTabKey(p.artifact, p.share),
      body: { task: p.task, artifact: p.artifact, share: p.share },
      source: { kind: "task", task: p.task, artifact: p.artifact, share: p.share },
      shareMeta: p.shareMeta || null, title: p.title, kind: "sheet",
    });
    const openMessage = (p) => open({
      key: messageTabKey(p.conv, p.messageId, p.url),
      body: { conv: p.conv, message_id: p.messageId, url: p.url, archive_proof: p.archiveProof || undefined,
        ...(p.lang && { lang: p.lang }) },
      source: { kind: "message", conv: p.conv, messageId: p.messageId, url: p.url },
      shareMeta: p.shareMeta || null,
      title: p.title || "",
    });

    // A Feishu link in a chat message: the hub checks it against the Duomu
    // entry, or takes it from an agent session it cannot see into.
    const openLink = (p) => {
      const scope = p.entry ? { entry: p.entry } : { session: p.session };
      return open({
        key: linkTabKey(p.entry ? "e:" + p.entry : "s:" + p.session, p.url),
        body: { ...scope, url: p.url },
        source: { kind: "link", ...scope, url: p.url },
        shareMeta: null, title: p.title, kind: p.kind,
      });
    };

    // Another worksheet of the open workbook, read through the same source,
    // takes the current tab's place in the tab strip.
    async function openSheet(sheetId) {
      const tab = current();
      const base = tab?.request;
      if (!base || !sheetId) return null;
      const baseKey = base.baseKey || base.key;
      const next = await open({ ...base, baseKey, key: `${baseKey}\u001fsheet\u001f${sheetId}`,
        body: { ...base.body, sheet: sheetId }, title: "" });
      if (!next || next.key === tab.key || !tabs.has(tab.key)) return next;
      const at = order.indexOf(tab.key), moved = order.indexOf(next.key);
      if (at >= 0 && moved >= 0) { order.splice(moved, 1); order.splice(at, 0, next.key); }
      const stillHere = activeKey === tab.key || activeKey === next.key;
      closeTab(tab.key);
      // The reader moved to another tab while this worksheet loaded: stay there.
      if (stillHere) {
        activeKey = next.key;
        visible = true;
      }
      emit();
      return next;
    }

    function openChild(key) {
      const child = children.get(key);
      if (!child || !enabled) return null;
      if (tabs.has(key)) { switchTo(key); return tabs.get(key); }
      const owner = [...tabs.values()].find((tab) => tab.childKeys?.includes(key));
      const tab = tabFromResponse(key, child, { source: null, parentKey: owner?.key });
      tabs.set(key, tab);
      if (!order.includes(key)) order.push(key);
      activeKey = key;
      visible = true;
      error = null;
      emit();
      return tab;
    }

    function switchTo(key) {
      if (!tabs.has(key) || activeKey === key) return;
      persistActive();
      activeKey = key;
      error = null;
      emit();
    }
    function persistActive() {
      const tab = tabs.get(activeKey);
      if (tab && deps.readView) Object.assign(tab, deps.readView());
    }
    function rememberView(patch) {
      const tab = tabs.get(activeKey);
      if (!tab) return;
      Object.assign(tab, patch);
    }
    function selectCell(cell) { const tab = tabs.get(activeKey); if (tab) tab.cell = cell; }

    function backToParent(childKey) {
      const child = tabs.get(childKey);
      const parentKey = child?.parentKey;
      if (!parentKey || !tabs.has(parentKey)) return false;
      persistActive();
      activeKey = parentKey;
      const parent = tabs.get(parentKey);
      const block = child.response?.parent?.block_id || child.response?.location?.block_id || "";
      parent.pendingBlock = block || parent.pendingBlock;
      emit();
      return true;
    }

    function closeTab(key) {
      const wasActive = activeKey === key;
      const closed = tabs.get(key);
      bumpKey(key); // abort and invalidate any in-flight response for this tab
      tabs.delete(key);
      inflight.delete(key);
      const referenced = new Set([...tabs.values()].flatMap((tab) => tab.childKeys));
      for (const childKey of closed?.childKeys || []) {
        if (!referenced.has(childKey)) children.delete(childKey);
      }
      const idx = order.indexOf(key);
      if (idx >= 0) order.splice(idx, 1);
      if (wasActive) {
        activeKey = order[Math.max(0, idx - 1)] || null;
        if (!activeKey) visible = false;
      }
      if (error?.key === key) error = null;
      emit();
      return activeKey;
    }

    function closeReader() {
      generation++; // every late response is discarded
      for (const token of inflight.values()) token.controller.abort();
      tabs.clear(); order.length = 0; children.clear();
      inflight.clear(); activeKey = null; visible = false; error = null;
      emit();
    }
    function disable() {
      enabled = false;
      closeReader();
    }
    function enable() { enabled = true; emit(); }
    function isEnabled() { return enabled; }

    function setPermDraft(patch) {
      if (!error || !error.permForm || !patch) return;
      if (patch.perm === "view" || patch.perm === "edit") error.permForm.perm = patch.perm;
      if (typeof patch.remark === "string") error.permForm.remark = patch.remark;
    }
    function setPermState(patch) {
      if (!error || !error.permForm || !patch) return;
      if (typeof patch.submitting === "boolean") error.permForm.submitting = patch.submitting;
      if (typeof patch.reapplying === "boolean") error.permForm.reapplying = patch.reapplying;
      if (typeof patch.error === "string") error.permForm.error = patch.error;
      if (patch.perm === "view" || patch.perm === "edit") error.permForm.perm = patch.perm;
      if (typeof patch.remark === "string") error.permForm.remark = patch.remark;
      if (patch.applied) {
        error.permissionApply = { ...(error.permissionApply || { supported: true }), applied: patch.applied };
        error.permForm.submitting = false;
        error.permForm.reapplying = false;
        error.permForm.error = "";
        error.permForm.perm = patch.applied.perm === "edit" ? "edit" : "view";
      }
      emit();
    }

    function current() { return tabs.get(activeKey) || null; }

    return {
      open,
      subscribe, snapshot, openTask, openMessage, openLink, openChild, openSheet, switchTo, closeTab,
      closeReader, disable, enable, isEnabled,
      rememberView, selectCell, backToParent, setPermDraft, setPermState,
      current, tabs, order, children,
    };
  }

  C.createStore = createStore;
  globalThis.duomuLarkCore = C;
  if (typeof module !== "undefined" && module.exports) module.exports = C;
})();
