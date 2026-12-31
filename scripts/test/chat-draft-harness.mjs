// Opens the main chat with one reply draft in it, held by a made-up hub.
import { SHORT, openChat, settle } from "./chat-rendering-harness.mjs";

export const GROUP = { channel: "larkx", conv: "larkx:71", kind: "group", topic: "7001", name: "后端值班群", label: "飞书", sendable: true, footer: "🤖 AI 代答，仅供参考 · Codex · gpt-x · 12秒" };
export const GITHUB = { channel: "github", conv: "n1", name: "owner/repo#42", label: "GitHub", login: "alex", sendable: true };

// A made-up hub for drafts: `drafts` is what it holds, `calls` what the page asked.
export async function openDraft(t, viewport, { href = "#/inbox/larkx/71/7001", draft = "收到，今晚 20:00 我来盯。", target = GROUP, lang = "zh", entry = {} } = {}) {
  const page = await openChat(t, viewport, "#/duomu", { size: SHORT });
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
export const card = (page) => page.evaluate(() => {
  const msg = document.querySelector('.msg[data-id="e990001"]'), at = (sel) => msg.querySelector(sel);
  return { target: at(".approval-preview-target")?.textContent, text: at(".draft-card .approval-context-text")?.textContent,
    footer: at(".approval-preview-truncated")?.textContent, button: at("[data-draft-send]")?.textContent, disabled: at("[data-draft-send]")?.disabled,
    link: at(".draft-acts a")?.getAttribute("href"), pill: at(".draft-acts .settled-pill")?.textContent, hint: at(".draft-hint")?.textContent };
});
// The hub pushes a newer draft with the chat.
export const push = (page, change) => page.evaluate((change) => {
  hub.set({ send: {}, ...change });
  const { rev, draft, send } = hub.draft;
  testShared.sup.entries = testShared.sup.entries.map((e) => (e.id === "e990001" ? { ...e, inbox_reminder: { ...e.inbox_reminder, rev, draft, send } } : e));
  testShared.renderSuper();
}, change);
export const waitCard = (page, sel) => page.waitForSelector(`.msg[data-id="e990001"] ${sel}`);
