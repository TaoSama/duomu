import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const esc = (value) => String(value).replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;");
const unesc = (s) => s.replace(/&(amp|lt|gt|quot|#39);/g, (m) => ({ "&amp;": "&", "&lt;": "<", "&gt;": ">", "&quot;": '"', "&#39;": "'" }[m]));
const context = vm.createContext({ window: { duomuMarkdown: { esc, unesc } } });
vm.runInContext(readFileSync(new URL("../../web/heartbeat-card.js", import.meta.url), "utf8"), context);
const { parse, html } = context.window.duomuHeartbeat;

const envelope = (message, decision = "NOTIFY", id = "cliproxyapi") =>
  `<heartbeat>\n  <automation_id>${id}</automation_id>\n  <decision>${decision}</decision>\n  <message>${message}</message>\n</heartbeat>`;

const NOTIFY = envelope("三台 Manager Plus 已升级，建议尽快轮换凭证。");

test("parses a strict NOTIFY envelope with indentation and newlines", () => {
  const got = parse(NOTIFY);
  assert.equal(got.automationId, "cliproxyapi");
  assert.equal(got.decision, "NOTIFY");
  assert.equal(got.message, "三台 Manager Plus 已升级，建议尽快轮换凭证。");
  // The source is the untouched input, not the normalized matching copy.
  assert.equal(got.source, NOTIFY);
});

test("parses DONT_NOTIFY and normalizes CRLF only for matching, not for source", () => {
  const crlf = NOTIFY.replaceAll("\n", "\r\n").replace("NOTIFY", "DONT_NOTIFY");
  const got = parse(crlf);
  assert.equal(got.decision, "DONT_NOTIFY");
  assert.equal(got.source, crlf);
  assert.equal(got.source.includes("\r"), true);
});

test("rejects envelopes that are not exactly the three known fields in order", () => {
  assert.equal(parse("<heartbeat><decision>NOTIFY</decision></heartbeat>"), null);
  assert.equal(parse(NOTIFY.replace("<automation_id>", "<message>x</message><automation_id>")), null);
  assert.equal(parse(NOTIFY.replace("NOTIFY", "MAYBE")), null);
  assert.equal(parse("<heartbeat><automation_id>x</automation_id><decision>NOTIFY</decision><message></message></heartbeat>"), null);
  assert.equal(parse(NOTIFY.replace("</heartbeat>", "<extra>nope</extra></heartbeat>")), null);
});

test("rejects two concatenated envelopes instead of merging them (P1-1)", () => {
  const first = envelope("first message");
  const second = envelope("second message", "DONT_NOTIFY", "second-id");
  assert.equal(parse(first + "\n" + second), null);
  assert.equal(parse("\n" + first + second), null);
});

test("rejects text that merely mentions the tags instead of being the envelope", () => {
  assert.equal(parse("prefix\n" + NOTIFY), null);
  assert.equal(parse(NOTIFY + "\ntrailer"), null);
  assert.equal(parse("just a plain assistant message"), null);
  assert.equal(parse(""), null);
  assert.equal(parse(null), null);
});

test("keeps angle brackets and markdown inside the message", () => {
  const raw = envelope("if a < b then see [docs](https://example.com) and `code`");
  const got = parse(raw);
  assert.match(got.message, /a < b/);
  assert.match(got.message, /`code`/);
});

test("decodes the five predefined XML entities before markdown (P1-2)", () => {
  const got = parse(envelope("literal &lt;tag&gt; &amp; &quot;q&quot; &apos;s&apos;"));
  assert.equal(got.message, 'literal <tag> & "q" \'s\'');
  // Link query parameters survive intact instead of becoming literal &amp;.
  const link = parse(envelope("[buy](https://shop.example/cart?a=1&amp;b=2)"));
  assert.equal(link.message, "[buy](https://shop.example/cart?a=1&b=2)");
});

test("decodes each entity exactly once, never twice (r2 regression)", () => {
  // An encoded entity reference must surface as its literal text, not be
  // decoded a second time after the leading &amp; has been resolved.
  assert.equal(parse(envelope("&amp;apos;")).message, "&apos;");
  assert.equal(parse(envelope("&amp;lt;")).message, "&lt;");
  assert.equal(parse(envelope("&amp;amp;")).message, "&amp;");
  assert.equal(parse(envelope("&amp;quot;")).message, "&quot;");
  assert.equal(parse(envelope("&amp;#39;")).message, "&#39;");
  assert.equal(parse(envelope("&amp;#x27;")).message, "&#x27;");
});

test("decodes both apostrophe encodings and numeric/common entities (r3)", () => {
  // The two apostrophe references the writer may emit for one character.
  assert.equal(parse(envelope("it&apos;s")).message, "it's");
  assert.equal(parse(envelope("it&#39;s")).message, "it's");
  assert.equal(parse(envelope("it&#x27;s")).message, "it's");
  assert.equal(parse(envelope("it&#X27;s")).message, "it's");
  // Other named entities and a decimal reference keep working.
  assert.equal(parse(envelope("a &lt; b &gt; c &quot;q&quot; &amp; d")).message, 'a < b > c "q" & d');
  assert.equal(parse(envelope("&#65;B")).message, "AB");
  assert.equal(parse(envelope("&#x41;B")).message, "AB");
});

test("leaves out-of-range numeric entities intact instead of throwing", () => {
  assert.equal(parse(envelope("&#999999999;")).message, "&#999999999;");
});

test("rejects whitespace-only bodies while keeping non-empty whitespace (r2 regression)", () => {
  for (const blank of ["", "\n", "\n\n", "   ", "\n  \n", "\t "]) {
    assert.equal(parse(envelope(blank)), null, `expected reject for ${JSON.stringify(blank)}`);
  }
  // A non-empty body still keeps its leading/trailing whitespace.
  assert.equal(parse(envelope("  x  ")).message, "  x  ");
});

test("never trims the message body, preserving markdown code-block semantics (P1-3)", () => {
  const indented = "    # literal heading\n    second line";
  assert.equal(parse(envelope(indented)).message, indented);
  const leadingBlank = "\n\n# heading\nbody";
  assert.equal(parse(envelope(leadingBlank)).message, "\n# heading\nbody");
  const trailingSpace = "line one   \nline two";
  assert.equal(parse(envelope(trailingSpace)).message, trailingSpace);
});

test("keeps the raw input verbatim as source, including CRLF and outer whitespace (P2-1)", () => {
  const crlf = NOTIFY.replaceAll("\n", "\r\n");
  assert.equal(parse(crlf).source, crlf);
  const padded = "\n  " + NOTIFY + "\n";
  assert.equal(parse(padded).source, padded);
});

test("html renders state, escaped id, markdown body and collapsible raw source", () => {
  const card = parse(NOTIFY);
  const rendered = html(card, "hb7", false, (text) => `<md>${text}</md>`);
  assert.match(rendered, /data-decision="NOTIFY"/);
  assert.match(rendered, /<span class="hb-dot"/);
  assert.match(rendered, />cliproxyapi</);
  assert.match(rendered, />需通知</);
  assert.match(rendered, /<md>三台 Manager Plus/);
  assert.match(rendered, /data-i="hb7"/);
  assert.doesNotMatch(rendered, /<details[^>]* open/);
  assert.match(rendered, /<pre>&lt;heartbeat&gt;/);
  // The raw envelope survives verbatim (escaped) for review and copying.
  assert.match(rendered, /&lt;decision&gt;NOTIFY&lt;\/decision&gt;/);
});

test("html marks DONT_NOTIFY with the silent label and honors the open state", () => {
  const card = parse(envelope("quiet", "DONT_NOTIFY"));
  const rendered = html(card, "hb8", true);
  assert.match(rendered, /data-decision="DONT_NOTIFY"/);
  assert.match(rendered, />静默</);
  assert.match(rendered, /<details[^>]* open/);
});

test("rejects automation ids that contain tags", () => {
  assert.equal(parse(envelope("body", "NOTIFY", 'a"><img src=x>')), null);
});

test("escapes html-active automation ids", () => {
  const card = parse(envelope("body", "NOTIFY", 'a" onmouseover="x'));
  const rendered = html(card, "hb9", false, (text) => text);
  assert.match(rendered, /title="a&quot; onmouseover=&quot;x"/);
  assert.doesNotMatch(rendered, /onmouseover="x"/);
});
