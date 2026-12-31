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

test("a row without the hub's id, or with an approval in it, is never taken over", { skip, timeout: 60000 }, async (t) => {
  const page = await openChat(t, DESKTOP);
  const got = await page.evaluate(() => {
    const s = testShared, make = (html) => { const box = document.createElement("div"); box.innerHTML = html; return box.firstElementChild; };
    const tried = (was, now) => { const row = make(was); s.rememberRow(row); return [s.patchRow(row, was, now), row.outerHTML === was]; };
    const button = "<button>允许</button>", msg = (id, more = "") => `<div class="say"><div class="msg" data-id="${id}">x</div>${more}</div>`;
    return {
      none: tried(`<div class="needs"><p>a</p>${button}</div>`, `<div class="needs"><p>b</p>${button}</div>`),
      empty: tried(msg("", "<p>a</p>"), msg("", "<p>b</p>")),
      lost: tried(msg("m", "<p>a</p>"), `<div class="say"><p>b</p></div>`),
      approval: tried(msg("m", `<div class="ask"><p>a</p>${button}</div>`), msg("m", `<div class="ask"><p>b</p>${button}</div>`)),
    };
  });
  for (const [what, result] of Object.entries(got)) assert.deepEqual(result, [false, true], what);
});

test("a row that cannot be updated is left exactly as it was", { skip, timeout: 60000 }, async (t) => {
  const page = await openChat(t, DESKTOP);
  const got = await page.evaluate(() => {
    const s = testShared, box = document.createElement("div");
    const html = (n) => `<div class="say v${n}" title="${n}"><i>gone${n}</i><div class="msg" data-id="m"><p>text ${n}</p></div><section><b>${n}</b><em>${n}</em></section><u>${n}</u></div>`;
    box.innerHTML = html(1);
    const row = box.firstElementChild;
    s.rememberRow(row);
    row.querySelector("section b").remove(); // someone else changed the row
    row.querySelector("section").append(row.querySelector("u"));
    const before = row.outerHTML;
    const other = box.cloneNode(true).firstElementChild;
    return [s.patchRow(row, html(1), html(2).replace(/<i>.*?<\/i>/, "")), row.outerHTML === before, other.outerHTML === before];
  });
  assert.deepEqual(got, [false, true, true]);
});

test("a message whose button an action has switched off gets a new row", { skip, timeout: 60000 }, async (t) => {
  const page = await openChat(t, DESKTOP);
  const got = await page.evaluate(() => {
    const s = testShared, buttons = () => [...document.querySelectorAll("#super-thread .reply-opt")], first = buttons()[0];
    const usable = buttons().filter((b) => !b.disabled).length;
    first.disabled = true;
    s.sup.entries = s.sup.entries.map((e) => ({ ...e, at: new Date(+new Date(e.at) + 60000).toISOString() }));
    s.renderSuper();
    return { some: usable > 0, replaced: !first.isConnected, usable: buttons().filter((b) => !b.disabled).length === usable };
  });
  assert.deepEqual(got, { some: true, replaced: true, usable: true });
});

// Two sessions waiting for an approval. `show` puts the given cards up; every
// request an answer sends is kept in window.sent and never leaves the page.
async function openApprovals(t, viewport) {
  const page = await openChat(t, viewport);
  await page.evaluate(() => {
    const s = testShared, agents = s.state.agents.slice(0, 2), plain = window.fetch;
    window.sent = [];
    window.fetch = (url, init) => {
      const path = new URL(url, location.href).pathname;
      if (!/\/(decide|keys|cancel-startup)$/.test(path)) return plain(url, init);
      window.sent.push([path.split("/").at(-1), JSON.parse(init.body)]);
      return Promise.resolve(new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } }));
    };
    window.panes = agents.map((a) => a.pane_id);
    window.show = (cards) => {
      s.state.agents = agents.map((a, i) => ({ ...a, status: cards.some(([n]) => n === i) ? "blocked" : "idle", quiet_ask: false, ask_muted: false, is_router: false }));
      s.superAsks.clear();
      for (const [n, sig, login] of cards) s.superAsks.set(window.panes[n], { sig, at: Date.now() + 1e9,
        a: login ? { question: `登录 ${sig}`, terminal_only: true, mark: { label: "登录 · Codex" } }
          : { question: `运行 ${sig} 吗？`, choices: [{ label: "允许" }, { label: "拒绝" }] } });
      if (cards.some((c) => c[2])) s.sup.router = { ...s.sup.router, pane_id: window.panes[cards.find((c) => c[2])[0]] };
      s.renderSuper({ force: true });
      return [...document.querySelectorAll("#super-thread .ask[data-pane]")];
    };
  });
  return page;
}

for (const [what, first, second] of [
  ["the approval of another session", [[0, "s1"]], [[1, "s2"]]],
  ["the next approval of the same session", [[0, "s1"]], [[0, "s2"]]],
  ["the same two approvals in another order", [[0, "s1"], [1, "s2"]], [[1, "s2"]]],
]) {
  test(`no button or card is taken over by ${what}`, { skip, timeout: 60000 }, async (t) => {
    const page = await openApprovals(t, DESKTOP);
    const got = await page.evaluate(([first, second]) => {
      const cards = window.show(first), buttons = cards.flatMap((c) => [...c.querySelectorAll("button")]);
      const next = window.show(second);
      return { buttons: buttons.length >= 2, reused: [...cards, ...buttons].filter((el) => el.isConnected).length, pane: next[0]?.dataset.pane === window.panes[second[0][0]], sig: next[0]?.dataset.sig };
    }, [first, second]);
    assert.deepEqual(got, { buttons: true, reused: 0, pane: true, sig: second[0][1] });
  });
}

for (const [name, viewport] of [["desktop", DESKTOP], ["phone", PHONE]]) {
  test(`${name}: after a cancelled start the next approval can be answered, for its own session`, { skip, timeout: 60000 }, async (t) => {
    const page = await openApprovals(t, viewport), press = (sel) => viewport === PHONE ? page.locator(sel).tap() : page.locator(sel).click();
    // The second approval is known but not drawn yet when the first one goes.
    await page.evaluate(() => {
      window.show([[0, "login", true]]);
      testShared.state.agents = testShared.state.agents.map((a) => ({ ...a, status: "blocked" }));
      testShared.superAsks.set(window.panes[1], { sig: "s2", at: Date.now() + 1e9, a: { question: "运行 s2 吗？", choices: [{ label: "允许" }, { label: "拒绝" }] } });
    });
    await press("#super-thread [data-cancel-router-startup]");
    // The page itself swaps the cancelled card for the other one.
    await page.waitForFunction(() => window.sent.length === 1 && document.querySelector("#super-thread .ask[data-pane]")?.dataset.pane === window.panes[1]);
    const card = await page.evaluate(() => {
      const next = document.querySelector("#super-thread .ask[data-pane]");
      return { busy: next.dataset.busy || "", opacity: next.style.opacity, off: next.querySelectorAll(":disabled").length };
    });
    assert.deepEqual(card, { busy: "", opacity: "", off: 0 });
    await press('#super-thread .ask [data-label="允许"]');
    await page.waitForFunction(() => window.sent.length === 2);
    const [sent, panes] = await page.evaluate(() => [window.sent, window.panes]);
    assert.deepEqual(sent, [["cancel-startup", { pane_id: panes[0] }], ["decide", { pane: panes[1], sig: "s2", choice: "允许" }]]);
  });
}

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
  // Every step draws all rows twice. Only their HTML counts here, so rows off the screen need no layout.
  await page.addStyleTag({ content: "#super-thread > * { content-visibility: auto; }" });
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

for (const lang of ["zh", "en"]) {
  test(`${lang}: approval cards with a long path stay inside a phone screen`, { skip, timeout: 60000 }, async (t) => {
    const page = await openApprovals(t, PHONE);
    const got = await page.evaluate((lang) => {
      const s = testShared, path = "/home/alex/" + "a-long-directory-name/".repeat(6);
      DuomuI18n.setLang(lang);
      window.show([[0, "s1"]]);
      s.state.agents = s.state.agents.map((a) => ({ ...a, status: "blocked", cwd: path }));
      s.superAsks.get(window.panes[0]).a = { truncated: true, question: `│ ${path}\n\nDo you want to proceed?`, mark: { label: "执行命令 · 显示不全", tone: "attn" },
        choices: [{ label: "Yes", text: "1" }, { label: "No", text: "2", reject: true }] };
      s.superAsks.set(window.panes[1], { sig: "", at: Date.now() + 1e9, a: null });
      s.renderSuper({ force: true });
      const thread = document.querySelector("#super-thread"), box = document.querySelector(".needs").getBoundingClientRect();
      const mark = document.querySelector(".need .approval-mark").getBoundingClientRect(), go = document.querySelector(".need .go").getBoundingClientRect();
      const cards = [...document.querySelectorAll(".needs > :is(.ask, .need)")], sub = document.querySelector(".need .sub");
      return { cards: cards.length, inside: cards.every((c) => c.getBoundingClientRect().right <= box.right + 1),
        go: go.right <= box.right, apart: mark.right <= go.left, scroll: thread.scrollWidth <= thread.clientWidth,
        lines: Math.round(sub.getBoundingClientRect().height / parseFloat(getComputedStyle(sub).lineHeight)), ellipsis: sub.scrollWidth > sub.clientWidth,
        choices: [...document.querySelectorAll(".needs .choice")].map((c) => c.dataset.label), enter: !!document.querySelector('.needs [data-k="enter"]') };
    }, lang);
    assert.deepEqual(got, { cards: 2, inside: true, go: true, apart: true, scroll: true, lines: 1, ellipsis: true, choices: ["No"], enter: false });
  });
}
