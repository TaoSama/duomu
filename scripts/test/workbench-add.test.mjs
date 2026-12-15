import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { setImmediate as nextTurn } from "node:timers/promises";
import vm from "node:vm";

const settingsRoute = "#/wb/_/settings";
const extension = {
  key: "fixture:panel",
  route_id: "ext-2ff096fb3c3cf23b9328dd8253e1",
  title: "示例面板",
};

function picker({ extensionGroup = "生活", persist = async () => {} } = {}) {
  const groups = [{ id: "fav", title: "收藏" }, { id: "life", title: "生活" }, { id: "work", title: "工作" }];
  const existing = { id: "auto-events", kind: "web", group: "fav", title: "事件看板", url: "https://example.com", share: "off" };
  let config = { groups, modules: [existing], extensions: [{ ...extension, group: extensionGroup }] };
  const saved = [], notices = [];
  const handlers = new Map();
  const dialog = {
    open: false,
    querySelectorAll() { return []; },
    addEventListener(type, handler) { handlers.set(type, handler); },
    showModal() { this.open = true; },
    close() { this.open = false; },
  };
  const group = { value: "", dispatchEvent() {} };
  const body = { innerHTML: "" };
  const elements = { "#wb-extensions": dialog, "#wb-add-group": group, "#wb-extension-list": body };
  const location = { hash: settingsRoute };
  const context = vm.createContext({ window: {}, location, Event, URL });
  for (const file of ["workbench-edit.js", "workbench.js", "workbench-add.js"]) {
    vm.runInContext(readFileSync(new URL(`../../web/${file}`, import.meta.url), "utf8"), context);
  }

  const { LINKS, freeId } = context.window.duomuWorkbench;
  const add = context.window.duomuWorkbenchAdd.mount({
    $: (selector) => elements[selector],
    esc: (value) => String(value ?? ""),
    ico: () => "",
    links: LINKS,
    config: () => config,
    clone: () => structuredClone({ groups: config.groups, modules: config.modules }),
    async save(next) {
      const copy = structuredClone(next);
      saved.push(copy);
      await persist(copy);
      config = { ...config, ...copy };
    },
    editWeb() {},
    freeId,
    href: (module) => "#/wb/" + encodeURIComponent(module.id),
    toast: (...notice) => notices.push(notice),
  });
  const click = (dataset) => {
    const button = { dataset, disabled: false, closest: (selector) => selector === "button" ? button : null };
    handlers.get("click")({ target: button });
    return button;
  };

  return { add, click, dialog, group, body, location, notices, saved, groups, existing, config: () => config };
}

test("pinning an extension saves its declared ID and preserves the selected or default group", async (t) => {
  for (const [name, preferred, target, expected] of [
    ["an explicit group wins", "生活", "work", "work"],
    ["match an extension's configured group ID", "life", "", "life"],
    ["match an extension's configured group title", "生活", "", "life"],
    ["fall back to the first saved group", "missing", "", "fav"],
  ]) {
    await t.test(name, async () => {
      const wb = picker({ extensionGroup: preferred });
      wb.add.open(target, "extension");
      assert.equal(wb.dialog.open, true);
      assert.match(wb.body.innerHTML, /data-wb-pin="fixture:panel"/);

      const button = wb.click({ wbPin: extension.key });
      assert.equal(button.disabled, true);
      await nextTurn();

      assert.deepEqual(wb.saved, [{
        groups: wb.groups,
        modules: [wb.existing, {
          id: extension.route_id, kind: "extension", extension: extension.key, group: expected, share: "off",
        }],
      }]);
      assert.equal(wb.dialog.open, false);
      assert.equal(wb.location.hash, "#/wb/" + extension.route_id);
      assert.equal(button.disabled, false);
      assert.deepEqual(wb.notices, []);
    });
  }
});

test("pinning a Duomu shortcut derives its title and a free ID and respects the chosen group", async (t) => {
  for (const [name, selection, expected] of [
    ["explicit group", "life", "life"],
    ["default group", "", "fav"],
  ]) {
    await t.test(name, async () => {
      const wb = picker();
      wb.add.open("", "link");
      wb.group.value = selection;
      assert.match(wb.body.innerHTML, /data-wb-pin-link="auto:events"/);
      const button = wb.click({ wbPinLink: "auto:events" });
      await nextTurn();

      assert.deepEqual(wb.saved, [{
        groups: wb.groups,
        modules: [wb.existing, {
          id: "auto-events-2", kind: "link", url: "auto:events", title: "事件", group: expected, share: "off",
        }],
      }]);
      assert.equal(wb.dialog.open, false);
      assert.equal(wb.location.hash, settingsRoute);
      assert.equal(button.disabled, false);
    });
  }
});

test("a failed pin keeps the dialog and original config intact and allows retry", async () => {
  let rejectFirst;
  const firstSave = new Promise((_, reject) => { rejectFirst = reject; });
  let attempts = 0;
  const wb = picker({ persist: () => ++attempts === 1 ? firstSave : Promise.resolve() });
  wb.add.open("work", "extension");
  const button = wb.click({ wbPin: extension.key });
  assert.equal(button.disabled, true);
  wb.click({ wbPin: extension.key });
  assert.equal(wb.saved.length, 1);

  rejectFirst(new Error("保存失败"));
  await nextTurn();
  assert.equal(wb.dialog.open, true);
  assert.equal(wb.location.hash, settingsRoute);
  assert.equal(button.disabled, false);
  assert.deepEqual(wb.notices, [["保存失败", "attn"]]);
  assert.deepEqual(wb.config().modules, [wb.existing]);

  wb.click({ wbPin: extension.key });
  await nextTurn();
  assert.equal(wb.saved.length, 2);
  assert.deepEqual(wb.saved[1], wb.saved[0]);
  assert.deepEqual(wb.config().modules, wb.saved[1].modules);
  assert.equal(wb.dialog.open, false);
  assert.equal(wb.location.hash, "#/wb/" + extension.route_id);
});
