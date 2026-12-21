import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

function fixture({ fail = false } = {}) {
  const ctx = {
    window: { duomuIcons: { svg: (name) => name } },
    document: { addEventListener() {} },
    URL,
  };
  for (const file of ["i18n.js", "i18n-inbox.js", "markdown.js", "inbox-message.js", "inbox-profile.js"]) {
    vm.runInNewContext(readFileSync(new URL(`../../web/${file}`, import.meta.url), "utf8"), ctx);
  }
  const calls = [], copied = [];
  const api = ctx.window.duomuInboxProfile;
  const model = api.createModel({
    async read(body) {
      calls.push(body);
      if (fail && calls.length === 1) throw Error("mock gateway");
      return body.leaders.length ? { name: "示例乙" } : {
        name: "示例甲", email: "alpha@example.invalid", city: "",
        leader: { id: "42", name: "示例乙" },
      };
    },
    async copy(address) { copied.push(address); return true; },
    change() {},
  });
  return { api, model, calls, copied, i18n: ctx.DuomuI18n, esc: ctx.window.duomuMarkdown.esc };
}

test("only the Lark DM header and verified group senders offer an avatar trigger", () => {
  const { api } = fixture();
  const dm = { ext: "larkx", id: "larkx:11", kind: "dm", name: "示例甲" };
  assert.match(api.trigger(dm, null, "face", String), /data-inbox-profile/);
  assert.equal(api.trigger({ ...dm, ext: "wechat" }, null, "face", String), "face");
  assert.equal(api.trigger({ ...dm, tags: ["bot"] }, null, "face", String), "face");
  const group = { ...dm, kind: "group" };
  assert.match(api.trigger(group, { id: "81", profile_sender: true, sender_name: "示例甲" }, "face", String), /data-inbox-profile="81"/);
  assert.equal(api.trigger(group, { id: "81", profile_sender: true, sender_name: "示例甲", bot: true }, "face", String), "face");
});

test("avatar click loads, copy uses the displayed email, and drill and back clear feedback", async () => {
  const { model, calls, copied } = fixture();
  const opened = model.open({ id: "larkx:11", message_id: "81", name: "示例甲" });
  assert.equal(model.current.status, "loading");
  await opened;
  await model.copy();
  assert.deepEqual(copied, ["alpha@example.invalid"]);
  assert.equal(model.current.feedback, "copied");
  const drilling = model.drill();
  assert.equal(model.current.feedback, "");
  await drilling;
  assert.equal(model.current.profile.name, "示例乙");
  assert.equal(calls[1].leaders.join(), "42");
  await model.back();
  assert.equal(model.current.profile.name, "示例甲");
});

test("empty fields disappear and an error keeps the initial identity and can retry", async () => {
  const { api, model } = fixture({ fail: true });
  await model.open({ id: "larkx:11", name: "示例甲" });
  assert.equal(model.current.status, "error");
  assert.equal(model.current.profile.name, "示例甲");
  assert.match(api.render(model.current, String), /data-profile-action="retry"/);
  await model.retry();
  const html = api.render(model.current, String);
  assert.match(html, /alpha@example\.invalid/);
  assert.doesNotMatch(html, /城市|所属部门|个人信息暂时无法加载/);
});

test("closing invalidates a pending request", async () => {
  const { api } = fixture();
  let finish;
  const model = api.createModel({
    read: () => new Promise((resolve) => { finish = resolve; }),
    copy: async () => false,
    change() {},
  });
  const read = model.open({ id: "larkx:11", name: "示例甲" });
  model.close();
  finish({ name: "迟到的资料" });
  await read;
  assert.equal(model.current, undefined);
});

test("external profile links require HTTPS in entries, chat actions and signatures", () => {
  const { api } = fixture();
  for (const url of [
    "lark://client/calendar", "feishu://client/chat", "javascript:alert(1)",
    "http://example.invalid/calendar", "https://user:secret@example.invalid/calendar",
    "https://example.invalid/a\nb", "https:example.invalid/calendar",
  ]) {
    const html = api.render({ status: "ready", profile: {
      open_url: url, signature_url: url, signature_label: "签名链接",
      links: [{ label: "日历", url }],
    } }, String);
    assert.doesNotMatch(html, /<a |日历|签名链接|在飞书打开/, url);
  }
  const html = api.render({ status: "ready", profile: {
    open_url: "https://example.invalid/chat", signature_url: "https://example.invalid/doc", signature_label: "签名链接",
    links: [{ label: "日历", url: "https://example.invalid/calendar" }],
  } }, String);
  assert.equal((html.match(/target="_blank" rel="noopener noreferrer"/g) || []).length, 3);
  assert.match(html, /href="https:\/\/example\.invalid\/calendar"/);
});

test("profile requests follow the UI language and a switch refreshes the open manager card", async () => {
  const { api, i18n } = fixture();
  const calls = [], finishes = [];
  const model = api.createModel({
    read(body) {
      calls.push(body);
      return new Promise((resolve) => finishes.push(resolve));
    },
    copy: async () => true,
    change() {},
  });
  i18n.onChange(model.refreshLanguage);
  i18n.setLang("zh");
  const open = model.open({ id: "larkx:11", message_id: "81", name: "示例甲" });
  assert.equal(calls[0].lang, "zh");
  assert.match(api.render(model.current, String), /正在加载个人信息/);
  finishes[0]({ department: "示例部门", leader: { id: "42", name: "示例乙" } });
  await open;
  assert.match(api.render(model.current, String), /所属部门/);
  const drill = model.drill();
  i18n.setLang("en");
  assert.equal(calls[2].lang, "en");
  assert.equal(calls[2].leaders.join(), "42");
  assert.match(api.render(model.current, String), /Loading profile/);
  finishes[2]({ name: "Example Manager", department: "Example Dept", email: "manager@example.invalid" });
  await Promise.resolve();
  finishes[1]({ name: "示例乙", department: "示例部门" });
  await drill;
  await model.copy();
  const html = api.render(model.current, String);
  assert.match(html, /Department.*\s+.*Example Dept/);
  assert.match(html, /Back to previous profile/);
  assert.match(html, /Email copied/);
  assert.doesNotMatch(html, /示例部门/);
  model.close();
  i18n.setLang("zh");
  assert.equal(calls.length, 3);
});

test("signatures linkify mixed text, zero-width separators, and emails while escaping HTML", () => {
  const { api, esc } = fixture();
  const html = api.render({ status: "ready", profile: {
    signature: "看 HTTPS://example.invalid/a?x=1&y=2\u200b｜http://example.invalid/b。 联系 mail@example.invalid <img onerror=alert(1)>",
  } }, esc);
  assert.equal((html.match(/target="_blank" rel="noopener noreferrer"/g) || []).length, 3);
  assert.match(html, /href="https:\/\/example\.invalid\/a\?x=1&amp;y=2"/);
  assert.match(html, /href="http:\/\/example\.invalid\/b"[^>]*>http:\/\/example\.invalid\/b<\/a>。/);
  assert.match(html, /href="mailto:mail@example\.invalid"/);
  assert.match(html, /&lt;img onerror=alert\(1\)&gt;/);
  assert.doesNotMatch(html, /<img/);
});

test("titled signature links preserve order, escape labels, and reject unsafe targets", () => {
  const { api, esc, i18n } = fixture();
  const render = () => api.render({ status: "ready", profile: {
    signature: "Legacy fallback", signature_url: "https://example.invalid/legacy", signature_label: "Legacy link",
    signature_parts: [
      { text: "Read " }, { text: "<API spec>", url: "https://example.invalid/spec" },
      { text: " then " }, { text: "<unsafe>", url: "javascript:alert(1)" },
      { text: " data ", url: "data:text/html,example" },
      { text: " script ", url: "vbscript:example" },
      { text: " malformed ", url: "https:///example.invalid/malformed" },
      { text: " credential ", url: "https://user@example.invalid/private" },
      { text: " or http://example.invalid/public." },
    ],
    department: "Example Dept",
  } }, esc);
  for (const [lang, label] of [["zh", "所属部门"], ["en", "Department"]]) {
    i18n.setLang(lang);
    const html = render();
    assert.match(html, /Read <a [^>]*href="https:\/\/example\.invalid\/spec"[^>]*>&lt;API spec&gt;<\/a> then &lt;unsafe&gt;/);
    assert.match(html, /href="http:\/\/example\.invalid\/public"/);
    assert.equal((html.match(/target="_blank" rel="noopener noreferrer"/g) || []).length, 2);
    assert.doesNotMatch(html, /javascript:|data:text|vbscript:|href="[^"]*malformed|user@example|<unsafe>|Legacy/);
    assert.ok(html.includes(label));
  }
});

test("signature keeps plain parentheses and renders a safe explicit mailto title", () => {
  const { api, esc } = fixture();
  const html = api.render({ status: "ready", profile: {
    signature_parts: [
      { text: "[基础架构](深圳) [联系](mail@example.invalid) " },
      { text: "Email", url: "mailto:mail@example.invalid" },
      { text: "Invalid", url: "mailto:mail@example.invalid?subject=unexpected" },
    ],
  } }, esc);
  assert.match(html, /\[基础架构\]\(深圳\) \[联系\]\(<a[^>]*>mail@example\.invalid<\/a>\)/);
  assert.match(html, /href="mailto:mail@example\.invalid" target="_blank" rel="noopener noreferrer">Email<\/a>/);
  assert.doesNotMatch(html, /subject=unexpected/);
});
