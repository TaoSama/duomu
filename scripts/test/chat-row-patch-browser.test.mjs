// A main chat row whose message stays the same keeps its elements when its
// time or state changes; otherwise focus and opened trays go with them.
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { DESKTOP, PHONE, closeChatPages, launchChatPages, openChat, skip } from "./chat-rendering-harness.mjs";

before(launchChatPages);
after(closeChatPages);

for (const [name, viewport] of [["desktop", DESKTOP], ["phone", PHONE]]) {
  // As after a reload, when the kept copy is drawn first and the hub's answer
  // a minute later: every row shows another time.
  test(`${name}: rows stay in the page when only their time moves on`, { skip, timeout: 60000 }, async (t) => {
    const page = await openChat(t, viewport);
    const got = await page.evaluate(() => {
      const s = testShared, box = document.querySelector("#super-thread");
      const rows = () => [...box.children].filter((row) => row.dataset.rowKey?.startsWith("msg:"));
      const before = rows(), buttons = [...box.querySelectorAll(".reply-opt")], text = box.textContent;
      s.sup.entries = s.sup.entries.map((e) => ({ ...e, at: new Date(+new Date(e.at) + 60000).toISOString() }));
      s.renderSuper();
      return { rows: before.length > 5, options: buttons.length > 0, changed: box.textContent !== text,
        kept: rows().every((row, i) => row === before[i]), buttons: buttons.every((b) => b.isConnected) };
    });
    assert.deepEqual(got, { rows: true, options: true, changed: true, kept: true, buttons: true });
  });
}

test("another message under the same row key gets a new row", { skip, timeout: 60000 }, async (t) => {
  const page = await openChat(t, DESKTOP);
  const got = await page.evaluate(() => {
    const s = testShared, make = (id, text) => {
      const box = document.createElement("div");
      box.innerHTML = `<div class="say"><div class="msg" data-id="${id}">${text}</div><button data-prompt-button="p">x</button></div>`;
      return box.firstElementChild;
    };
    const row = make("a", "one"), was = row.outerHTML;
    s.rememberRow(row);
    return [s.patchRow(row, was, make("b", "two").outerHTML), row.textContent, s.patchRow(row, was, make("a", "three").outerHTML), row.textContent];
  });
  assert.deepEqual(got, [false, "onex", true, "threex"]);
});

test("the end of the just-answered highlight only drops its class", { skip, timeout: 60000 }, async (t) => {
  const page = await openChat(t, DESKTOP);
  const got = await page.evaluate(async () => {
    const s = testShared, id = s.sup.entries.at(-1).id, msg = () => document.querySelector(`#super-thread .msg[data-id="${id}"]`);
    msg().querySelector(".reply-opt").click();
    for (let i = 0; i < 100 && !msg().querySelector(".just-settled"); i++) await new Promise((r) => setTimeout(r, 10));
    const before = msg(), pill = before.querySelector(".settled-pill"), highlighted = pill?.classList.contains("just-settled");
    before.querySelector(".settled-opts-toggle").click(); // opens the tray
    before.querySelector(".re-btn").focus();
    const focused = document.activeElement;
    await new Promise((r) => setTimeout(r, 700));
    s.renderSuper({ force: true });
    return { highlighted, same: msg() === before && before.contains(pill), highlight: pill.classList.contains("just-settled"),
      open: !!before.querySelector(".settled-block.is-open"), focus: document.activeElement === focused && focused.matches(".re-btn") };
  });
  assert.deepEqual(got, { highlighted: true, same: true, highlight: false, open: true, focus: true });
});

test("main chat rows updated in place equal rows drawn anew", { skip, timeout: 120000 }, async (t) => {
  const page = await openChat(t, DESKTOP);
  const got = await page.evaluate(() => {
    const s = testShared, box = document.querySelector("#super-thread");
    let seed = 11, n = 0;
    const rnd = (k) => { seed = (seed * 1103515245 + 12345) & 0x7fffffff; return seed % k; };
    const PARTS = ["改了。", "\n\n- 一\n- 二", "\n\n```js\nconst a = 1;\n```", "\n\n| a | b |\n| - | - |\n| 1 | 2 |", " [文档](https://example.com/a)", "\n\n**粗体**"];
    const html = () => {
      const copy = box.cloneNode(true);
      copy.querySelectorAll("*").forEach((node) => { for (const a of ["style", "data-scrollable"]) node.removeAttribute(a); });
      // The order of class names means nothing.
      copy.querySelectorAll("[class]").forEach((node) => { node.className = [...node.classList].sort().join(" "); });
      return [...copy.children].map((row) => row.outerHTML);
    };
    const bad = [], kept = [];
    for (let step = 0; step < 150; step++) {
      const entries = s.sup.entries, e = entries[entries.length - 1 - rnd(8)], pins = s.sup.pinned ||= [], op = rnd(7);
      if (op < 2) e.text += PARTS[rnd(PARTS.length)];
      else if (op === 2) { const at = pins.findIndex((p) => p.id === e.id); at < 0 ? pins.push({ id: e.id, text: e.text }) : pins.splice(at, 1); }
      else if (op === 3 && e.role !== "user") e.options = [["甲", "乙"], ["乙"], ["甲", "乙", "丙"], undefined][rnd(4)];
      else if (op === 4) entries.push({ id: "z" + ++n, role: rnd(2) ? "collie" : "user", thread: "chat:main", at: new Date().toISOString(), text: `新消息 ${n}`, ...(rnd(2) ? { options: ["甲", "乙"] } : {}) });
      else if (op === 5 && e.role !== "user") e.files = rnd(2) ? [{ name: "a.go", path: "/tmp/a.go" }] : undefined;
      else e.receipt = e.role === "user" ? [{ state: "sending" }, { state: "failed" }, { state: "queued" }, undefined][rnd(4)] : undefined;
      const rows = new Set(box.children);
      s.renderSuper({ force: true });
      const inPlace = html();
      kept.push([...box.children].filter((r) => rows.has(r)).length / box.children.length);
      box.replaceChildren();
      s.renderSuper({ force: true });
      const anew = html(), at = anew.findIndex((row, i) => row !== inPlace[i]);
      if (at >= 0 || anew.length !== inPlace.length) bad.push([step, op, inPlace[at], anew[at]]);
    }
    return { bad: bad.slice(0, 2), wrong: bad.length, kept: Math.min(...kept) };
  });
  assert.deepEqual(got.bad, []);
  assert.ok(got.kept > 0.9, `kept ${got.kept}`);
});
