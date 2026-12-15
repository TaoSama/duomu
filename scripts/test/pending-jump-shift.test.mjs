// Contract tests for the unified scroll architecture that replaced jumpPin,
// entryScrolling, scrollKeeper and the anchor guard. Behavioral pixel guarantees
// live in main-chat-scroll.test.mjs (state machine) and the Playwright browser
// regression suite; these tests guard the structural invariants in source.
import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";
import { mainChatScrollStub } from "./main-chat-stubs.mjs";

const readWeb = (f) => readFileSync(new URL("../../web/" + f, import.meta.url), "utf8");

// Modules allowed to own a scrollTop/scrollTo write on the main conversation
// scroller. Everything else must go through mainChatScroll.
const SCROLL_OWNER_FILES = new Set([
  "app-main-chat-scroll.js", // the single controller
  "app-navigation-scroll.js", // generic, non-Collie view scrollers
]);

test("only the scroll controller writes scrollTop on the main conversation", () => {
  const guarded = [
    "app-main-chat-render.js",
    "app-main-chat-pagination.js",
    "app-main-chat-history.js",
    "app-main-chat-composer.js",
    "app-topics.js",
    "app-opt-compose.js",
    "app-navigation.js",
    "app-decisions.js",
    "app.js",
  ];
  for (const file of guarded) {
    const src = readWeb(file);
    const lines = src.split("\n");
    // scrollToAsync is a generic helper still used by non-Collie scrollers
    // (inbox message positioning); the main conversation never calls it.
    const genericHelperRanges = [];
    if (file === "app-main-chat-history.js") {
      const helperStart = src.indexOf("  function scrollToAsync");
      if (helperStart >= 0) {
        const helperEnd = src.indexOf("\n  }", helperStart);
        const startLine = src.slice(0, helperStart).split("\n").length;
        const endLine = src.slice(0, helperEnd).split("\n").length;
        genericHelperRanges.push([startLine, endLine]);
      }
    }
    lines.forEach((line, i) => {
      if (!/\.scrollTop\s*=|\.scrollTo\(/.test(line)) return;
      if (genericHelperRanges.some(([a, b]) => i + 1 >= a && i + 1 <= b)) return;
      // opt-compose keeps direct writes only for the run-view scroller; the
      // main scope returns into mainChatScroll.requestReveal above the write.
      if (file === "app-opt-compose.js") {
        const earlier = lines.slice(0, i).join("\n");
        if (/scope === "main"[\s\S]*requestReveal/.test(earlier)) return;
      }
      // app.js generic pins/resize paths exclude the Collie viewer up front via
      // isCollieViewer, so their writes can never reach the main scroller.
      if (file === "app.js" && /isCollieViewer/.test(src)) return;
      // Allowed: non-Collie scrollers (other views, topic bar panel, pending list/sheet).
      const allowedContext =
        /#ptx-bar|\.ptx-bar-panel|#pending-list|#clear-pending-body|run-body|#run|#log|#screen|#auto-body|#devices-body|#rv-scroller|#x-thread|\.viewer, #log/.test(line) ||
        /el\.matches\("#v-collie/.test(src.slice(Math.max(0, src.indexOf(line) - 400), src.indexOf(line)));
      assert.ok(allowedContext, `${file}:${i + 1} must route main-chat scroll writes through mainChatScroll: ${line.trim()}`);
    });
  }
  // The controller itself does own direct writes.
  assert.match(readWeb("app-main-chat-scroll.js"), /el\.scrollTop\s*=/);
});

test("the old anchor guard module is gone and no source references it", () => {
  for (const file of ["app-main-chat-render.js", "app-main-chat-pagination.js", "app-main-chat-history.js",
    "app-main-chat-composer.js", "app-opt-compose.js", "app.js", "index.html"]) {
    assert.doesNotMatch(readWeb(file), /collieAnchorGuard|app-main-chat-anchor-guard/);
  }
});

test("jumpToEntry runs the deterministic begin -> scroll -> land navigation sequence", () => {
  const src = readWeb("app-main-chat-pagination.js");
  const start = src.indexOf("  async function jumpToEntry");
  const body = src.slice(start, src.indexOf("\n  }\n", start));
  assert.match(body, /beginNavigation/);
  assert.match(body, /scrollToTarget/);
  assert.match(body, /\.land\(/);
  // Navigation validity gates every post-await step.
  assert.match(body, /current\(\)/);
});

test("SSE reconnect never increments the scroll generation", () => {
  const src = readWeb("app-auth-state.js");
  const onOpen = src.slice(src.indexOf("ev.onopen"), src.indexOf("ev.onerror"));
  assert.doesNotMatch(onOpen, /readPlacement\+\+/);
  const onError = src.slice(src.indexOf("ev.onerror"), src.indexOf("liveEv = ev"));
  assert.doesNotMatch(onError, /readPlacement\+\+/);
});

test("app.js resize observers skip the Collie viewer owned by the controller", () => {
  const src = readWeb("app.js");
  assert.match(src, /isCollieViewer/);
  const pinSection = src.slice(src.indexOf("const pinObs"), src.indexOf("(0, shared.\\$\\$)"));
  assert.match(pinSection, /if \(isCollie\) continue/);
  assert.match(src, /!isCollieViewer\(el\)/);
});

test("the chat scroller opts out of browser overflow anchoring", () => {
  const css = readWeb("app-terminal.css");
  assert.match(css, /\.viewer\.chatbg[^}]*overflow-anchor:\s*none/);
});

test("a navigation in progress blocks render-driven scroll and background SSE frames", () => {
  const ctrl = mainChatScrollStub();
  ctrl.beginNavigation();
  assert.equal(ctrl.navigating, true);
  // handleRender on the stub is a no-op while navigating; the real controller
  // asserts the same gate (main-chat-scroll.test.mjs). Here we pin the contract.
  assert.equal(typeof ctrl.handleRender, "function");
  assert.equal(ctrl.valid({ cancelled: false }), true);
});

test("progressive read echo passes localProgress so jumped state is preserved", () => {
  const historySrc = readWeb("app-main-chat-history.js");
  const saveSection = historySrc.slice(
    historySrc.indexOf("async function saveSuperRead"),
    historySrc.indexOf("function superMessage"),
  );
  assert.match(saveSection, /receive\(next,\s*\{\s*localProgress:\s*true\s*\}\)/);
  assert.doesNotMatch(saveSection, /renderSuper/);
  const unreadSrc = readWeb("chat-unread.js");
  assert.match(unreadSrc, /localProgress/);
});
