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

test("signature renders proxied inline icons, icon-only links, zh/en aria labels, and filters unsafe icon URLs", () => {
  const { api, esc, i18n } = fixture();
  const profile = {
    signature_parts: [
      { text: "", icon: "/api/inbox/avatar?id=larkx%3A11&icon=badge1" },
      { text: "活动入口", url: "https://example.invalid/promo", icon: "/api/inbox/avatar?id=larkx%3A11&icon=gift1" },
      { text: " | " },
      { text: "", url: "https://example.invalid/only-icon", icon: "/api/inbox/avatar?id=larkx%3A11&icon=only1" },
      { text: " | " },
      { text: "无链接图标", icon: "/api/inbox/avatar?id=larkx%3A11&icon=text1" },
      { text: " | " },
      { text: "不安全图标", url: "https://example.invalid/safe", icon: "https://evil.invalid/x.png" },
      { text: " | " },
      { text: "Data图标", url: "https://example.invalid/safe2", icon: "data:image/svg+xml,<svg/>" },
      { text: " | " },
      { text: "危险跳转", url: "javascript:alert(1)", icon: "/api/inbox/avatar?id=larkx%3A11&icon=safe2" },
    ],
  };

  i18n.setLang("zh");
  const zh = api.render({ status: "ready", profile }, esc);
  assert.equal((zh.match(/class="profile-signature-icon"/g) || []).length, 5);
  assert.match(zh, /<a class="profile-signature-link" href="https:\/\/example\.invalid\/promo"[^>]*><img class="profile-signature-icon" src="\/api\/inbox\/avatar\?id=larkx%3A11&amp;icon=gift1" alt="" referrerpolicy="no-referrer">活动入口<\/a>/);
  assert.match(zh, /<a class="profile-signature-link is-icon-only" href="https:\/\/example\.invalid\/only-icon"[^>]*aria-label="签名链接"><img class="profile-signature-icon" src="\/api\/inbox\/avatar\?id=larkx%3A11&amp;icon=only1"/);
  assert.doesNotMatch(zh, /evil\.invalid|data:image\/svg|javascript:/);
  assert.match(zh, /<img class="profile-signature-icon" src="\/api\/inbox\/avatar\?id=larkx%3A11&amp;icon=safe2" alt="" referrerpolicy="no-referrer">危险跳转/);

  i18n.setLang("en");
  const en = api.render({ status: "ready", profile }, esc);
  assert.match(en, /aria-label="Signature link"/);
  i18n.setLang("zh");
});

test("broken signature icon hides the img and hides an icon-only parent anchor without throwing", async () => {
  const errorHandlers = [];
  const iconOnlyAnchor = { classList: { contains: (c) => c === "is-icon-only" }, hidden: false };
  const brokenInlineImg = { hidden: false, parentElement: { classList: { contains: () => false } }, addEventListener(ev, fn) { if (ev === "error") errorHandlers.push(fn); } };
  const brokenOnlyImg = { hidden: false, parentElement: iconOnlyAnchor, addEventListener(ev, fn) { if (ev === "error") errorHandlers.push(fn); } };
  const card = {
    open: true,
    style: {},
    offsetWidth: 320,
    offsetHeight: 200,
    setAttribute() {},
    removeAttribute() {},
    addEventListener() {},
    contains: () => false,
    querySelector: () => ({ scrollTop: 0, focus() {} }),
    querySelectorAll: (sel) => sel === "img" ? [brokenInlineImg, brokenOnlyImg] : [],
    show() {},
    showModal() {},
    close() {},
    replaceChildren() {},
    set innerHTML(v) { this._html = v; },
  };
  let rootClick;
  const root = {
    addEventListener(ev, fn) { if (ev === "click") rootClick = fn; },
    querySelector: () => null,
    querySelectorAll: () => [],
  };
  const ctx = {
    window: { duomuIcons: { svg: (name) => name }, innerWidth: 1200, innerHeight: 800, addEventListener() {} },
    document: {
      body: { append() {} },
      createElement: () => card,
      addEventListener() {},
    },
    matchMedia: () => ({ matches: false, addEventListener() {} }),
    MutationObserver: class { observe() {} disconnect() {} },
    URL,
    setTimeout,
    clearTimeout,
  };
  for (const file of ["i18n.js", "i18n-inbox.js", "markdown.js", "inbox-message.js", "inbox-profile.js"]) {
    vm.runInNewContext(readFileSync(new URL(`../../web/${file}`, import.meta.url), "utf8"), ctx);
  }
  ctx.window.duomuInboxProfile.bind(root, {
    esc: ctx.window.duomuMarkdown.esc,
    read: async () => ({
      name: "示例甲",
      signature_parts: [
        { text: "活动", url: "https://example.invalid/a", icon: "/api/inbox/avatar?id=larkx%3A11&icon=broken1" },
        { text: "", url: "https://example.invalid/b", icon: "/api/inbox/avatar?id=larkx%3A11&icon=broken2" },
      ],
    }),
    copy: async () => true,
    openDM() {},
  });
  const button = {
    dataset: { inboxProfile: "", profileName: "示例甲" },
    isConnected: true,
    setAttribute() {},
    getBoundingClientRect: () => ({ top: 20, bottom: 60, right: 80 }),
    closest: (sel) => sel === "[data-conv-id]" ? { dataset: { convId: "larkx:11" } } : sel === "[data-inbox-profile]" ? button : null,
    querySelector: () => null,
  };
  rootClick({ target: button, stopPropagation() {} });
  await new Promise((r) => setTimeout(r, 10));
  assert.ok(errorHandlers.length >= 2);
  for (const fn of errorHandlers.slice(-2)) fn();
  assert.equal(brokenInlineImg.hidden, true);
  assert.equal(brokenOnlyImg.hidden, true);
  assert.equal(iconOnlyAnchor.hidden, true);
});
