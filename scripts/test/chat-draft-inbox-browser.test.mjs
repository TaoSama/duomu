// A reply draft next to the inbox: its editor, what the chat says about it, and other languages.
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { GROUP, card, openDraft, push, waitCard } from "./chat-draft-harness.mjs";
import { DESKTOP, PHONE, closeChatPages, launchChatPages, settle, skip } from "./chat-rendering-harness.mjs";

before(launchChatPages);
after(closeChatPages);

const openEditor = async (page, text) => {
  await page.evaluate(() => { location.hash = "#/inbox/larkx/oc_5?draft=e990001"; });
  const editor = page.locator("textarea:visible").first();
  await page.waitForFunction((text) => [...document.querySelectorAll("textarea")].some((x) => x.offsetParent && x.value === text), text);
  return editor;
};
const FLAT = { href: "#/inbox/larkx/oc_5", target: { ...GROUP, conv: "larkx:oc_5", topic: "" } };

test("a draft with a newer one says so and has no button", { skip, timeout: 60000 }, async (t) => {
  const page = await openDraft(t, DESKTOP, { ...FLAT, entry: { check: true } });
  assert.equal((await card(page)).button, "直接发送");
  await push(page, { send: { state: "replaced", at: new Date().toISOString() } });
  const old = await card(page);
  assert.deepEqual([old.button, old.footer, old.hint, !!old.link], [undefined, undefined, "已有新的草稿，这一份不再发送", true]);
  assert.equal(await page.locator('.msg[data-id="e990001"] .draft-acts button').count(), 0);
  await page.evaluate(() => DuomuI18n.setLang("en"));
  await settle(page);
  assert.equal((await card(page)).hint, "There is a newer draft, so this one won't be sent");
});

test("a draft your assistant wrote can be opened from its conversation until it is sent", { skip, timeout: 60000 }, async (t) => {
  for (const [viewport, lang, label] of [[DESKTOP, "zh", "打开收件箱草稿"], [PHONE, "en", "Open inbox draft"]]) {
    const href = "#/inbox/larkx/oc_5", draft = "接口已联调完，明天上午提测。";
    const page = await openDraft(t, viewport, { href, draft, lang, target: { ...GROUP, conv: "larkx:oc_5", topic: "" }, entry: { check: true, inbox_reminder: { href, draft, draft_id: "d1", direct_send: true } } });
    const entry = page.locator("[data-draft-waiting] a");
    await page.addStyleTag({ content: ".demo-badge { display: none }" });
    await page.evaluate((href) => { location.hash = href; }, href);
    await entry.waitFor();
    assert.equal((await entry.textContent()).trim(), label);
    // Sent from the chat and drafted again while the conversation stays open; then the language changes.
    const arrives = (send) => page.evaluate((send) => {
      testShared.sup.entries = testShared.sup.entries.map((e) => (e.id === "e990001" ? { ...e, inbox_reminder: { ...e.inbox_reminder, rev: ++hub.draft.rev, send } } : e));
      testShared.syncWaitingDraft();
    }, send);
    await arrives({ state: "sent", at: new Date().toISOString() });
    await entry.waitFor({ state: "detached" });
    await arrives({});
    await entry.waitFor();
    for (const [now, words] of [["en", ["A draft is waiting for you", "Open inbox draft"]], ["zh", ["有一份草稿等你确认", "打开收件箱草稿"]]]) {
      await page.evaluate((now) => DuomuI18n.setLang(now), now);
      await settle(page);
      assert.deepEqual(await page.locator("[data-draft-waiting] > :is(span, a)").allTextContents(), words);
      assert.equal(await page.locator("[data-draft-waiting] [data-notice-close]").getAttribute("aria-label"),
        now === "en" ? "Dismiss notice" : "关闭提示");
    }
    await page.locator("[data-draft-waiting] [data-notice-close]").click();
    await page.evaluate((lang) => { DuomuI18n.setLang(lang); testShared.syncWaitingDraft(); }, lang);
    await settle(page);
    assert.equal(await entry.isVisible(), false);
    await arrives({ state: "sent", at: new Date().toISOString() });
    await entry.waitFor({ state: "detached" });
    await arrives({});
    await entry.click();
    await page.waitForFunction((draft) => [...document.querySelectorAll("#inbox-detail textarea[data-reminder='e990001']")].some((x) => x.value === draft), draft);
    assert.equal(await entry.count(), 0, "it is open already");
    await push(page, { send: { state: "sent", at: new Date().toISOString() } });
    await page.evaluate(() => { location.hash = "#/duomu"; });
    await settle(page);
    await page.evaluate((href) => { location.hash = href; }, href);
    await page.waitForSelector("#inbox-detail .conv-dock");
    await settle(page);
    assert.equal(await entry.count(), 0, "it went out");
  }
});

test("the card of a draft your assistant wrote follows the language", { skip, timeout: 60000 }, async (t) => {
  const href = "#/inbox/larkx/oc_5", draft = "接口已联调完，明天上午提测。\n客户侧窗口待确认。";
  const page = await openDraft(t, DESKTOP, { ...FLAT, draft, entry: { text: "回复草稿", check: true, inbox_reminder: { href, draft, draft_id: "d1", direct_send: true } } });
  await page.evaluate(() => {
    const at = new Date().toISOString(), text = "你要的回复草稿没写成：AI 起草超时，请重试";
    testShared.sup.entries = [...testShared.sup.entries, { id: "e990002", role: "collie", thread: "chat:main", text, at, check: true, inbox_reminder: { href: "#/inbox/larkx/oc_5", draft_id: "d2" } }];
    testShared.sup.pending = testShared.sup.entries.filter((e) => e.inbox_reminder?.draft_id).map((e) => ({ id: e.id, at, summary: e.text, check: true }));
    testShared.renderSuper({ force: true });
  });
  await waitCard(page, "[data-draft-send]:enabled");
  const words = () => page.evaluate(() => ({
    said: ["e990001", "e990002"].map((id) => document.querySelector(`.msg[data-id="${id}"] p`).textContent),
    draft: document.querySelector('.msg[data-id="e990001"] .draft-card .approval-context-text').innerText,
    send: document.querySelector('.msg[data-id="e990001"] [data-draft-send]').textContent,
    links: ["e990001", "e990002"].map((id) => { const a = document.querySelector(`.msg[data-id="${id}"] a[href^="#/inbox/"]`); return [a.textContent, a.getAttribute("href")]; }),
    waiting: document.querySelector(".pending-main .pending-sum").textContent,
  }));
  const zh = { said: ["回复草稿", "你要的回复草稿没写成：AI 起草超时，请重试"], draft, send: "直接发送",
    links: [["打开收件箱草稿", href + "?draft=e990001"], ["打开收件箱", href]], waiting: "你要的回复草稿没写成：AI 起草超时，请重试" };
  const en = { said: ["Reply draft", "Couldn't write the reply draft you asked for: AI drafting timed out — try again"], draft, send: "Send now",
    links: [["Open inbox draft", href + "?draft=e990001"], ["Open inbox", href]], waiting: "Couldn't write the reply draft you asked for: AI drafting timed out — try again" };
  for (const [lang, want] of [["zh", zh], ["en", en], ["zh", zh]]) {
    await page.evaluate((lang) => DuomuI18n.setLang(lang), lang);
    await settle(page);
    assert.deepEqual(await words(), want);
  }
  // Once it is out, only the card's own line says how it stands.
  for (const [lang, title, pill] of [["zh", "回复草稿", "已发送"], ["en", "Reply draft", "Sent"]]) {
    await page.evaluate((lang) => DuomuI18n.setLang(lang), lang);
    if (lang === "zh") await page.locator("[data-draft-send]").click();
    await waitCard(page, ".settled-pill");
    await settle(page);
    assert.equal(await page.locator('.msg[data-id="e990001"] p').first().textContent(), title);
    assert.equal((await card(page)).pill, pill);
  }
});

test("a new draft says how the previous one went out", { skip, timeout: 60000 }, async (t) => {
  for (const [lang, prior, words] of [["zh", "sent", "上一份草稿已发出"],
    ["en", "uncertain", "The previous draft may have been sent. Check before sending this one"]]) {
    const page = await openDraft(t, PHONE, { ...FLAT, lang, target: { ...FLAT.target, sendable: false, prior }, entry: { check: true } });
    const shown = await card(page);
    assert.deepEqual([shown.button, shown.hint, !!shown.link], [undefined, words, true]);
    if (process.env.SHOT) await page.locator('.msg[data-id="e990001"]').screenshot({ path: `${process.env.SHOT}-${prior}-${lang}.png` });
  }
});

test("a retry that wrote no new draft says so in the page's language", { skip, timeout: 60000 }, async (t) => {
  const text = "这次没有写出新草稿。助手说：\n\n上次那份就可以，不用再写。";
  const page = await openDraft(t, PHONE, { entry: { text, tone: "error", check: true, retry_trigger: "t1", inbox_reminder: undefined } });
  const shown = () => page.locator('.msg[data-id="e990001"]').innerText();
  assert.match(await shown(), /这次没有写出新草稿。助手说：\s+上次那份就可以，不用再写。/);
  await page.evaluate(() => DuomuI18n.setLang("en"));
  await settle(page);
  assert.match(await shown(), /No new draft was written this time\. The assistant said:\s+上次那份就可以，不用再写。/);
  assert.equal(await page.evaluate(() => testShared.noticeText("这次没有写出新草稿。助手说： 不用再写。")), "No new draft was written this time. The assistant said: 不用再写。");
  if (process.env.SHOT) await page.locator('.msg[data-id="e990001"]').screenshot({ path: process.env.SHOT + "-none-en.png" });
});

test("the hub knows the language each page's pushes are read in", { skip, timeout: 60000 }, async (t) => {
  const page = await openDraft(t, DESKTOP);
  await page.evaluate(async () => {
    const sub = { endpoint: "https://push.example/1", options: {}, toJSON: () => ({ endpoint: "https://push.example/1", keys: {} }) };
    const pushManager = { getSubscription: async () => sub };
    Object.defineProperty(window, "isSecureContext", { value: true });
    Object.defineProperty(navigator, "serviceWorker", { value: { ready: Promise.resolve({ pushManager }) } });
    window.PushManager ||= class {};
    window.Notification = { permission: "granted" };
    testShared.prefs.notify = () => true;
    const real = window.fetch;
    hub.told = [];
    window.fetch = async (input, init = {}) => {
      const { pathname } = new URL(typeof input === "string" ? input : input.url, location.origin);
      const json = (data) => new Response(JSON.stringify(data), { headers: { "Content-Type": "application/json" } });
      if (pathname === "/api/push") return json({ key: "k", subscribed: true, lang: hub.told.at(-1) || "" });
      if (pathname === "/api/push/subscribe") { hub.told.push(JSON.parse(init.body).lang); return json({ ok: true }); }
      return real(input, init);
    };
    await testShared.syncPush(); // a subscription from before this was kept
    await testShared.syncPush(); // told already
  });
  assert.deepEqual(await page.evaluate(() => hub.told), ["zh"]);
  await page.evaluate(() => DuomuI18n.setLang("en"));
  await page.waitForFunction(() => hub.told.length === 2);
  assert.deepEqual(await page.evaluate(() => hub.told), ["zh", "en"]);
});

test("a draft emptied in the inbox is dropped, not left half typed", { skip, timeout: 60000 }, async (t) => {
  const page = await openDraft(t, DESKTOP, FLAT);
  await page.evaluate(() => {
    hub.reply = (body, answer) => { hub.set(body.discard ? { send: { state: "discarded" } } : { draft: body.draft, send: {} }); return answer({ ok: true, text_rev: (body.text_rev || 0) + 1 }); };
  });
  const editor = await openEditor(page, "收到，今晚 20:00 我来盯。");
  await editor.fill("temporary");
  await editor.fill("");
  await page.waitForFunction(() => hub.calls.some((c) => c.body.discard));
  await page.waitForTimeout(600); // longer than an edit waits before it is saved
  await page.evaluate(() => { location.hash = "#/duomu"; });
  await waitCard(page, ".draft-hint");
  const shown = await card(page);
  assert.deepEqual([shown.button, shown.hint], [undefined, "草稿已在收件箱放弃"]);
  assert.equal(await page.evaluate(() => hub.calls.at(-1).body.discard), true);
});

test("an edit made on an old text is refused, and the editor shows the newer one", { skip, timeout: 60000 }, async (t) => {
  const page = await openDraft(t, DESKTOP, FLAT);
  await page.evaluate(() => {
    hub.rev = 0;
    hub.reply = (body, answer) => {
      if (body.text_rev !== hub.rev) return answer({ error: "x", code: "draft_changed", draft: hub.draft.draft, text_rev: hub.rev }, 409);
      hub.set({ draft: body.draft });
      return answer({ ok: true, text_rev: ++hub.rev });
    };
  });
  const editor = await openEditor(page, "收到，今晚 20:00 我来盯。");
  await page.evaluate(() => { hub.set({ draft: "手机上改的新稿" }); hub.rev++; });
  await editor.fill("电脑上迟到的修改");
  await page.waitForFunction(() => [...document.querySelectorAll("textarea")].some((x) => x.offsetParent && x.value === "手机上改的新稿"));
  assert.match(await page.locator(".toast").last().innerText(), /草稿在别处改过，这次修改没有存上[\s\S]*复制我的修改/);
  assert.equal(await page.evaluate(() => hub.draft.draft), "手机上改的新稿");
  await editor.fill("看过新稿再改");
  await page.waitForFunction(() => hub.draft.draft === "看过新稿再改");
});

test("an edit that could not be saved keeps the older text from being sent", { skip, timeout: 60000 }, async (t) => {
  const page = await openDraft(t, DESKTOP, FLAT);
  await page.evaluate(() => {
    const now = hub.reply;
    hub.reply = (body, answer) => {
      if (body.draft_direct) return now(body, answer);
      if (hub.broken) throw new TypeError("Failed to fetch");
      hub.set({ draft: body.draft });
      return answer({ ok: true, text_rev: 1 });
    };
    hub.broken = true;
  });
  const editor = await openEditor(page, "收到，今晚 20:00 我来盯。");
  await editor.fill("最后改的这版");
  await page.waitForFunction(() => hub.calls.length);
  await page.evaluate(() => { location.hash = "#/duomu"; });
  await waitCard(page, "[data-draft-send]:not([disabled])");
  await page.click("[data-draft-send]");
  await waitCard(page, ".draft-hint");
  assert.equal(await page.evaluate(() => hub.calls.filter((c) => c.body.draft_direct).length), 0);
  await page.evaluate(() => { hub.broken = false; window.dispatchEvent(new Event("online")); });
  await page.waitForFunction(() => hub.draft.draft === "最后改的这版");
});

test("links in a draft open, and the rest of its text stays as written", { skip, timeout: 60000 }, async (t) => {
  const draft = "看 https://example.com/a?b=1&c=2 。\n[方案](https://example.com/plan) <b>原样</b>";
  const page = await openDraft(t, DESKTOP, { draft });
  assert.equal((await card(page)).text, draft);
  assert.deepEqual(await page.evaluate(() => [...document.querySelectorAll(".draft-card a")].map((a) => [a.getAttribute("href"), a.target, a.rel])),
    [["https://example.com/a?b=1&c=2", "_blank", "noopener noreferrer"], ["https://example.com/plan", "_blank", "noopener noreferrer"]]);
});

test("later messages are only a hint, and a channel that cannot send has no button", { skip, timeout: 60000 }, async (t) => {
  const page = await openDraft(t, DESKTOP, { target: { ...GROUP, replied: true, newer: true } });
  const shown = await card(page);
  assert.deepEqual([shown.hint, shown.disabled], ["起草之后你已经回复过 · 起草之后有新消息", false]);
  const other = await openDraft(t, DESKTOP, { target: { channel: "larkx", sendable: false } });
  const plain = await card(other);
  assert.deepEqual([plain.button, plain.hint, !!plain.link], [undefined, undefined, true]);
});

test("a draft written before the chat could send never shows the button", { skip, timeout: 60000 }, async (t) => {
  const href = "#/inbox/larkx/71/7001", draft = "收到，今晚 20:00 我来盯。";
  const page = await openDraft(t, DESKTOP, { href, draft, target: { ...GROUP, sendable: false, replied: true }, entry: { inbox_reminder: { href, draft } } });
  const old = await card(page);
  assert.deepEqual([old.button, old.hint, old.text, old.link], [undefined, undefined, draft, `${href}?draft=e990001`]);
  // Nor while nothing was read about it yet.
  assert.equal(await page.evaluate(({ href, draft }) => {
    const box = document.createElement("div");
    box.innerHTML = testShared.draftSendHTML({ id: "e990002", inbox_reminder: { href, draft } }, "");
    return box.querySelectorAll("[data-draft-send]").length;
  }, { href, draft }), 0);
});

test("on a phone the row stays on one line, long drafts fold, and English fits", { skip, timeout: 60000 }, async (t) => {
  const page = await openDraft(t, PHONE, { draft: Array.from({ length: 30 }, (_, i) => `第 ${i + 1} 行内容`).join("\n"), lang: "en" });
  const got = await page.evaluate(() => {
    const row = document.querySelector(".draft-acts"), kids = [...row.children].map((x) => x.getBoundingClientRect());
    const text = document.querySelector(".draft-card .approval-context-text"), toggle = document.querySelector(".draft-card [data-context-toggle]");
    const folded = text.clientHeight, mid = (r) => Math.round(r.top + r.height / 2);
    toggle.click();
    return { kids: kids.length, oneLine: Math.abs(mid(kids[0]) - mid(kids[1])) <= 1, inside: kids.at(-1).right <= innerWidth,
      height: kids[0].height, linkOneLine: kids[1].height < 30, unfolds: text.clientHeight > folded, overflow: document.documentElement.scrollWidth > innerWidth };
  });
  assert.deepEqual(got, { kids: 2, oneLine: true, inside: true, height: 32, linkOneLine: true, unfolds: true, overflow: false });
  assert.equal((await card(page)).button, "Send now");
});

test("the inbox sends a draft only on the text the hub still holds", { skip, timeout: 60000 }, async (t) => {
  const press = async (page) => {
    await page.locator("#inbox-detail [data-conv-draft-send]:visible").first().click();
    await settle(page);
    return page.evaluate(() => hub.calls.filter((c) => c.path === "/api/inbox/reply").map((c) => [c.body.text, c.body.reminder_entry_id, c.body.draft_text_rev]));
  };
  const page = await openDraft(t, DESKTOP, FLAT);
  await page.evaluate(() => {
    const now = hub.reply;
    hub.reply = (body, answer) => {
      if (!("draft" in body)) return now(body, answer);
      if (hub.broken) throw new TypeError("Failed to fetch");
      hub.set({ draft: body.draft });
      return answer({ ok: true, text_rev: body.text_rev + 1 });
    };
    hub.broken = true;
  });
  const editor = await openEditor(page, "收到，今晚 20:00 我来盯。");
  await editor.fill("改动尚未保存");
  await page.waitForFunction(() => hub.calls.length);
  assert.deepEqual(await press(page), []); // the edit is not saved
  await page.evaluate(() => { hub.broken = false; });
  assert.deepEqual(await press(page), [["改动尚未保存", "e990001", 1]]);
  // Changed on the phone since: the hub refuses the old text, and the page says to refresh.
  const old = await openDraft(t, DESKTOP, FLAT);
  await openEditor(old, "收到，今晚 20:00 我来盯。");
  await old.evaluate(() => { hub.reply = (_, answer) => answer({ error: "草稿在别处改过，请刷新后再发", code: "draft_changed" }, 409); });
  assert.deepEqual(await press(old), [["收到，今晚 20:00 我来盯。", "e990001", 0]]);
  assert.match(await old.locator(".toast").last().innerText(), /请刷新后再发/);
  assert.equal(await old.evaluate(() => [...document.querySelectorAll("textarea")].some((x) => x.offsetParent && x.value === "收到，今晚 20:00 我来盯。")), true);
});

test("a refused edit never lands in the editor of another comment that holds the same text", { skip, timeout: 60000 }, async (t) => {
  const page = await openDraft(t, DESKTOP);
  const got = await page.evaluate(async () => {
    const docs = window.duomuInboxDocs, wait = (ms) => new Promise((r) => setTimeout(r, ms));
    const box = document.body.appendChild(document.createElement("div"));
    const comment = (id) => ({ id, replies: [{ id: "r-" + id, text: "评论 " + id }] });
    const detail = { conv: { id: "larkx:doc1", name: "方案文档", ext: "larkx", kind: "doc" }, msgs: [],
      doc: { url: "https://example.test/doc", result: { status: "ok", can_reply: true, comments: [comment("a"), comment("b")] } } };
    box.innerHTML = docs.render(detail);
    const editor = () => box.querySelector("[data-doc-input]"), go = (id) => box.querySelector(`[data-doc-thread="${id}"]`).click();
    const open = (thread, id) => {
      go(thread);
      docs.prefill(detail, "原稿", id);
      testShared.noteReminderDraft(id, { draft: "原稿", text_rev: 0 });
    };
    const type = (text) => { editor().focus(); editor().value = text; editor().dispatchEvent(new Event("input", { bubbles: true })); };
    const saves = [];
    hub.reply = (body, answer) => new Promise((done) => saves.push({ body, done: (...args) => done(answer(...args)) }));
    open("a", "e990011");
    open("b", "e990012");
    type("相同的文字");
    while (!saves.length) await wait(20);
    saves[0].done({ ok: true, text_rev: 1 });
    go("a");
    type("相同的文字");
    while (saves.length < 2) await wait(20);
    go("b"); // before the answer for comment a
    const refused = { error: "x", code: "draft_changed", draft: "a 的新稿", text_rev: 5 };
    saves[1].done(refused, 409);
    await wait(700); // longer than an edit waits before it is saved
    const other = editor().value, sent = saves.map((s) => s.body.id);
    go("a"); // its own editor still takes the newer text
    type("再改一次");
    while (saves.length < 3) await wait(20);
    saves[2].done(refused, 409);
    await wait(100);
    return { other, sent, own: editor().value, toast: document.querySelector(".toast:last-child")?.textContent };
  });
  assert.match(got.toast, /草稿在别处改过/);
  assert.deepEqual([got.other, got.sent, got.own], ["相同的文字", ["e990012", "e990011"], "a 的新稿"]);
});
