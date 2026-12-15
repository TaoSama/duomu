// Codex automation threads end each run with a strict <heartbeat> envelope.
// Recognise only that exact shape; a hand-written or malformed message stays
// on the ordinary markdown path, so no content is ever swallowed.
(() => {
  "use strict";

  const { esc } = window.duomuMarkdown;
  const tx = (key, zh) => (globalThis.DuomuI18n ? globalThis.DuomuI18n.t(key, undefined, zh) : zh);

  // Single-pass decode of XML entities: the five predefined named entities
  // plus decimal (&#39;) and hex (&#x27;) numeric character references. The
  // global replace scans left to right without re-matching its own output, so
  // an encoded entity such as &amp;apos; or &amp;#39; becomes the literal text
  // (&apos; / &#39;) rather than being decoded a second time into a quote.
  const XML_ENTITY = { "&lt;": "<", "&gt;": ">", "&quot;": '"', "&apos;": "'", "&amp;": "&" };
  const decodeXML = (s) => s.replace(/&(?:lt|gt|quot|apos|amp|#(?:\d+|[xX][0-9a-fA-F]+));/g, (entity) => {
    const named = XML_ENTITY[entity];
    if (named !== undefined) return named;
    const hex = entity[2] === "x" || entity[2] === "X";
    const codePoint = parseInt(entity.slice(hex ? 3 : 2, -1), hex ? 16 : 10);
    return Number.isFinite(codePoint) && codePoint <= 0x10ffff
      ? String.fromCodePoint(codePoint)
      : entity;
  });

  // Fixed field order, one block per envelope. Whitespace between the tags
  // covers the two-space indentation the automation writer uses. The
  // automation_id/decision groups keep their match inside their own tag, and
  // the message group may contain any character except a message tag, so a
  // second envelope appended to the text cannot be merged into the first card.
  const ENVELOPE_RE = /^<heartbeat>\s*<automation_id>([^<]*)<\/automation_id>\s*<decision>([^<]*)<\/decision>\s*<message>((?:(?!<\/?message>)[\s\S])*)<\/message>\s*<\/heartbeat>$/;
  const DECISIONS = new Set(["NOTIFY", "DONT_NOTIFY"]);

  function parse(raw) {
    const original = String(raw ?? "");
    const text = original.replace(/\r\n/g, "\n").trim();
    const match = ENVELOPE_RE.exec(text);
    if (!match) return null;
    const automationId = decodeXML(match[1].trim());
    const decision = match[2].trim();
    if (!automationId || !DECISIONS.has(decision)) return null;
    // The message body keeps its own whitespace: only the envelope's wrapping
    // newlines/indentation are removed, never leading indentation inside the
    // body (four leading spaces is a Markdown code block, not packing). A body
    // that is only whitespace is no real content, so it falls back to markdown.
    const message = decodeXML(match[3].replace(/^\n/, "").replace(/\n$/, ""));
    if (!message.trim()) return null;
    return { automationId, decision, message, source: original };
  }

  function html(card, key, isOpen, renderMarkdown) {
    const stateLabel = card.decision === "NOTIFY"
      ? tx("ext.heartbeat.notify", "需通知")
      : tx("ext.heartbeat.silent", "静默");
    const body = renderMarkdown ? renderMarkdown(card.message) : esc(card.message);
    return `<div class="hb-card" data-decision="${esc(card.decision)}">`
      + `<div class="hb-head">`
      + `<span class="hb-dot" aria-hidden="true"></span>`
      + `<span class="hb-id" title="${esc(card.automationId)}">${esc(card.automationId)}</span>`
      + `<span class="hb-state"><span class="hb-dot" aria-hidden="true"></span>${esc(stateLabel)}</span>`
      + `</div>`
      + `<div class="hb-body">${body}</div>`
      + `<details class="hb-source" data-i="${esc(key)}"${isOpen ? " open" : ""}>`
      + `<summary><span class="hb-gtr" aria-hidden="true">›</span>${esc(tx("ext.heartbeat.viewSource", "查看 XML 源码"))}</summary>`
      + `<pre>${esc(card.source)}</pre>`
      + `</details></div>`;
  }

  window.duomuHeartbeat = { parse, html };
})();
