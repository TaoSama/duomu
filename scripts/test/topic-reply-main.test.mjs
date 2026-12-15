import test from "node:test";
import assert from "node:assert/strict";
import { createTopicReplyHarness, readWeb } from "./topic-reply-harness.mjs";

test("Feature 1: cross-topic jumpToEntry & centralized pane decision clear mismatched swatch, same-topic keeps it", async () => {
  const h = createTopicReplyHarness();
  const { shared } = h;

  h.selectChip("登录改版");
  assert.equal(shared.topicFilter, "登录改版");

  // Same-topic entry preserves filter without bumping readPlacement.
  const placement0 = shared.readPlacement;
  await shared.jumpToEntry("e1");
  assert.equal(shared.topicFilter, "登录改版");
  assert.equal(shared.readPlacement, placement0);

  // Cross-topic entry clears filter without aborting jump via readPlacement bump.
  await shared.jumpToEntry("e3");
  assert.equal(shared.topicFilter, "");
  assert.equal(shared.readPlacement, placement0);

  // Untagged entry also clears filter.
  h.selectChip("登录改版");
  await shared.jumpToEntry("e4");
  assert.equal(shared.topicFilter, "");

  // Folded reply-run in another topic clears filter before openRun.
  h.selectChip("登录改版");
  shared.runs.folded.add("e3");
  shared.runs.member.set("e3", "e3");
  await shared.jumpToEntry("e3");
  assert.equal(shared.topicFilter, "");
  assert.equal(h.openRunCalls.at(-1)?.focus, "e3");
  shared.runs.folded.clear();
  shared.runs.member.clear();

  // Pane decisions (P2-2): centralized in openDecision, uses workerAtPane + ended fallback.
  h.selectChip("登录改版");
  await shared.openDecision("pane/p-auth");
  assert.equal(shared.topicFilter, "登录改版");

  await shared.openDecision("pane/p-mig%40node1");
  assert.equal(shared.topicFilter, "");

  // Ended worker pane fallback matches ended worker's topic.
  h.selectChip("数据迁移");
  assert.equal(shared.clearTopicFilterForPane("p-ended-mig"), false);
  assert.equal(shared.topicFilter, "数据迁移");
  h.selectChip("登录改版");
  assert.equal(shared.clearTopicFilterForPane("p-ended-mig"), true);
  assert.equal(shared.topicFilter, "");

  // Untagged worker pane and external untracked pane both clear filter.
  h.selectChip("登录改版");
  assert.equal(shared.clearTopicFilterForPane("p-misc"), true);
  assert.equal(shared.topicFilter, "");

  h.selectChip("登录改版");
  assert.equal(shared.clearTopicFilterForPane("p-external-untracked"), true);
  assert.equal(shared.topicFilter, "");

  // Historical entry outside current window: clears once loadAround reveals a different topic.
  h.selectChip("登录改版");
  await shared.jumpToEntry("e-old-mig");
  assert.equal(shared.topicFilter, "");
});

test("Feature 2a: Plan A box-top strip, quote priority, #re-draft-topic, send payload, and cross-topic clear", async () => {
  const h = createTopicReplyHarness();
  const { shared, ids, apiCalls, composerBindings } = h;
  const strip = ids["#super-topic-draft"];
  const reTopic = ids["#re-draft-topic"];
  const input = ids["#super-input"];

  assert.equal(strip.hidden, true);
  assert.equal(input.placeholder, "告诉 Duomu 你要做什么…");

  // Select swatch -> Plan A top strip + dynamic placeholder.
  h.selectChip("登录改版");
  assert.equal(strip.hidden, false);
  assert.match(strip.innerHTML, /发到「登录改版」/);
  assert.doesNotMatch(strip.innerHTML, /引用优先/);
  assert.equal(input.placeholder, "发到「登录改版」…");

  // Normal send under selected swatch sends topic in POST /api/super/say.
  const mainBind = composerBindings.get("super-composer");
  const mainOwner = mainBind.selectDraft();
  await mainBind.send("继续跟进登录改版", Promise.resolve("继续跟进登录改版"), mainOwner, false);
  assert.equal(apiCalls.filter((c) => c.url === "/api/super/say").at(-1).body.topic, "登录改版");
  assert.equal(shared.topicFilter, "登录改版");

  // Cross-topic quote wins over active swatch and renders truncatable 24-char topic pill (P1-4).
  const longTopic = "这是一个超过二十四个汉字长度的话题标题用来测试截断";
  shared.setReply({ id: "e3", role: "collie", text: "数据迁移需要确认表名", topic: longTopic });
  assert.equal(reTopic.hidden, false);
  assert.equal(reTopic.title, longTopic);
  assert.match(reTopic.innerHTML, /<span class="re-topic-t">/);
  assert.match(strip.innerHTML, /随引用发到「/);
  assert.match(strip.innerHTML, /引用优先/);

  // Submitting cross-topic quote sends quote's topic AND clears mismatched filter.
  await mainBind.send("按 users_v2 迁移", Promise.resolve("按 users_v2 迁移"), mainOwner, false);
  const quoteSay = apiCalls.filter((c) => c.url === "/api/super/say").at(-1);
  assert.equal(quoteSay.body.topic, longTopic);
  assert.equal(quoteSay.body.re, "e3");
  assert.equal(shared.topicFilter, "");
  assert.equal(strip.hidden, true);
});

test("r1 P1-1: optCompose linked state in main chat previews actual option topic, keeps placeholder, and clears cross-topic filter on submit", async () => {
  const h = createTopicReplyHarness();
  const { shared, ids, apiCalls } = h;
  const strip = ids["#super-topic-draft"];
  const input = ids["#super-input"];

  // Start in Topic A ("登录改版"), link option card e1 ("登录改版").
  h.selectChip("登录改版");
  shared.optCompose.link("e1", "main");
  assert.equal(input.placeholder, "回复这条…");
  assert.equal(strip.hidden, false);
  assert.match(strip.innerHTML, /发到「登录改版」/);
  assert.doesNotMatch(strip.innerHTML, /引用优先/);

  // Switch swatch to Topic B ("数据迁移") while still linked to e1 ("登录改版").
  h.selectChip("数据迁移");
  assert.equal(shared.topicFilter, "数据迁移");
  assert.equal(strip.hidden, false);
  assert.match(strip.innerHTML, /随引用发到「登录改版」/);
  assert.match(strip.innerHTML, /引用优先/);
  assert.equal(input.placeholder, "回复这条…", "linked optCompose keeps 回复这条… placeholder across swatch change");

  // Submit linked option reply -> sends re=e1, topic=登录改版, answer=true AND clears mismatched 数据迁移 filter!
  input.value = "走兼容路由";
  await shared.optCompose.submit("main");
  const optSay = apiCalls.filter((c) => c.url === "/api/super/say").at(-1);
  assert.equal(optSay.body.re, "e1");
  assert.equal(optSay.body.topic, "登录改版");
  assert.equal(optSay.body.answer, true);
  assert.equal(shared.topicFilter, "", "cross-topic option submit clears mismatched filter so reply stays visible");

  // Untagged option card e4 linked while Topic B swatch is active -> strip hidden, submit clears Topic B filter.
  h.selectChip("数据迁移");
  shared.optCompose.link("e4", "main");
  assert.equal(strip.hidden, true, "untagged option reply must not claim to send to active swatch");
  assert.equal(input.placeholder, "回复这条…");
  input.value = "确认继续";
  await shared.optCompose.submit("main");
  const untaggedSay = apiCalls.filter((c) => c.url === "/api/super/say").at(-1);
  assert.equal(untaggedSay.body.re, "e4");
  assert.equal(untaggedSay.body.topic, undefined);
  assert.equal(shared.topicFilter, "");
});

test("chat fragment quotes preview destination topic, preserve quote placeholder, send topic, and clear mismatched filter", async () => {
  const h = createTopicReplyHarness();
  const { shared, ids, apiCalls, composerBindings } = h;
  const strip = ids["#super-topic-draft"];
  const input = ids["#super-input"];
  const mainBind = composerBindings.get("super-composer");
  const mainOwner = mainBind.selectDraft();

  // Unfiltered view + chat fragment quote from e1 ("登录改版"): strip shows quote-priority destination without clobbering quote placeholder.
  input.placeholder = "整体还想说的（可不填），Enter 发送";
  mainOwner.quotes = [{ kind: "chat", entry: "e1", who: "Duomu", at: "2026-12-08T01:00:00Z", text: "登录改版方案确认？", note: "" }];
  shared.syncComposerTopic(mainOwner);
  assert.equal(strip.hidden, false);
  assert.match(strip.innerHTML, /随引用发到「登录改版」/);
  assert.match(strip.innerHTML, /引用优先/);
  assert.equal(input.placeholder, "整体还想说的（可不填），Enter 发送");

  // Conflicting fragment quotes from two topics (e1 + e3) fall back to active swatch (or hidden when unfiltered).
  mainOwner.quotes.push({ kind: "chat", entry: "e3", who: "Duomu", at: "2026-12-08T01:02:00Z", text: "数据迁移需要确认表名", note: "" });
  shared.syncComposerTopic(mainOwner);
  assert.equal(strip.hidden, true);

  // Active swatch "数据迁移" + single-topic fragment quote from e1 ("登录改版") -> sends topic="登录改版" and clears mismatched filter.
  h.selectChip("数据迁移");
  assert.equal(shared.topicFilter, "数据迁移");
  mainOwner.quotes = [];
  const quoteText = "[引用 1] 聊天消息 e1 · Duomu · 01:00\n> 登录改版方案确认？\n\n就按这个来";
  await mainBind.send(quoteText, Promise.resolve(quoteText), mainOwner, false);
  const sentSay = apiCalls.filter((c) => c.url === "/api/super/say").at(-1);
  assert.equal(sentSay.body.re, "");
  assert.equal(sentSay.body.topic, "登录改版");
  assert.equal(shared.topicFilter, "");
});

test("r1 P1-3 & P1-4 CSS contracts: no double --vtop offset on mobile reader and truncatable .re-topic", () => {
  const readerCSS = readWeb("app-reader.css");
  const mobileBlock = readerCSS.slice(readerCSS.indexOf("@media (max-width: 1000px)"));
  assert.match(mobileBlock, /\.filepane,\s*\.runpane\s*\{[^}]*inset:\s*0;\s*bottom:\s*auto;\s*height:\s*var\(--vh\);/);
  assert.doesNotMatch(mobileBlock, /\.filepane,\s*\.runpane\s*\{[^}]*var\(--vtop/);

  const topicsCSS = readWeb("app-topics.css");
  assert.match(topicsCSS, /\.re-draft\s+\.re-topic\s*\{[^}]*flex:\s*0\s+1\s+auto;[^}]*max-width:/);
  assert.match(topicsCSS, /\.re-draft\s+\.re-topic-t\s*\{[^}]*text-overflow:\s*ellipsis;/);
});
