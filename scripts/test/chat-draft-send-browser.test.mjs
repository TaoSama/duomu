// A reply draft in the main chat: shown in full, sent from there once.
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { DESKTOP, PHONE, closeChatPages, launchChatPages, openChat, settle, skip } from "./chat-rendering-harness.mjs";

before(launchChatPages);
after(closeChatPages);

const GROUP = { channel: "larkx", conv: "larkx:71", kind: "group", topic: "7001", name: "后端值班群", label: "飞书", sendable: true, footer: "🤖 AI 代答，仅供参考 · Codex · gpt-x · 12秒" };
const GITHUB = { channel: "github", conv: "n1", name: "owner/repo#42", label: "GitHub", login: "alex", sendable: true };

// A made-up hub for drafts: `drafts` is what it holds, `calls` what the page asked.
async function openDraft(t, viewport, { href = "#/inbox/larkx/71/7001", draft = "收到，今晚 20:00 我来盯。", target = GROUP, lang = "zh", entry = {} } = {}) {
  const page = await openChat(t, viewport);
  await page.evaluate(({ href, draft, target, lang, entry }) => {
    const answer = (data, status = 200) => new Response(JSON.stringify(data), { status, headers: { "Content-Type": "application/json" } });
    const hub = window.hub = { calls: [], reads: 0, lookups: [], draft: { id: "e990001", rev: 0, draft, ...target }, reply: null };
    const real = window.fetch.bind(window);
    window.fetch = async (input, init = {}) => {
      const url = new URL(typeof input === "string" ? input : input.url, location.origin), body = init.body ? JSON.parse(init.body) : null;
      if (hub.offline && url.pathname.startsWith("/api/inbox/")) throw new TypeError("Failed to fetch");
      if (url.pathname === "/api/inbox/reminders") { hub.reads++; const drafts = [hub.draft]; await hub.hold; return answer({ drafts }); }
      if (url.pathname === "/api/inbox/reminder" && !body) return answer({ href, draft: hub.draft.draft });
      if (url.pathname === "/api/inbox/conv") return answer({ conv: { id: target.conv, ext: "larkx", kind: target.kind }, lark: { topic_mode: false }, msgs: [{ id: "7001", at: new Date().toISOString(), text: "今晚谁盯？", sender_name: "同事甲" }] });
      if (url.pathname === "/api/inbox/lark-action") { hub.lookups.push(body.action); return body.action === "read_message" ? answer({ msgs: [{ id: body.message_id, at: new Date().toISOString(), text: "更早的一条" }] }) : answer({ error: "不是话题" }, 502); }
      if (["/api/inbox/reply", "/api/inbox/channel/github/comment", "/api/inbox/reminder", "/api/inbox/lark-doc"].includes(url.pathname) && body) {
        hub.calls.push({ path: url.pathname, body });
        return hub.reply(body, answer);
      }
      return real(input, init);
    };
    hub.set = (change) => { hub.draft = { ...hub.draft, ...change, rev: hub.draft.rev + 1 }; };
    hub.reply = (body, answer) => { hub.set({ send: { state: "sent", at: new Date().toISOString(), footer: hub.draft.footer } }); return answer({ ok: true, state: "sent" }); };
    DuomuI18n.setLang(lang);
    const s = testShared;
    const row = { id: "e990001", role: "collie", thread: "chat:main", text: "替你起草了一条回复，看看能不能发。", at: new Date().toISOString(), inbox_reminder: { href, draft, direct_send: true }, ...entry };
    hub.show = () => { s.sup.entries = [...s.sup.entries.filter((e) => e.id !== row.id), row]; s.renderSuper({ force: true }); };
    hub.show();
  }, { href, draft, target, lang, entry });
  if (!entry.tone) await page.waitForFunction(() => hub.reads);
  await settle(page);
  return page;
}
const card = (page) => page.evaluate(() => {
  const msg = document.querySelector('.msg[data-id="e990001"]'), at = (sel) => msg.querySelector(sel);
  return { target: at(".approval-preview-target")?.textContent, text: at(".draft-card .approval-context-text")?.textContent,
    footer: at(".approval-preview-truncated")?.textContent, button: at("[data-draft-send]")?.textContent, disabled: at("[data-draft-send]")?.disabled,
    link: at(".draft-acts a")?.getAttribute("href"), pill: at(".draft-acts .settled-pill")?.textContent, hint: at(".draft-hint")?.textContent };
});
// The hub pushes a newer draft with the chat.
const push = (page, change) => page.evaluate((change) => {
  hub.set({ send: {}, ...change });
  const { rev, draft, send } = hub.draft;
  testShared.sup.entries = testShared.sup.entries.map((e) => (e.id === "e990001" ? { ...e, inbox_reminder: { ...e.inbox_reminder, rev, draft, send } } : e));
  testShared.renderSuper();
}, change);
const waitCard = (page, sel) => page.waitForSelector(`.msg[data-id="e990001"] ${sel}`);

test("a Feishu draft is shown whole and sent once to the message it answers", { skip, timeout: 60000 }, async (t) => {
  const page = await openDraft(t, DESKTOP);
  assert.deepEqual(await card(page), { target: "发给后端值班群飞书 · 群聊里回复原消息", text: "收到，今晚 20:00 我来盯。", footer: GROUP.footer,
    button: "直接发送", disabled: false, link: "#/inbox/larkx/71/7001?draft=e990001", pill: undefined, hint: undefined });
  await page.evaluate(() => { // the answer waits, and the button is pressed again and again
    const now = hub.reply;
    hub.reply = async (...args) => { await new Promise((r) => { hub.release = r; }); return now(...args); };
    for (let i = 0; i < 3; i++) document.querySelector("[data-draft-send]").click();
  });
  await page.waitForFunction(() => hub.release);
  const waiting = await card(page);
  assert.deepEqual([waiting.button, waiting.disabled], ["发送中…", true]);
  await page.evaluate(() => { document.querySelector("[data-draft-send]").click(); hub.release(); });
  await waitCard(page, ".settled-pill");
  await waitCard(page, ".approval-preview-truncated");
  const done = await card(page);
  assert.deepEqual([done.pill, done.button, done.link, done.footer], ["已发送", undefined, "#/inbox/larkx/71/7001?draft=e990001", GROUP.footer]);
  assert.deepEqual(await page.evaluate(() => hub.calls), [{ path: "/api/inbox/reply", body: { id: "larkx:71", text: "收到，今晚 20:00 我来盯。",
    reply_to: "7001", reply_mode: "quote", read_seen_ids: [], reminder_entry_id: "e990001", draft_direct: true } }]);
});

test("a sent draft keeps the footer it went out with", { skip, timeout: 60000 }, async (t) => {
  const page = await openDraft(t, DESKTOP); // the settings now say GROUP.footer
  const shows = async (send) => { await push(page, { send }); return (await card(page)).footer; };
  const at = new Date().toISOString();
  assert.equal(await shows({ state: "sent", at, footer: "当时的尾标" }), "当时的尾标");
  assert.equal(await shows({ state: "sent", at }), undefined);
  assert.equal(await shows({ state: "uncertain", at }), undefined);
});

test("the footer of a sent draft comes from the hub's record, whatever arrives first", { skip, timeout: 120000 }, async (t) => {
  const steps = {
    get: async (page) => { // coming online also reloads the demo's chat, so the message is put back as it was
      await page.evaluate(() => { hub.kept = testShared.sup.entries.find((e) => e.id === "e990001"); hub.before = hub.reads; dispatchEvent(new Event("online")); });
      await page.waitForFunction(() => hub.reads > hub.before);
      await settle(page);
      await page.evaluate(() => { testShared.sup.entries = [...testShared.sup.entries.filter((e) => e.id !== "e990001"), hub.kept]; testShared.renderSuper({ force: true }); });
    },
    sse: (page) => page.evaluate(() => { // the same revision the page may have read already
      const { rev, draft, send } = hub.draft;
      testShared.sup.entries = testShared.sup.entries.map((e) => (e.id === "e990001" ? { ...e, inbox_reminder: { ...e.inbox_reminder, rev, draft, send } } : e));
      testShared.renderSuper();
    }),
    post: (page) => page.evaluate(() => hub.release()),
    // The answer lands while the reading it asks for is still held.
    answer: (page) => page.evaluate(() => { hub.hold = new Promise((r) => { hub.unhold = r; }); hub.release(); }),
    reading: (page) => page.evaluate(() => hub.unhold()),
  };
  for (const carried of [undefined, "当时的尾标"]) for (const order of [["get", "post", "sse"], ["sse", "post", "get"], ["answer", "reading", "sse"]]) {
    const page = await openDraft(t, DESKTOP), name = `${order} ${carried}`;
    await page.evaluate((carried) => { // it goes out, the settings change, and only then does the answer come
      hub.reply = async (_, answer) => {
        hub.set({ footer: "现在的模板", send: { state: "sent", at: new Date().toISOString(), footer: carried } });
        await new Promise((r) => { hub.release = r; });
        return answer({ ok: true, state: "sent" });
      };
      document.querySelector("[data-draft-send]").click();
    }, carried);
    await page.waitForFunction(() => hub.release);
    for (const step of order) {
      await steps[step](page);
      await settle(page);
      const shown = await card(page);
      assert.equal(shown.pill, "已发送", `${name}: after ${step}`);
      assert.equal(shown.footer, step === "answer" ? undefined : carried, `${name}: after ${step}`);
    }
    await page.close();
  }
});

test("a reading from before the send that arrives late does not offer the draft again", { skip, timeout: 60000 }, async (t) => {
  const page = await openDraft(t, DESKTOP);
  await page.evaluate(() => { // a reading leaves with the unsent draft and is held
    hub.hold = new Promise((r) => { hub.unhold = r; });
    hub.before = hub.reads;
    dispatchEvent(new Event("online"));
  });
  await page.waitForFunction(() => hub.reads > hub.before);
  await settle(page);
  await page.evaluate(() => { hub.show(); hub.hold = null; document.querySelector("[data-draft-send]").click(); });
  await waitCard(page, ".settled-pill");
  await waitCard(page, ".approval-preview-truncated");
  await page.evaluate(() => hub.unhold());
  await settle(page);
  const shown = await card(page);
  assert.deepEqual([shown.pill, shown.button, shown.footer], ["已发送", undefined, GROUP.footer]);
});

test("a GitHub draft goes out as a comment", { skip, timeout: 60000 }, async (t) => {
  const page = await openDraft(t, PHONE, { href: "#/inbox/github/owner%2Frepo%2342", draft: "Thanks!", target: GITHUB });
  const shown = await card(page);
  assert.deepEqual([shown.target, shown.footer], ["发给owner/repo#42以 alex 的身份评论", undefined]);
  await page.click("[data-draft-send]");
  await waitCard(page, ".settled-pill");
  assert.deepEqual(await page.evaluate(() => hub.calls), [{ path: "/api/inbox/channel/github/comment",
    body: { id: "n1", login: "alex", text: "Thanks!", reminder_entry_id: "e990001", draft_direct: true } }]);
});

test("a document draft goes out as a comment with the footer it was prepared with", { skip, timeout: 60000 }, async (t) => {
  const page = await openDraft(t, DESKTOP, { href: "#/inbox/larkx/d1/c9", draft: "这里我来改。", target: { ...GROUP, conv: "larkx:d1", kind: "doc", topic: "c9", name: "方案文档" } });
  assert.equal((await card(page)).target, "发给方案文档飞书 · 文档评论");
  await page.evaluate(() => {
    const now = hub.reply;
    hub.reply = (body, answer) => {
      if (body.action === "prepare_reply") return answer({ ref: "r1", proof: "p1", text: body.text + "\n\n尾标" });
      now(body, answer);
      return answer({ status: "ok", reply: { id: "reply1", text: body.text } });
    };
  });
  await page.click("[data-draft-send]");
  await waitCard(page, ".settled-pill");
  const common = { id: "larkx:d1", reminder_entry_id: "e990001", draft_direct: true, draft_text: "这里我来改。", comment: "c9" };
  assert.deepEqual(await page.evaluate(() => hub.calls.map((c) => c.body)), [{ ...common, action: "prepare_reply", text: "这里我来改。" },
    { ...common, action: "reply", text: "这里我来改。\n\n尾标", ref: "r1", proof: "p1" }]);
});

test("an inbox edit is saved with the message, and the chat sends the edited text", { skip, timeout: 60000 }, async (t) => {
  const page = await openDraft(t, DESKTOP, { href: "#/inbox/larkx/oc_5", target: { ...GROUP, conv: "larkx:oc_5", topic: "" } });
  await page.evaluate(() => {
    const now = hub.reply;
    hub.reply = (body, answer) => { if (!("draft" in body)) return now(body, answer); hub.set({ draft: body.draft }); return answer({ ok: true }); };
    location.hash = "#/inbox/larkx/oc_5?draft=e990001";
  });
  const editor = page.locator('[contenteditable="true"], textarea').filter({ hasText: "今晚 20:00 我来盯" }).first();
  await editor.waitFor();
  await editor.click();
  await page.keyboard.press("End");
  await page.keyboard.type("21:00 换人。");
  await page.waitForFunction(() => hub.calls.some((c) => c.path === "/api/inbox/reminder" && c.body.draft.endsWith("21:00 换人。")));
  await page.evaluate(() => { location.hash = "#/duomu"; });
  await page.waitForFunction(() => document.querySelector(".draft-card .approval-context-text")?.textContent.endsWith("21:00 换人。"));
  await page.click("[data-draft-send]");
  await waitCard(page, ".settled-pill");
  const sent = await page.evaluate(() => hub.calls.filter((c) => c.path === "/api/inbox/reply").map((c) => c.body.text));
  assert.deepEqual(sent, ["收到，今晚 20:00 我来盯。21:00 换人。"]);
});

test("failures, unknown results and what happened meanwhile are told apart", { skip, timeout: 60000 }, async (t) => {
  const page = await openDraft(t, DESKTOP);
  await page.evaluate(() => { hub.reply = (_, answer) => { hub.set({ send: { state: "failed", error: "扩展没在运行，无法发送" } }); return answer({ error: "扩展没在运行，无法发送" }, 409); }; });
  await page.click("[data-draft-send]");
  await waitCard(page, ".draft-hint");
  const failed = await card(page);
  assert.deepEqual([failed.hint, failed.button, failed.disabled], ["没有发出：扩展没在运行，无法发送", "直接发送", false]);

  // Another page took it, and no answer came back there.
  await page.evaluate(() => { hub.reply = (_, answer) => { hub.set({ send: { state: "uncertain" } }); return answer({ error: "x", code: "draft_uncertain" }, 409); }; });
  await page.click("[data-draft-send]");
  await page.waitForFunction(() => !document.querySelector("[data-draft-send]"));
  assert.match((await card(page)).hint, /^不确定有没有发出，请到 飞书 看一眼/);

  // The hub pushes newer drafts with the chat: edited, discarded.
  const other = await openDraft(t, DESKTOP);
  await push(other, { draft: "改过的回复" });
  assert.equal((await card(other)).text, "改过的回复");
  await push(other, { send: { state: "discarded" } });
  const dropped = await card(other);
  assert.deepEqual([dropped.button, dropped.hint, !!dropped.link], [undefined, "草稿已在收件箱放弃", true]);
});

test("the place to send to is known before the click, and the press shows at once", { skip, timeout: 60000 }, async (t) => {
  const page = await openDraft(t, DESKTOP, { href: "#/inbox/larkx/71/6001", target: { ...GROUP, topic: "6001" } }); // not among the latest messages
  await page.waitForFunction(() => hub.lookups.includes("read_message"));
  await settle(page);
  const got = await page.evaluate(async () => {
    const asked = hub.lookups.length;
    document.querySelector("[data-draft-send]").click();
    const label = document.querySelector("[data-draft-send]").textContent;
    await new Promise((r) => setTimeout(r, 300));
    return { label, more: hub.lookups.length - asked, sent: hub.calls.map((c) => [c.path, c.body.reply_to, c.body.reply_mode]) };
  });
  assert.deepEqual(got, { label: "发送中…", more: 0, sent: [["/api/inbox/reply", "6001", "quote"]] });
  await waitCard(page, ".settled-pill");
});

test("a reply made elsewhere is said before the next press sends", { skip, timeout: 60000 }, async (t) => {
  const page = await openDraft(t, DESKTOP);
  await page.evaluate(() => { hub.works = hub.reply; });
  // Meanwhile you answered on your phone: said first, sent only on the next press.
  await page.evaluate(() => {
    hub.reply = (body, answer) => {
      if (body.draft_replied_seen) return hub.works(body, answer);
      hub.set({ replied: true });
      return answer({ error: "起草之后你已经回复过，还要发就再点一次", code: "draft_replied" }, 409);
    };
  });
  await page.click("[data-draft-send]");
  await page.waitForFunction(() => document.querySelector(".draft-hint")?.textContent.includes("起草之后你已经回复过"));
  assert.equal((await card(page)).disabled, false);
  await page.click("[data-draft-send]");
  await waitCard(page, ".settled-pill");
});

test("sending and the message's own buttons share one line, on phones too", { skip, timeout: 60000 }, async (t) => {
  for (const [width, lang] of [[360, "en"], [360, "zh"], [390, "en"], [390, "zh"], [1440, "en"], [1440, "zh"]]) {
    const page = await openDraft(t, { ...(width < 700 ? PHONE : DESKTOP), width }, { lang, entry: { check: true } });
    await page.evaluate(() => { testShared.sup.pending = [{ id: "e990001", at: new Date().toISOString(), summary: "x", check: true }]; testShared.renderSuper({ force: true }); });
    await waitCard(page, ".reply-defer");
    const got = await page.evaluate(() => {
      const msg = document.querySelector('.msg[data-id="e990001"]'), kids = [...msg.querySelectorAll("[data-draft-send], .reply-check > button")].map((x) => x.getBoundingClientRect());
      return { kids: kids.length, rows: new Set(kids.map((r) => Math.round(r.top + r.height / 2))).size, inside: kids.at(-1).right <= innerWidth,
        checks: msg.querySelectorAll(".reply-check").length, link: !!msg.querySelector(".draft-acts > a"), named: kids.length && [...msg.querySelectorAll(".draft-acts button")].every((x) => x.innerText.trim() || x.getAttribute("aria-label") || x.title) };
    });
    assert.deepEqual(got, { kids: 4, rows: 1, inside: true, checks: 1, link: true, named: true }, `${width} ${lang}`);
  }
});

test("only an answer the page knows settles a send; anything else leaves it unknown", { skip, timeout: 120000 }, async (t) => {
  // The press gets this answer; then the hub cannot be asked, or shows an older state.
  const cases = {
    "gateway JSON": { answer: { status: 502, body: '{"error":"Bad Gateway"}' }, offline: true },
    "gateway page": { answer: { status: 502, body: "<h1>Bad Gateway</h1>" } },
    "empty 204": { answer: { status: 204 }, offline: true },
    "empty object": { answer: { status: 200, body: "{}" } },
    "no answer": { offline: true },
    "no answer, older failure": { before: { send: { state: "failed", error: "旧失败", try: 1 } } },
    "said to be unknown": { answer: { status: 502, body: '{"code":"uncertain","error":"unknown"}' }, offline: true },
    "said to be unknown, no state": { answer: { status: 502, body: '{"code":"uncertain","error":"unknown"}' } },
  };
  await Promise.all(Object.entries(cases).map(async ([name, { answer, offline, before }]) => {
    const page = await openDraft(t, DESKTOP, { target: { ...GROUP, ...before } });
    await page.evaluate(({ answer, offline }) => {
      hub.reply = () => {
        hub.offline = !!offline;
        if (!answer) throw new TypeError("Failed to fetch");
        return new Response(answer.body ?? null, { status: answer.status });
      };
    }, { answer, offline });
    await page.click("[data-draft-send]");
    await page.waitForFunction(() => document.querySelector(".draft-hint")?.textContent.startsWith("不确定有没有发出"), null, { timeout: 5000 }).catch(() => {});
    const reads = await page.evaluate(() => {
      hub.offline = false;
      window.dispatchEvent(new Event("online")); // the hub answers again and shows no newer send
      return hub.reads;
    });
    await page.waitForFunction((reads) => hub.reads > reads, reads);
    // Coming back online reloads the chat, which does not hold this message.
    await page.waitForFunction(() => !document.querySelector('.msg[data-id="e990001"]'));
    await page.evaluate(() => hub.show());
    const shown = await card(page);
    assert.match(shown.hint || "", /^不确定有没有发出/, name);
    assert.deepEqual([shown.button, shown.pill], [undefined, undefined], name);
    await page.close();
  }));
  // The hub knows how that very send went.
  for (const [send, want] of [[{ state: "sent", try: 1, at: new Date().toISOString() }, ".settled-pill"], [{ state: "failed", try: 1, error: "GitHub 返回 403" }, "[data-draft-send]:not([disabled])"]]) {
    const other = await openDraft(t, DESKTOP);
    await other.evaluate((send) => { hub.reply = () => { hub.set({ send }); throw new TypeError("Failed to fetch"); }; }, send);
    await other.click("[data-draft-send]");
    await waitCard(other, want);
    assert.equal(await other.evaluate(() => hub.calls.length), 1);
  }
});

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
      assert.deepEqual(await page.locator("[data-draft-waiting] > *").allTextContents(), words);
    }
    await page.evaluate((lang) => DuomuI18n.setLang(lang), lang);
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
  for (const [lang, sent, unclear] of [["zh", "上一份草稿已发出", "上一份可能已发出，请先核对"],
    ["en", "The previous draft was sent", "The previous draft may have been sent. Check before sending this one"]]) {
    for (const [prior, words] of [["sent", sent], ["uncertain", unclear]]) {
      const page = await openDraft(t, PHONE, { ...FLAT, lang, target: { ...FLAT.target, sendable: false, prior }, entry: { check: true } });
      const shown = await card(page);
      assert.deepEqual([shown.button, shown.hint, !!shown.link], [undefined, words, true]);
      if (process.env.SHOT) await page.locator('.msg[data-id="e990001"]').screenshot({ path: `${process.env.SHOT}-${prior}-${lang}.png` });
    }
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
