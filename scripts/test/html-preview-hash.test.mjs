import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const source = readFileSync(new URL("../../web/html-selection.js", import.meta.url), "utf8");

function preview(href = "about:srcdoc") {
  const location = { href, hash: "" };
  const clicks = [];
  const ctx = vm.createContext({
    window: {}, URL, navigator: {}, location, history: { pushState() {}, replaceState() {} },
    addEventListener(type, callback, options) {
      assert.equal(type, "click");
      assert.equal(options, undefined);
      clicks.push(callback);
    },
  });
  vm.runInContext(source, ctx);
  const document = ctx.window.duomuHTMLSelection.reportDocument("<!doctype html><p>Report</p>");
  vm.runInContext(document.match(/<script>([\s\S]*?)<\/script>/)[1], ctx);

  function click(href, { attributes = {}, ...event } = {}) {
    let handled = false;
    const link = {
      hasAttribute: (name) => Object.hasOwn(attributes, name),
      getAttribute: (name) => name === "href" ? href : null,
    };
    for (const listener of clicks) {
      listener({ target: { closest: () => link }, button: 0, preventDefault() { handled = true; }, ...event });
    }
    return handled;
  }

  return { location, click };
}

test("HTML preview keeps fragment clicks in srcdoc", () => {
  const { location, click } = preview();
  for (const hash of ["#/chat", "#section", "#section", "#"]) {
    assert.equal(click(hash), true);
    assert.equal(location.hash, hash);
  }
});

test("HTML preview leaves canceled, targeted, modified and non-fragment clicks alone", () => {
  const { location, click } = preview();
  for (const event of [
    { defaultPrevented: true }, { attributes: { target: "_blank" } },
    { attributes: { target: "_self" } }, { attributes: { download: "" } },
    { button: 1 }, { ctrlKey: true }, { shiftKey: true }, { metaKey: true }, { altKey: true },
  ]) {
    assert.equal(click("#section", event), false, JSON.stringify(event));
  }
  for (const href of ["", "other.html#section", "https://example.com/#section"]) {
    assert.equal(click(href), false, href);
  }
  assert.equal(location.hash, "");
  assert.equal(preview("https://example.com/").click("#section"), false);
});
