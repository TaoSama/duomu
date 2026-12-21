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
  vm.runInNewContext(readFileSync(new URL("../../web/inbox-profile.js", import.meta.url), "utf8"), ctx);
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
  return { api, model, calls, copied };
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

test("closing invalidates a pending request and links only use supported schemes", async () => {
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
  const html = api.render({ status: "ready", profile: {
    name: "示例甲", open_url: "javascript:alert(1)",
    links: [{ label: "日历", url: "lark://client/calendar" }],
  } }, String);
  assert.doesNotMatch(html, /javascript:|在飞书打开/);
  assert.match(html, /lark:\/\/client\/calendar/);
});
