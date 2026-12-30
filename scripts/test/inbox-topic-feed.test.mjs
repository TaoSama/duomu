import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { readFile } from "node:fs/promises";
import { join } from "node:path";
import { test } from "node:test";

// Run with COLLIE_TEST_CDP and, if needed, COLLIE_TEST_PLAYWRIGHT after scripts/demo.sh.
const endpoint = process.env.COLLIE_TEST_CDP;
const screenshots = process.env.COLLIE_TEST_SCREENSHOTS;
const origin = "https://collie-inbox-test.example";
const contentTypes = {
  html: "text/html; charset=utf-8", js: "text/javascript", css: "text/css",
  svg: "image/svg+xml", png: "image/png", woff2: "font/woff2",
};

function mockTopicGroup() {
  const demoFetch = window.fetch;
  const conv = { id: "larkx:example", chat: "example", ext: "larkx", kind: "group", label: "飞书", name: "示例话题群", unread: 5 };
  const make = (i, kind = "topic") => {
    const text = {
      topic: `示例话题 ${i}\n这是用于验证话题列表的示例内容。`,
      plain: `示例消息 ${i}`,
      recalled: "撤回了一条消息",
      system: "示例系统消息",
    }[kind];
    return {
      id: kind + "-" + i, text,
      at: new Date(Date.UTC(2026, 10, i < 9 ? 27 : 28, 8, i)).toISOString(),
      sender_name: "示例成员 " + (i % 3 + 1),
      sender: "example-" + i % 3,
      ...(kind === "topic" ? {
        thread_id: "thread-" + i,
        subscribed: i === 12,
        view: { kind: "post", title: "示例话题 " + i, nodes: [{ kind: "text", text: "这是用于验证话题列表的示例内容。" }] },
      } : {}),
      ...(["recalled", "system"].includes(kind) ? { view: { kind, nodes: [{ kind: "text", text }] } } : {}),
    };
  };
  let msgs = Array.from({ length: 19 }, (_, i) => make(i, { 9: "system", 15: "recalled", 16: "plain" }[i]));
  Object.assign(msgs[18], {
    text: "[合并转发] 987654321: [富文本]",
    view: { kind: "forward", title: "示例话题转发", forward: { type: "messages", count: 1, entries: [
      { sender_name: "示例作者", text: "复现材料", view: { kind: "post", nodes: [
        { kind: "text", text: "复现材料", tone: "bold" },
        { kind: "image", url: "/api/inbox/media?id=example", text: "示例图片" },
      ] } },
    ] } },
  });
  const topicSource = { stream: "t", account: "example-account", position: 59, badge: 59, last_badge: 59 };
  const commentSource = { stream: "r:thread-32", account: "example-account", position: 0, badge: 1, last_badge: 2 };
  const readGroup = { ...conv, id: "larkx:read", chat: "read", name: "示例已读话题群", unread: 0, read_source: topicSource };
  window.commentWrites = [];
  const plainGroup = { ...conv, id: "larkx:plain", chat: "plain", name: "示例普通群", unread: 20 };
  let readMsgs = Array.from({ length: 60 }, (_, i) => ({
    ...make(i), subscribed: i % 2 === 0,
    ...(i === 32 ? { unread_comments: true, comment_boundary: commentSource } : {}),
    text: "示例话题 " + i + " " + "不同长度的示例内容。".repeat((i % 5) * 6),
  }));
  const system = make(60, "system");
  system.view.nodes[0].text = "A".repeat(160);
  readMsgs.push(system);
  let plainMsgs = Array.from({ length: 60 }, (_, i) => make(i, "plain"));
  window.advancePlainHistory = () => {
    const older = Array.from({ length: 5 }, (_, i) => ({ ...make(i, "plain"), id: "older-" + i }));
    plainMsgs = [...older, ...plainMsgs, make(70, "plain")];
  };
  const readSource = { stream: "m", account: "example-account", position: 26, last_position: 59, badge: 26, last_badge: 65 };
  const pagedGroup = { ...plainGroup, id: "larkx:paged", chat: "paged", name: "示例分页群", unread: 33, app_unread: 33, read_source: readSource };
  window.progressWrites = [];
  const pagedMessages = Array.from({ length: 61 }, (_, i) => ({
    ...make(i, "plain"), inbox_position: { stream: "m", position: i, badge: i, badged: true, proof: "example-proof" },
  }));
  let pagingRequests = 0, pagedOffset = 48;
  window.slidePagedWindow = () => {
    pagedOffset++;
    readSource.last_position++;
    readSource.last_badge++;
    pagedGroup.app_unread++;
    pagedGroup.unread++;
  };
  const shortGroup = { ...plainGroup, id: "larkx:short", chat: "short", name: "示例短历史群", unread: 0 };
  const seen = new Set();
  const conversations = [conv, readGroup, plainGroup, pagedGroup, shortGroup];
  const current = (c) => ({ ...c, unread: seen.has(c.id) ? 0 : c.unread });
  const json = (data) => new Response(JSON.stringify(data), { headers: { "Content-Type": "application/json" } });
  window.fetch = async (input, init) => {
    const url = new URL(input, location.href);
    if (url.pathname === "/api/inbox") {
      const snapshot = conversations.map(current);
      if (window.holdNextInboxList) {
        window.holdNextInboxList = false;
        await new Promise((resolve) => { window.releaseInboxList = resolve; });
      }
      return json({ convs: snapshot });
    }
    if (url.pathname === "/api/inbox/read-through") {
      const { position } = JSON.parse(init.body);
      if (position.stream === commentSource.stream) {
        window.commentWrites.push(position.badge);
        readGroup.read_topics = { [position.stream]: position };
        return json({ conv: current(readGroup) });
      }
      window.progressWrites.push(position.badge);
      pagedGroup.read_through = position;
      pagedGroup.unread = Math.min(readSource.last_badge - position.badge, readSource.last_position - position.position);
      return json({ conv: current(pagedGroup) });
    }
    if (url.pathname === "/api/inbox/lark-action") {
      const { action, thread_id } = JSON.parse(init.body);
      if (action === "topic" && thread_id === "thread-32") {
        const root = readMsgs.find((m) => m.thread_id === thread_id);
        return json({ msgs: [root, { ...make(63, "plain"), thread_id, root_id: root.id, text: "示例未读评论",
          inbox_position: { stream: commentSource.stream, position: 1, badge: 2, badged: true, proof: "example-comment-proof" } }] });
      }
      if (action !== "topic") (window.topicActions ||= []).push(action);
      return json({ msgs: [] });
    }
    if (url.pathname === "/api/inbox/conv") {
      if (init?.method === "POST") {
        const c = conversations.find((x) => x.id === JSON.parse(init.body).id);
        if (c === conv) {
          window.topicSeenRequests = (window.topicSeenRequests || 0) + 1;
          if (window.holdTopicSeen) await new Promise((resolve) => { window.releaseTopicSeen = resolve; });
          window.topicSeen = true;
        }
        seen.add(c.id);
        if (c === plainGroup) window.plainSeen = true;
        return json({ conv: current(c) });
      }
      const id = url.searchParams.get("id");
      if (id === pagedGroup.id) {
        if (url.searchParams.get("before") === "m:48") {
          if (++pagingRequests === 1) return new Response(JSON.stringify({ error: "示例网络中断" }), { status: 502 });
          if (pagingRequests === 2) await new Promise((resolve) => { window.releaseOlder = resolve; });
          const pending = pagingRequests === 2;
          const docs = { kind: "post", nodes: [{
            kind: "link-card", url: "https://example.feishu.cn/docx/example", tone: "docx", name: "飞书文档",
            text: pending ? "飞书文档" : "历史记录 · 联调纪要",
          }] };
          const older = pagedMessages.slice(24, 48).map((m) => m.id === "plain-28" ? { ...m, view: docs } : m);
          return json({ msgs: older, history: { next: "m:24", preview_pending: pending } });
        }
        if (url.searchParams.get("before") === "m:24") return new Response(
          JSON.stringify({ code: "history_cursor", error: "历史位置已失效，请重新打开会话" }), { status: 409 });
        return json({ conv: current(pagedGroup), msgs: pagedMessages.slice(pagedOffset, pagedOffset + 12), lark: { topic_mode: false },
          history: { next: "m:" + pagedOffset, read: readSource } });
      }
      if (id === shortGroup.id) return url.searchParams.get("before")
        ? json({ msgs: pagedMessages.slice(0, 55), history: {} })
        : json({ conv: shortGroup, msgs: pagedMessages.slice(55, 60), history: { next: "m:55" } });
      if (id === plainGroup.id) return json({ conv: plainGroup, msgs: plainMsgs });
      if (window.delayTopicFeed === id) {
        await new Promise((resolve) => { window.releaseTopicFeed = resolve; });
        window.delayTopicFeed = "";
        if (id === readGroup.id) readMsgs = [...readMsgs, make(61)];
        else msgs = [...msgs, make(19)];
      }
      return json(id === readGroup.id
        ? { conv: readGroup, msgs: readMsgs, lark: { topic_mode: true }, history: { read: topicSource } }
        : { conv, msgs, lark: { topic_mode: true } });
    }
    return demoFetch(input, init);
  };
}

test("mobile topic feed spaces mixed messages and restores its place on return", { skip: !endpoint }, async () => {
  const require = createRequire(import.meta.url);
  const { chromium } = require(process.env.COLLIE_TEST_PLAYWRIGHT || "playwright");
  const browser = await chromium.connectOverCDP(endpoint, { noDefaults: true });
  try {
    const viewport = { width: 390, height: 844 };
    const context = await browser.newContext({ viewport, locale: "zh-CN", isMobile: true, hasTouch: true, reducedMotion: "reduce", serviceWorkers: "block" });
    try {
      await routeDemo(context, mockTopicGroup);
      const page = await context.newPage();
      const cdp = await context.newCDPSession(page);
      const touch = (type, touchPoints) => cdp.send("Input.dispatchTouchEvent", { type, touchPoints });
      await page.goto(origin + "/#/auto");
      await page.addStyleTag({ content: ".demo-badge { display: none; }" });
      const closeConversation = () => page.getByRole("button", { name: "返回会话列表", exact: true }).tap();
      const holdList = async () => {
        await page.evaluate(() => { window.releaseInboxList = null; window.holdNextInboxList = true; });
        await page.waitForFunction(() => window.releaseInboxList);
      };
      const releaseList = () => page.evaluate(() => window.releaseInboxList());
      const topicGroup = page.getByText("示例话题群", { exact: true });
      await topicGroup.waitFor();
      await holdList();
      await page.evaluate(() => { window.holdTopicSeen = true; });
      await topicGroup.tap();
      const feed = page.getByRole("list", { name: "话题列表" });
      await feed.locator("[data-unread-anchor]").waitFor({ state: "attached" });
      assert.ok(await feed.locator(".conv-day").count());
      assert.equal(await feed.locator(".conv-sys").textContent(), "示例系统消息");
      assert.equal(await feed.locator('[data-msg-id="recalled-15"] .conv-bubble').textContent(), "撤回了一条消息");
      const atFeedLatest = () => feed.evaluate((el) => el.scrollHeight - el.clientHeight - el.scrollTop < 1);
      const atUnreadStart = () => feed.evaluate((el) => {
        const marker = el.querySelector("[data-unread-anchor]");
        return Math.abs(marker.getBoundingClientRect().top - el.getBoundingClientRect().top - 12) < 1;
      });
      assert.ok(await atUnreadStart(), "opening a topic group starts at the first unread topic");
      const feedIDs = await feed.locator("[data-msg-id]").evaluateAll((rows) => rows.map((row) => row.dataset.msgId));
      assert.equal(feedIDs[0], "topic-0");
      assert.equal(feedIDs.at(-1), "topic-18");

      const reopenTopic = async () => {
        await closeConversation();
        await topicGroup.tap();
        await feed.waitFor();
        return { atLatest: await atFeedLatest(), unread: !!await feed.locator("[data-unread-anchor]").count() };
      };
      await page.waitForFunction(() => window.releaseTopicSeen);
      if (screenshots) await page.screenshot({ path: join(screenshots, "topic-unread-start-mobile.png") });
      const unreadJump = page.getByRole("button", { name: "5 个未读话题" });
      const latestJump = page.getByRole("button", { name: "跳到最新消息" });
      await feed.evaluate((el) => { el.scrollTop = 0; });
      await unreadJump.waitFor();
      assert.ok(await unreadJump.evaluate((el) => el.classList.contains("below")), "arrow points down to unread");
      if (screenshots) await page.screenshot({ path: join(screenshots, "topic-unread-down-mobile.png") });
      await unreadJump.tap();
      assert.ok(await atUnreadStart());
      await latestJump.tap();
      assert.ok(await atFeedLatest());
      await unreadJump.waitFor();
      assert.ok(await unreadJump.evaluate((el) => !el.classList.contains("below")), "arrow points up to unread");
      if (screenshots) await page.screenshot({ path: join(screenshots, "topic-unread-up-mobile.png") });
      await unreadJump.tap();
      assert.ok(await atUnreadStart());
      assert.deepEqual(await reopenTopic(), { atLatest: true, unread: false }, "reopening during the read write stays at the latest card");
      assert.equal(await page.evaluate(() => window.topicSeenRequests), 1);
      await page.evaluate(() => { window.holdTopicSeen = false; window.releaseTopicSeen(); });
      await page.waitForFunction(() => window.topicSeen);
      const reopenedTopic = await reopenTopic();
      if (screenshots) await page.screenshot({
        path: join(screenshots, "topic-reopen.png"),
        style: ".demo-badge { visibility: hidden; }",
      });
      await releaseList();
      assert.deepEqual(reopenedTopic, { atLatest: true, unread: false }, "a read topic feed should reopen at its latest card");

      const forward = feed.locator("[data-lark-forward-view]");
      assert.match(await forward.textContent(), /示例作者.*复现材料/s);
      assert.doesNotMatch(await feed.locator('[data-msg-id="topic-18"]').textContent(), /987654321|\[富文本\]/);
      if (screenshots) await page.screenshot({ path: join(screenshots, "topic-forward-card.png") });
      await forward.tap();
      const forwarded = page.getByRole("dialog", { name: "合并转发详情" });
      assert.match(await forwarded.locator("strong").textContent(), /复现材料/);
      await page.waitForFunction(() => document.querySelector(".im-forward-dialog .im-image")?.naturalWidth > 0);
      if (screenshots) await page.screenshot({ path: join(screenshots, "topic-forward-detail.png") });
      await forwarded.getByRole("button", { name: "关闭详情" }).tap();

      for (const skin of ["linear", "codex", "kami", ""]) {
        for (const theme of ["dark", "light"]) {
          await page.evaluate(({ skin, theme }) => {
            document.documentElement.dataset.theme = theme;
            if (skin) document.documentElement.dataset.skin = skin;
            else delete document.documentElement.dataset.skin;
          }, { skin, theme });
          const gaps = await feed.evaluate((el) => {
            const bounds = (row) => {
              if (!row.matches(".conv-msg")) return row.getBoundingClientRect();
              return {
                top: row.querySelector(".conv-ava").getBoundingClientRect().top,
                bottom: row.querySelector(".conv-bubble").getBoundingClientRect().bottom,
              };
            };
            const rows = [...el.children];
            return rows.slice(1).map((row, i) => bounds(row).top - bounds(rows[i]).bottom);
          });
          assert.ok(gaps.length > 5);
          assert.ok(gaps.every((gap) => gap === 10), `${skin || "default"}/${theme}: ${gaps}`);
        }
      }
      if (screenshots) {
        await feed.evaluate((el) => { el.scrollTop = 0; });
        await page.screenshot({
          path: join(screenshots, "inbox-topic-fix-mobile.png"),
          animations: "disabled",
          style: ".demo-badge { visibility: hidden; }",
          });
      }

      const card = feed.locator('[data-msg-id="topic-12"] h3 button');
      const position = (id = "topic-12") => feed.evaluate((el, id) => ({
        top: el.scrollTop,
        cardY: el.querySelector(`[data-msg-id="${id}"]`).getBoundingClientRect().top - el.getBoundingClientRect().top,
      }), id);
      // Opening a conversation animates the page padding, which rewraps the cards while it runs.
      const settle = () => page.waitForFunction(async () => {
        await Promise.allSettled(document.querySelector("#auto-body").getAnimations().map((a) => a.finished));
        await new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
        return true;
      });
      const centerTopic = async (id) => {
        await page.waitForFunction((id) => {
          const list = document.querySelector(".lark-topic-feed");
          const card = list?.querySelector(`[data-msg-id="${id}"] h3 button`);
          if (!card) return false;
          card.scrollIntoView({ block: "center" });
          return list.scrollTop > 0;
        }, id);
        await settle();
      };
      await centerTopic("topic-12");
      const before = await position();
      assert.ok(before.top > 0);
      const detail = page.getByRole("list", { name: "话题详情" });
      await feed.locator('[data-msg-id="topic-12"] .lark-topic-content').tap();
      await settle();
      const openedByBody = await detail.isVisible();
      if (screenshots) await page.screenshot({
        path: join(screenshots, "topic-body-tap.png"),
        style: ".demo-badge { visibility: hidden; }",
      });
      if (!openedByBody) await card.tap();
      await detail.waitFor();
      await page.evaluate(() => { window.delayTopicFeed = "larkx:example"; });
      await page.waitForFunction(() => window.releaseTopicFeed);
      await page.goBack();
      await feed.waitFor();
      assert.deepEqual(await position(), before);
      assert.ok(await card.evaluate((el) => el === document.activeElement), "history back restores the opening title");

      await page.evaluate(() => window.releaseTopicFeed());
      await feed.locator('[data-msg-id="topic-19"]').waitFor({ state: "attached" });
      const refreshed = await position();
      assert.equal(refreshed.top, before.top);
      assert.ok(Math.abs(refreshed.cardY - before.cardY) < 1);

      await card.tap();
      await detail.waitFor();
      await page.getByRole("button", { name: "返回会话", exact: true }).tap();
      await feed.waitFor();
      assert.deepEqual(await position(), refreshed);
      await page.getByRole("button", { name: "返回会话列表", exact: true }).tap();
      await page.getByText("示例话题群", { exact: true }).tap();
      await feed.waitFor();
      assert.equal(await feed.locator("[data-unread-anchor]").count(), 0);
      assert.ok(await atFeedLatest());

      await closeConversation();
      await page.getByText("示例已读话题群", { exact: true }).tap();
      const readCard = feed.locator('[data-msg-id="topic-32"] h3 button');
      await centerTopic("topic-32");
      const readBefore = await position("topic-32");
      assert.ok(readBefore.top > 3000);
      assert.equal(await feed.locator("[data-unread-anchor]").count(), 0);
      await readCard.tap();
      await detail.waitFor();
      await page.getByText("示例未读评论", { exact: true }).evaluate((el) => el.scrollIntoView({ block: "center" }));
      await page.waitForFunction(() => window.commentWrites.length > 0);
      assert.deepEqual(await page.evaluate(() => window.commentWrites), [2], "comment uses its own read stream");
      await page.evaluate(() => {
        window.releaseTopicFeed = null;
        window.delayTopicFeed = "larkx:read";
      });
      await page.waitForFunction(() => window.releaseTopicFeed);
      await page.goBack();
      await feed.waitFor();
      await settle();
      const readBack = await position("topic-32");
      assert.equal(await feed.getByText("有未读评论").count(), 0);
      assert.ok(Math.abs(readBack.top - readBefore.top) < 1, `read topic scrollTop: ${readBefore.top} → ${readBack.top}`);
      assert.ok(Math.abs(readBack.cardY - readBefore.cardY) < 1, `read topic y: ${readBefore.cardY} → ${readBack.cardY}`);
      await page.evaluate(() => window.releaseTopicFeed());
      await feed.locator('[data-msg-id="topic-61"]').waitFor({ state: "attached" });
      await settle();
      const readRefreshed = await position("topic-32");
      assert.ok(Math.abs(readRefreshed.top - readBefore.top) < 1);
      assert.ok(Math.abs(readRefreshed.cardY - readBefore.cardY) < 1);
      assert.ok(await feed.evaluate((el) => el.scrollWidth <= el.clientWidth));
      await page.getByRole("button", { name: "我订阅的" }).tap();
      await centerTopic("topic-26");
      const subscribedPlace = await position("topic-26");
      await page.getByRole("button", { name: "全部", exact: true }).tap();
      assert.deepEqual(await position("topic-32"), readRefreshed);
      await page.getByRole("button", { name: "我订阅的" }).tap();
      assert.deepEqual(await position("topic-26"), subscribedPlace);
      if (screenshots) await page.screenshot({
        path: join(screenshots, "topic-subscribed-position-mobile.png"),
        style: ".demo-badge { visibility: hidden; }",
      });

      await closeConversation();
      await holdList();
      await page.getByText("示例普通群", { exact: true }).tap();
      const plainFeed = page.getByRole("list", { name: "最近消息" });
      await plainFeed.locator("[data-unread-anchor]").waitFor({ state: "attached" });
      const plainBottom = await plainFeed.evaluate((el) => el.scrollHeight - el.clientHeight - el.scrollTop);
      assert.ok(plainBottom < 1, `plain conversation is ${plainBottom}px from the bottom`);
      const jump = page.getByRole("button", { name: "20 条未读" });
      await jump.waitFor();
      await jump.tap();
      await page.waitForFunction(() => {
        const el = document.querySelector(".conv-msgs");
        const y = el.querySelector("[data-unread-anchor]").getBoundingClientRect().top - el.getBoundingClientRect().top;
        return y >= 0 && y < 30;
      });
      await page.getByRole("button", { name: "跳到最新消息" }).tap();
      const atLatest = () => plainFeed.evaluate((el) => el.scrollHeight - el.clientHeight - el.scrollTop < 1);
      assert.ok(await atLatest());
      await page.waitForFunction(() => window.plainSeen);
      await closeConversation();
      await page.getByText("示例普通群", { exact: true }).tap();
      await plainFeed.waitFor();
      await settle();
      if (screenshots) await page.screenshot({
        path: join(screenshots, "ordinary-reopen.png"),
        style: ".demo-badge { visibility: hidden; }",
      });
      assert.equal(await plainFeed.locator("[data-unread-anchor]").count(), 0, "the acknowledged unread marker must not come back");
      assert.ok(await atLatest());
      assert.ok(openedByBody, "a tap on the topic preview opens its detail");
      await releaseList();

      const plainPosition = () => plainFeed.evaluate((el) => {
        const first = el.querySelector('[data-msg-id="plain-32"]');
        return first.getBoundingClientRect().top - el.getBoundingClientRect().top;
      });
      await plainFeed.locator('[data-msg-id="plain-32"]').evaluate((el) => el.scrollIntoView({ block: "start" }));
      const plainY = await plainPosition();
      await page.evaluate(() => window.advancePlainHistory());
      await plainFeed.locator('[data-msg-id="plain-70"]').waitFor({ state: "attached" });
      assert.ok(Math.abs((await plainPosition()) - plainY) < 1, "history inserted above keeps the same message in view");

      await closeConversation();
      await page.getByText("示例短历史群").tap();
      const shortAnchor = plainFeed.locator('[data-msg-id="plain-55"]');
      await shortAnchor.waitFor();
      assert.ok(await plainFeed.evaluate((el) => el.scrollHeight === el.clientHeight), "initial history fits within the viewport");
      const shortOffset = () => shortAnchor.evaluate((el) => el.getBoundingClientRect().top - el.parentElement.getBoundingClientRect().top);
      const originalOffset = await shortOffset();
      await plainFeed.getByRole("button", { name: "加载更早消息" }).tap();
      await plainFeed.locator('[data-msg-id="plain-0"]').waitFor({ state: "attached" });
      assert.ok(Math.abs(await shortOffset() - originalOffset) < 1, "paging a short history preserves its message anchor");
      if (screenshots) await page.screenshot({ path: join(screenshots, "history-short-page-anchor-mobile.png") });
      const tailSize = () => plainFeed.evaluate((el) => parseFloat(el.style.getPropertyValue("--inbox-history-tail")) || 0);
      const initialTail = await tailSize();
      assert.ok(initialTail > 0, "paging reserves space to keep the original anchor");
      await latestJump.waitFor({ state: "hidden", timeout: 3000 });
      const shortViewport = await plainFeed.boundingBox();
      await page.mouse.move(shortViewport.x + shortViewport.width / 2, shortViewport.y + shortViewport.height / 2);
      await page.mouse.wheel(0, -initialTail - 160);
      await latestJump.waitFor({ timeout: 3000 });
      assert.equal(await tailSize(), initialTail, "scrolling into older messages keeps the available space");
      const x = shortViewport.x + shortViewport.width / 2;
      const y = shortViewport.y + shortViewport.height * .8;
      await touch("touchStart", [{ x, y }]);
      for (let step = 1; step <= 8; step++) {
        await touch("touchMove", [{ x, y: y - step * shortViewport.height * .075 }]);
      }
      await touch("touchEnd", []);
      await page.waitForFunction(() => {
        const list = document.querySelector(".conv-msgs");
        return !list.style.getPropertyValue("--inbox-history-tail") &&
          list.scrollHeight - list.clientHeight - list.scrollTop <= 1;
      }, undefined, { timeout: 3000 });
      await latestJump.waitFor({ state: "hidden", timeout: 3000 });
      if (screenshots) await page.screenshot({ path: join(screenshots, "history-short-page-bottom-mobile.png") });

      await closeConversation();
      await page.getByText("示例分页群").tap();
      await plainFeed.getByText("示例消息 48", { exact: true }).waitFor();
      assert.equal(await plainFeed.locator("[data-unread-anchor]").count(), 0, "no guessed unread divider");
      const older = plainFeed.getByRole("button", { name: /加载更早/ });
      const viewportBox = await plainFeed.boundingBox();
      await page.mouse.move(viewportBox.x + viewportBox.width / 2, viewportBox.y + viewportBox.height / 2);
      await page.mouse.wheel(0, -2400);
      await plainFeed.getByText("示例网络中断").waitFor();
      if (screenshots) await page.screenshot({ path: join(screenshots, "history-auto-load-retry-mobile.png") });
      await plainFeed.getByRole("button", { name: "重试加载更早消息" }).tap();
      await plainFeed.getByRole("button", { name: "加载中…" }).waitFor();
      await page.evaluate(() => window.slidePagedWindow());
      await plainFeed.getByText("示例消息 60", { exact: true }).waitFor({ state: "attached" });
      const anchorRow = plainFeed.locator('[data-msg-id="plain-50"]');
      await anchorRow.evaluate((row) => {
        row.scrollIntoView({ block: "start" });
        window.anchorRow = row;
        window.messageScroller = row.parentElement;
        window.anchorOffset = row.getBoundingClientRect().top - row.parentElement.getBoundingClientRect().top;
      });
      await page.evaluate(() => window.releaseOlder());
      await plainFeed.getByText("第一条未读消息").waitFor({ state: "attached" });
      assert.ok(await anchorRow.evaluate((row) => row === window.anchorRow && row.parentElement === window.messageScroller &&
        Math.abs(row.getBoundingClientRect().top - row.parentElement.getBoundingClientRect().top - window.anchorOffset) < 1));
      assert.equal(await plainFeed.locator("[data-unread-anchor] + [data-msg-id]").getAttribute("data-msg-id"), "plain-27");
      assert.equal(await plainFeed.locator('[data-msg-id="plain-48"]').count(), 1);
      const doc = plainFeed.locator('[data-msg-id="plain-28"] .im-link-card');
      await doc.getByText("历史记录 · 联调纪要").waitFor({ state: "attached" });
      assert.ok(await anchorRow.evaluate((row) => row === window.anchorRow && Math.abs(
        row.getBoundingClientRect().top - row.parentElement.getBoundingClientRect().top - window.anchorOffset) < 1),
      "hydrating an older preview keeps the reading position");
      if (screenshots) {
        await doc.evaluate((el) => el.scrollIntoView({ block: "center" }));
        await page.screenshot({ path: join(screenshots, "history-doc-preview.png") });
        await plainFeed.getByText("第一条未读消息").evaluate((el) => el.scrollIntoView({ block: "center" }));
        await page.screenshot({ path: join(screenshots, "history-exact-unread-mobile.png"), style: ".demo-badge { visibility: hidden; }" });
      }
      assert.deepEqual(await page.evaluate(() => window.progressWrites), [], "latest view cannot skip unread history");
      await page.evaluate(() => {
        Object.defineProperty(document, "visibilityState", { configurable: true, get: () => "hidden" });
        document.dispatchEvent(new Event("visibilitychange"));
      });
      await plainFeed.getByText("第一条未读消息").evaluate((el) => el.scrollIntoView({ block: "start" }));
      await page.waitForTimeout(450);
      assert.deepEqual(await page.evaluate(() => window.progressWrites), [], "background view cannot acknowledge messages");
      await page.evaluate(() => {
        window.pagedListRow = document.querySelector('[data-conv="larkx:paged"]');
        delete document.visibilityState;
        document.dispatchEvent(new Event("visibilitychange"));
      });
      await page.waitForFunction(() => window.progressWrites.length > 0);
      const visibleBadge = await page.evaluate(() => window.progressWrites[0]);
      assert.ok(visibleBadge >= 27 && visibleBadge < 48, `acknowledged only visible history, got ${visibleBadge}`);
      await page.waitForFunction((next) => document.querySelector("[data-unread-anchor] + [data-msg-id]")?.dataset.msgId === "plain-" + next,
        visibleBadge + 1);
      assert.ok(await page.locator('[data-conv="larkx:paged"]').evaluate((row, badge) =>
        row === window.pagedListRow && row.querySelector(".inbox-unread")?.textContent === String(60 - badge),
        visibleBadge), "a visible-read receipt updates the existing list row immediately");
      if (screenshots) await page.screenshot({
        path: join(screenshots, "read-visible-progress-mobile.png"),
        style: ".demo-badge { visibility: hidden; }",
      });
      const latest = plainFeed.locator('[data-msg-id="plain-59"] .conv-bubble');
      await latest.evaluate((row) => row.scrollIntoView({ block: "end" }));
      await latest.dispatchEvent("contextmenu");
      await page.getByRole("dialog", { name: "消息操作" }).getByRole("button", { name: "读到这里" }).tap();
      await page.waitForFunction(() => window.progressWrites.at(-1) === 59);
      await older.tap();
      await plainFeed.getByText("历史位置已失效，请重新打开会话").waitFor();
      assert.equal(await older.count(), 0);
      assert.equal(await anchorRow.count(), 1);

      const larkBadge = page.locator('[data-inbox-channel="larkx"] .inbox-ch-n');
      const unreadBadge = page.locator('[data-inbox-sub="unread"] .inbox-nav-n');
      const pagedBadge = page.locator('[data-conv="larkx:paged"] .inbox-unread');
      assert.equal(await larkBadge.textContent(), "1");
      assert.equal(await unreadBadge.textContent(), "1");
      assert.equal(await pagedBadge.textContent(), "1");
      const tail = plainFeed.locator('[data-msg-id="plain-60"]');
      await tail.evaluate((row) => row.scrollIntoView({ block: "end" }));
      await page.waitForFunction(() => window.progressWrites.at(-1) === 60);
      await larkBadge.waitFor({ state: "detached" });
      assert.equal(await unreadBadge.textContent(), "0");
      assert.equal(await pagedBadge.count(), 0);
      await closeConversation();
      if (screenshots) await page.screenshot({ path: join(screenshots, "unread-cleared-list-mobile.png") });
      await page.getByText("示例话题群", { exact: true }).tap();
      await page.getByRole("button", { name: "我订阅的" }).tap();
      const subscribed = feed.locator('[data-msg-id="topic-12"]');
      await subscribed.locator(".conv-ava").tap();
      assert.equal(await detail.isVisible(), false);
      await subscribed.getByRole("button", { name: "点赞" }).tap();
      assert.equal(await detail.isVisible(), false);
      await subscribed.getByRole("button", { name: "已订阅" }).tap();
      assert.equal(await detail.isVisible(), false);
      assert.deepEqual(await page.evaluate(() => window.topicActions), ["reaction", "subscribe"]);
      await subscribed.getByRole("button", { name: "转发" }).tap();
      await page.getByRole("dialog").getByRole("button", { name: "取消" }).tap();

      const preview = subscribed.locator(".lark-topic-content");
      const box = await preview.boundingBox();
      const point = { x: Math.round(box.x + box.width / 2), y: Math.round(box.y + box.height / 2) };
      await touch("touchStart", [point]);
      await touch("touchMove", [{ ...point, x: point.x + 45 }]);
      await touch("touchEnd", []);
      assert.equal(await detail.isVisible(), false, "horizontal swipe must not open the topic");
      await touch("touchStart", [point]);
      await page.getByRole("dialog", { name: "消息操作" }).waitFor();
      await touch("touchEnd", []);
      assert.equal(await detail.isVisible(), false, "long press opens the menu without navigating");
      await page.keyboard.press("Escape");
      await preview.tap();
      await detail.waitFor();
      const backToFeed = () => page.getByRole("button", { name: "返回会话", exact: true }).tap();
      await backToFeed();

      const title = subscribed.locator("h3 button");
      const selectText = (locator) => locator.evaluate((el) => {
        const range = document.createRange();
        range.selectNodeContents(el);
        const selection = window.getSelection();
        selection.removeAllRanges();
        selection.addRange(range);
      });
      await selectText(page.locator(".conv-title-name"));
      await title.click();
      await detail.waitFor();
      await backToFeed();
      await selectText(preview);
      await preview.dispatchEvent("click", { bubbles: true, detail: 1 });
      assert.equal(await detail.isVisible(), false, "selection in the card prevents navigation from its body");
      await title.dispatchEvent("click", { bubbles: true, detail: 1 });
      await detail.waitFor();
      await backToFeed();
      await page.evaluate(() => window.getSelection().removeAllRanges());

      const slowTap = async (target) => {
        const box = await target.boundingBox();
        await touch("touchStart", [{ x: Math.round(box.x + box.width / 2), y: Math.round(box.y + box.height / 2) }]);
        await page.waitForTimeout(550); // Exercise a touch held beyond the 470 ms menu threshold.
        await touch("touchEnd", []);
        await detail.waitFor();
        await backToFeed();
      };
      await slowTap(title);

      const body = subscribed.locator(".lark-topic-body");
      await body.evaluate((el) => { el.removeAttribute("data-lark-message"); });
      await slowTap(preview); // A card without a message menu still opens on release.
      await body.press("Shift+F10");
      await page.getByRole("dialog", { name: "消息操作" }).waitFor();
      await page.keyboard.press("Escape");
      await body.press("Enter");
      await detail.waitFor();
      await backToFeed();
      await subscribed.getByRole("button", { name: "评论", exact: true }).tap();
      await detail.waitFor();
      assert.ok(await page.locator("[data-conv-input]").evaluate((el) => el === document.activeElement));
    } finally {
      await context.close();
    }
  } finally {
    await browser.close();
  }
});

async function routeDemo(context, mock) {
  await context.route("**/*", async (route) => {
    const url = new URL(route.request().url());
    if (url.origin !== origin) return route.abort();
    if (url.pathname === "/api/inbox/media") return route.fulfill({
      contentType: "image/svg+xml",
      body: '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 320 120"><rect width="320" height="120" fill="#edf3fc"/><text x="20" y="66" font-size="18" fill="#164a98">示例图片</text></svg>',
    });
    const path = url.pathname === "/" ? "index.html" : url.pathname.slice(1);
    const contentType = contentTypes[path.split(".").pop()];
    if (!/^[-\w./]+$/.test(path) || path.includes("..") || !contentType) return route.fulfill({ status: 404 });
    try {
      const body = await readFile(new URL("../../docs/demo/" + path, import.meta.url));
      return route.fulfill({
        contentType,
        body: path === "demo.js" ? body.toString() + "\n(" + mock.toString() + ")();" : body,
      });
    } catch (error) {
      if (error.code !== "ENOENT") throw error;
      return route.fulfill({ status: 404 });
    }
  });
}

function mockLatestTopic() {
  const demoFetch = window.fetch;
  const root = { id: "101", root_id: "101", thread_id: "201", text: "发布计划与风险确认", reply_count: 29,
    at: "2026-12-16T06:00:00Z", sender: "12", sender_name: "示例成员" };
  const rows = Array.from({ length: 29 }, (_, i) => ({ id: String(300 + i), thread_id: "201", root_id: "101",
    sender: String(10 + i % 2), sender_name: "示例成员 " + (i % 2 + 1),
    at: new Date(Date.UTC(2026, 11, 17, 6, i)).toISOString(),
    text: "评论 " + (i + 1) + "。已更新回归清单，新版本可以开始核对。".repeat(3),
  }));
  const target = rows[19];
  target.text = "最新提醒：回归完成，请核对发布窗口。";
  const base = { ext: "larkx", kind: "group", label: "飞书", last_at: target.at, send_as: "self" };
  const ordinary = { ...base, id: "larkx:plain", chat: "plain", name: "示例普通群", preview: "普通群消息" };
  const comment = { ...base, id: "larkx:comment", chat: "comment", name: "示例评论群", preview: target.text, unread: 1,
    latest_topic: { thread_id: root.thread_id, root_id: root.id, message_id: target.id } };
  const topic = { ...comment, id: "larkx:topic", chat: "topic", name: "示例话题群", topic_group: true };
  const json = (data) => new Response(JSON.stringify(data), { headers: { "Content-Type": "application/json" } });
  window.fetch = async (input, init) => {
    const url = new URL(input, location.href);
    if (url.pathname === "/api/inbox") return json({ convs: [comment, topic, ordinary] });
    if (url.pathname === "/api/inbox/conv") {
      const id = url.searchParams.get("id") || JSON.parse(init.body).id;
      const conv = [comment, topic, ordinary].find((row) => row.id === id);
      const plain = { id: "500", at: root.at, sender_name: "示例成员", text: "普通群消息" };
      // In the topic group the root is older than the first page.
      const msgs = conv === ordinary ? [plain] : conv === comment ? [root, plain, target] : [plain, target];
      return json({ conv, msgs, lark: { topic_mode: !!conv.topic_group } });
    }
    if (url.pathname === "/api/inbox/lark-action") {
      const query = JSON.parse(init.body);
      if (query.thread_id !== root.thread_id || query.message_id !== root.id ||
          (query.comment_id && query.comment_id !== target.id)) return json({ msgs: [] });
      return json({ msgs: [root, ...rows] });
    }
    return demoFetch(input, init);
  };
}

for (const mobile of [false, true]) {
  test(`latest Feishu comment opens and scrolls to the specified row on ${mobile ? "mobile" : "desktop"}`, { skip: !endpoint }, async () => {
    const require = createRequire(import.meta.url);
    const { chromium } = require(process.env.COLLIE_TEST_PLAYWRIGHT || "playwright");
    const browser = await chromium.connectOverCDP(endpoint, { noDefaults: true });
    const viewport = mobile ? { width: 390, height: 844 } : { width: 1440, height: 900 };
    const context = await browser.newContext({ viewport, locale: "zh-CN", isMobile: mobile, hasTouch: mobile, deviceScaleFactor: 2, serviceWorkers: "block" });
    try {
      await routeDemo(context, mockLatestTopic);
      const page = await context.newPage();
      const pageErrors = [];
      page.on("pageerror", (error) => pageErrors.push(error.message));
      await page.goto(origin + "/#/auto");
      await page.addStyleTag({ content: ".demo-badge { display: none; }" });
      for (const group of ["comment", "topic"]) {
        const row = page.locator(`[data-conv="larkx:${group}"]`);
        await (mobile ? row.tap() : row.click());
        const list = page.locator("#inbox-detail .lark-topic-list");
        const target = list.locator('[data-msg-id="319"].flash');
        await target.waitFor();
        await page.waitForFunction(() => {
          const list = document.querySelector("#inbox-detail .lark-topic-list");
          const row = list?.querySelector('[data-msg-id="319"]');
          if (!row) return false;
          const box = list.getBoundingClientRect(), comment = row.getBoundingClientRect();
          return list.scrollTop > 0 && comment.top >= box.top && comment.bottom <= box.bottom;
        });
        assert.equal(await page.evaluate(() => devicePixelRatio), 2);
        assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), viewport.width);
        if (screenshots) await page.screenshot({ path: join(screenshots, `latest-comment-${group}-${mobile ? "mobile" : "desktop"}@2x.png`) });
        await page.locator("[data-lark-back]").click();
        await page.locator("#inbox-detail .conv-msgs").waitFor();
        await page.locator("#inbox-detail .conv-msgs").getByText("普通群消息").waitFor();
        assert.equal(await page.locator('#inbox-detail [data-msg-id="319"]').count(), 0);
        if (group === "comment") {
          assert.match(await page.locator("#inbox-detail .lark-topic-link").innerText(), /29/);
          assert.match(await page.locator("#inbox-detail .lark-topic-link").getAttribute("title"), /回归完成/);
        }
        if (mobile) await page.getByRole("button", { name: "返回会话列表", exact: true }).tap();
      }
      await page.locator('[data-conv="larkx:plain"]').click();
      await page.locator("#inbox-detail .conv-msgs").getByText("普通群消息").waitFor();
      assert.equal(await page.locator("#inbox-detail .lark-topic-conv").count(), 0);
      assert.deepEqual(pageErrors, []);
    } finally {
      await context.close();
      await browser.close();
    }
  });
}
