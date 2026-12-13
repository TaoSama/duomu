import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

// The wide-reader link must navigate the single installed-app window instead
// of stacking standalone windows; ordinary browser tabs keep target="_blank".
function loadControls({ standaloneMedia = false, iosStandalone = false } = {}) {
  const docListeners = [];
  const location = { hash: "" };
  const shared = {
    $(selector) {
      return { selector, hidden: false, classList: { toggle() {} }, addEventListener() {} };
    },
    dragGrip() {},
    followHash(hash) { location.hash = hash; },
  };
  const context = vm.createContext({
    collieApp: {
      register: (fn) => {
        const module = fn(shared);
        module.next();
        module.next();
      },
    },
    document: { addEventListener: (type, handler) => docListeners.push({ type, handler }) },
    addEventListener() {},
    location,
    navigator: { standalone: iosStandalone || undefined },
    matchMedia: (query) => ({ matches: standaloneMedia && query.includes("standalone") }),
    collieHTMLSelection: { bindSwipe() {} },
  });
  vm.runInContext(
    readFileSync(new URL("../../web/app-file-preview-controls.js", import.meta.url), "utf8"),
    context,
  );
  const click = docListeners.filter(({ type }) => type === "click").map(({ handler }) => handler);
  return { click, location };
}

function wideClick(handler, {
  button = 0,
  defaultPrevented = false,
  href = "#/file?path=%7E%2Fa.md",
  metaKey = false,
  ctrlKey = false,
  shiftKey = false,
  altKey = false,
} = {}) {
  const event = {
    button, defaultPrevented, metaKey, ctrlKey, shiftKey, altKey,
    prevented: 0,
    preventDefault() { this.prevented += 1; this.defaultPrevented = true; },
    target: {
      closest(selector) {
        return selector === "#fv-wide"
          ? { getAttribute: (name) => (name === "href" ? href : null) }
          : null;
      },
    },
  };
  handler(event);
  return event;
}

const HASH_HREF = "#/file?path=%7E%2Fa.md";
const ABSOLUTE_HREF = "https://example.invalid/owner/repo/pulls/1";

test("standalone display mode opens the wide reader in the same window", () => {
  const { click, location } = loadControls({ standaloneMedia: true });
  const event = wideClick(click.at(-1));
  assert.equal(event.prevented, 1, "the target=_blank navigation must be cancelled");
  assert.equal(location.hash, HASH_HREF);
});

test("iOS standalone navigator flag opens the wide reader in the same window", () => {
  const { click, location } = loadControls({ iosStandalone: true });
  const event = wideClick(click.at(-1));
  assert.equal(event.prevented, 1);
  assert.equal(location.hash, HASH_HREF);
});

test("a normal browser tab leaves the new-tab link untouched", () => {
  const { click, location } = loadControls();
  const event = wideClick(click.at(-1));
  assert.equal(event.prevented, 0);
  assert.equal(location.hash, "");
});

test("standalone keeps absolute links such as a delivery PR opening in a new window", () => {
  const { click, location } = loadControls({ standaloneMedia: true });
  const event = wideClick(click.at(-1), { href: ABSOLUTE_HREF });
  assert.equal(event.prevented, 0, "absolute URLs must keep their native target=_blank navigation");
  assert.equal(location.hash, "", "an external URL must never be written into location.hash");
});

test("modifier-clicked hash routes keep native new-window behavior even in standalone", () => {
  const { click, location } = loadControls({ standaloneMedia: true });
  for (const modifier of ["metaKey", "ctrlKey", "shiftKey", "altKey"]) {
    const event = wideClick(click.at(-1), { [modifier]: true });
    assert.equal(event.prevented, 0, `${modifier} click must not be captured for in-place navigation`);
  }
  assert.equal(location.hash, "");
});

test("standalone interception ignores non-primary clicks and already handled events", () => {
  const { click, location } = loadControls({ standaloneMedia: true });
  assert.equal(wideClick(click.at(-1), { button: 1 }).prevented, 0);
  assert.equal(wideClick(click.at(-1), { defaultPrevented: true }).prevented, 0);
  assert.equal(location.hash, "");
});

test("clicks outside the wide reader link are ignored", () => {
  const { click, location } = loadControls({ standaloneMedia: true });
  const event = {
    button: 0, defaultPrevented: false, prevented: 0,
    preventDefault() { this.prevented += 1; },
    target: { closest: () => null },
  };
  click.at(-1)(event);
  assert.equal(event.prevented, 0);
  assert.equal(location.hash, "");
});

test("the manifest reuses an existing installed-app window on launch", () => {
  const manifest = JSON.parse(readFileSync(new URL("../../web/manifest.webmanifest", import.meta.url), "utf8"));
  assert.equal(manifest.display, "standalone");
  assert.deepEqual(manifest.launch_handler.client_mode, ["navigate-existing", "auto"]);
});

test("the wide-reader label is mode-neutral after in-place navigation landed", () => {
  const i18n = readFileSync(new URL("../../web/i18n-reader.js", import.meta.url), "utf8");
  const shell = readFileSync(new URL("../../web/shell-views.js", import.meta.url), "utf8");
  const rendering = readFileSync(new URL("../../web/app-file-preview-rendering.js", import.meta.url), "utf8");
  const openWideLine = i18n.split("\n").find((line) => line.includes('"reader.openWide"'));
  const wideAnchorLine = shell.split("\n").find((line) => line.includes('id="fv-wide"'));
  const wideTitleLine = rendering.split("\n").find((line) => line.includes("wideTitle ="));
  for (const [label, line] of [["i18n", openWideLine], ["shell", wideAnchorLine], ["rendering", wideTitleLine]]) {
    assert.ok(line, `${label} wide-reader line must exist`);
    assert.ok(!line.includes("新标签"), `${label} label must not promise a new tab: ${line.trim()}`);
    assert.ok(!/new tab/i.test(line), `${label} label must not promise a new tab: ${line.trim()}`);
  }
  assert.match(openWideLine, /"reader\.openWide": \["宽屏阅读", "Open wide reader"\]/);
  assert.match(wideAnchorLine, /aria-label="宽屏阅读"/);
  assert.match(wideTitleLine, /"宽屏阅读"/);
});
