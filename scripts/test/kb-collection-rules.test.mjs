import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import { makeEl, rulesFixture } from "./kb-rules-fixture.mjs";

test("the rules mount renders every layered rule and the retention inputs", async () => {
  const { shared, hosts } = rulesFixture();
  const mount = makeEl("kb-rules-mount");
  await shared.hydrateKBRules(mount);
  const html = mount.innerHTML;
  for (const name of ["mentions", "mine", "dm", "group", "bot", "official", "muted", "topic_group", "collapsed", "done"]) {
    assert.match(html, new RegExp(`data-kb-rule-switch="chat:${name}"`), `missing chat rule ${name}`);
  }
  for (const name of ["mentions", "comment_mentions", "authored", "viewed"]) {
    assert.match(html, new RegExp(`data-kb-rule-switch="doc:${name}"`), `missing doc rule ${name}`);
  }
  assert.match(html, /id="kb-text-days"[^>]*value="365"/);
  assert.match(html, /id="kb-attachment-days"[^>]*value="30"/);
  await shared.renderKBSettingsPage();
  const page = hosts.get("auto-body").innerHTML;
  assert.match(page, /id="kb-model-provider"/);
  assert.match(page, /id="kb-model-name"/);
  assert.match(page, /id="kb-machine" disabled[^>]*data-pick="compact"/);
  assert.ok(page.indexOf('id="kb-sets-general"') < page.indexOf('id="kb-machine"'));
  assert.ok(page.indexOf('id="kb-machine"') < page.indexOf('id="kb-model-card"'));
  assert.doesNotMatch(page, /id="kb-model-machine"/);
  assert.match(page, /id="kb-model-save" disabled/);
  assert.ok(page.indexOf('id="kb-model-card"') < page.indexOf('id="kb-rules-mount"'));
});

test("snake_case rule ids render translated labels instead of bare internal keys", async () => {
  const { shared } = rulesFixture();
  const mount = makeEl("kb-rules-mount");
  await shared.hydrateKBRules(mount);
  const html = mount.innerHTML;
  assert.match(html, /Comment mentions/);
  assert.doesNotMatch(html, />\s*comment_mentions\s*</);
  assert.match(html, /Mentions of you/);
});

test("retention fields show the translated global default for chat, docs and overrides", async () => {
  for (const [lang, label] of [["en", "Use global"], ["zh", "沿用全局"]]) {
    const { shared } = rulesFixture({ lang });
    const html = await shared.renderKBRules();
    for (const attr of ['data-kb-rule-days="chat:topic_group"', 'data-kb-rule-days="doc:viewed"', 'data-kb-override-days="0"']) {
      assert.match(html, new RegExp(`min="1"[^>]*value=""\\s+placeholder="${label}"[^>]*${attr}`));
    }
  }
});

test("the topic group switch and retention edits save through the rules form", async () => {
  const { shared, calls, click, change, ruleDays, settle } = rulesFixture();
  const mount = shared.$("#kb-rules-mount");
  await shared.hydrateKBRules(mount);
  const defaultSwitches = [...mount.innerHTML.matchAll(/data-kb-rule-switch="chat:([^"]+)"/g)].map((m) => m[1]);
  assert.deepEqual(defaultSwitches.slice(5, 9), ["official", "muted", "topic_group", "collapsed"]);
  assert.match(mount.innerHTML, /aria-checked="false" data-kb-rule-switch="chat:topic_group" aria-label="Topic groups"/);

  const topicDays = { dataset: { kbRuleDays: "chat:topic_group" }, value: "42" };
  ruleDays.push(topicDays);
  click({ dataset: { kbRuleSwitch: "chat:topic_group" } });
  change(topicDays);
  click({ id: "kb-rules-save" });
  await settle();
  const posted = () => calls.filter(([, opts]) => opts?.body).at(-1)[1].body;
  assert.equal(posted().version, 2);
  assert.equal(posted().kb_rules.chat_rules.topic_group.enabled, true);
  assert.equal(posted().kb_rules.chat_rules.topic_group.days, 42);
  assert.deepEqual(posted().kb_rules.chat_layers.slice(5, 8), [["muted"], ["topic_group"], ["collapsed"]]);
  assert.match(mount.innerHTML, /value="42"\s+placeholder="Use global"[^>]*data-kb-rule-days="chat:topic_group"/);

  topicDays.value = "";
  change(topicDays);
  click({ id: "kb-rules-save" });
  await settle();
  assert.equal(posted().version, 3);
  assert.equal(posted().kb_rules.chat_rules.topic_group.days, 0);
  assert.match(mount.innerHTML, /value=""\s+placeholder="Use global"[^>]*data-kb-rule-days="chat:topic_group"/);
});

test("saving posts the full rules document with its optimistic version", async () => {
  const { shared, calls } = rulesFixture();
  // Access the internal draft through a render cycle, then call the API shape
  // the save button uses, locking the wire contract.
  await shared.kbAPI.rules();
  const payload = { version: 2, kb_rules: { version: 2, chat_layers: [], doc_layers: [], chat_rules: {}, doc_rules: {}, overrides: [], retention: { text_days: 100, attachment_days: 20 } } };
  await shared.kbAPI.saveRules(2, payload.kb_rules);
  const post = calls.find(([p, o]) => p === "/api/super/kb/rules" && o?.body);
  assert.ok(post, "rules must be posted to the dedicated endpoint");
  assert.equal(post[1].body.version, 2);
  assert.equal(post[1].body.kb_rules.retention.text_days, 100);
});

test("layer move buttons are disabled only at the chat and doc boundaries", async () => {
  const { shared, hosts } = rulesFixture();
  const mount = makeEl("kb-rules-mount");
  await shared.hydrateKBRules(mount);
  const html = mount.innerHTML;
  // Chat: 9 layers — first cannot move up, last cannot move down.
  assert.match(html, /data-kb-layer="chat:0:-1"[^>]*disabled/);
  assert.match(html, /data-kb-layer="chat:8:1"[^>]*disabled/);
  // Doc: 3 layers, all movable inside their range, boundary buttons disabled.
  assert.match(html, /data-kb-layer="doc:0:-1"[^>]*disabled/);
  assert.match(html, /data-kb-layer="doc:2:1"[^>]*disabled/);
  const middleUp = html.match(/data-kb-layer="doc:1:-1"([^>]*)>/);
  assert.ok(middleUp && !middleUp[1].includes("disabled"), "middle doc layers move both ways");
  // Sanity: the rendered rules still own the hosts map through a real mount.
  assert.ok(hosts);
});

test("override removal renders with the danger button semantics", async () => {
  const f = rulesFixture();
  f.shared.api = async (path) => {
    if (path === "/api/super/kb/rules") {
      return { kb_rules: {
        version: 1,
        chat_layers: [["mentions"]],
        doc_layers: [["mentions"]],
        chat_rules: { mentions: { enabled: true } },
        doc_rules: { mentions: { enabled: true } },
        overrides: [{ source: "ext:larkx", ref: "conv-1", mode: "skip", days: 0 }],
        retention: { text_days: 365, attachment_days: 30 },
      } };
    }
    return { settings: { enabled: true, version: 1, auto_fade: true }, status: "on" };
  };
  const mount = makeEl("kb-rules-mount");
  await f.shared.hydrateKBRules(mount);
  assert.match(mount.innerHTML, /class="btn small danger" data-kb-override-del="0"/);
});

test("rule events are delegated from the sub-page container and redraws stay inside the rules mount", () => {
  const source = readFileSync(new URL("../../web/app-kb-settings.js", import.meta.url), "utf8");
  assert.match(source, /#kb-settings-page/);
  // The mount stays as the render target, but no rule action may replace the
  // whole sub-page shell anymore.
  assert.match(source, /#kb-rules-mount/);
  assert.doesNotMatch(source, /root\.innerHTML/);
});
