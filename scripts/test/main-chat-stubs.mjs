// Stubs for the unified main-chat scroll controller and keyed row renderer,
// shared by the VM-based view tests. They mirror the real module's surface so
// renderSuperMain can run without a browser layout engine.
export function mainChatScrollStub(scroller) {
  let mode = "following-bottom";
  const calls = [];
  return {
    calls,
    start() {},
    reconcileNow() {},
    get mode() { return mode; },
    get navigating() { return mode === "navigating-to-target"; },
    navTargetId: "",
    jumpPinned: false,
    jumpPinId: "",
    userInteracting: false,
    atBottom: () => {
      const s = scroller;
      return !!s?.clientHeight && s.scrollHeight - s.scrollTop - s.clientHeight <= 36;
    },
    beginNavigation() { mode = "navigating-to-target"; calls.push(["beginNavigation"]); return { cancelled: false }; },
    cancelNavigation() { mode = "following-bottom"; calls.push(["cancelNavigation"]); },
    valid: () => true,
    async scrollToTarget() { return { cancelled: false }; },
    land(token, landing) {
      mode = landing && landing.mode === "bottom" ? "following-bottom" : "reading-anchored";
      calls.push(["land", landing?.mode]);
      return true;
    },
    handleRender() {},
    followBottom() { mode = "following-bottom"; calls.push(["followBottom"]); },
    settle() { mode = "reading-anchored"; calls.push(["settle"]); },
    requestReveal() { calls.push(["requestReveal"]); },
    adjustBy(delta) { calls.push(["adjustBy", delta]); },
    landSnapshot(snap) { calls.push(["landSnapshot", snap]); },
    adjustBy(delta) { calls.push(["adjustBy", delta]); },
    captureSnapshot() {
      calls.push(["captureSnapshot"]);
      const s = scroller;
      if (!s) return null;
      return { atBottom: s.scrollHeight - s.scrollTop - s.clientHeight <= 36, anchorId: "", anchorOffset: 0 };
    },
    restoreSnapshot(snap) { calls.push(["restoreSnapshot", snap]); },
    addFrameListener() { return () => {}; },
    targetTopFor: () => 0,
  };
}

// Minimal keyed-row renderer that behaves like the DOM one for VM string tests.
export function rowRendererStub() {
  return {
    chatRowKeys: {
      hello: "hello", unread: "unread-sep", needs: "needs", routerError: "router-error",
      pagerOlder: "pager:older", pagerNewer: "pager:newer",
      msg: (id) => "msg:" + id, evt: (id) => "evt:" + id,
      pending: (c) => "local:" + c, sepBefore: (id) => "sep:before:" + id,
      ptSeg: (t, id) => "ptseg:" + t + ":" + id,
    },
    computeTopicDecorations: () => new Map(),
    // The VM thread boxes record innerHTML; concatenate row markup in order.
    patchThreadRows(box, rows) {
      box.innerHTML = rows.map((r) => r.html).join("");
      return new Set(rows.map((r) => r.key));
    },
  };
}

// Merge the new controller/row stubs into a VM test's shared mock object.
export function withMainChatStubs(shared = {}, scroller) {
  return {
    olderPagerHTML: () => "",
    newerPagerHTML: () => "",
    syncTopicDecor() {},
    ...rowRendererStub(),
    mainChatScroll: mainChatScrollStub(scroller),
    ...shared,
  };
}
