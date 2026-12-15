// Machine-dispatched worker instructions keep their content but lose the
// transport envelope. Strict recognition leaves hand-written messages alone.
(() => {
  "use strict";

  const DELIVERY_HEADER = /^\[collie\] (\d+) new events?(?: \(batched\))?\n/;
  const EVENT_HEADER = /^#t\d+ · [^\n]*$/;
  const esc = (value) => window.duomuMarkdown.esc(value ?? "");
  const tx = (key, zh) => globalThis.DuomuI18n ? globalThis.DuomuI18n.t(key, undefined, zh) : zh;

  function parse(raw) {
    const text = String(raw || "").replace(/\r\n/g, "\n");
    const head = DELIVERY_HEADER.exec(text);
    if (!head) return null;
    const bodies = [];
    let current = null;
    for (const line of text.slice(head[0].length).split("\n")) {
      if (EVENT_HEADER.test(line)) {
        if (current) bodies.push(current.join("\n").trim());
        current = [];
        continue;
      }
      if (!current) {
        if (line.trim()) return null;
        continue;
      }
      current.push(line.startsWith("  ") ? line.slice(2) : line);
    }
    if (current) bodies.push(current.join("\n").trim());
    if (bodies.length !== Number(head[1])) return null;
    let body = bodies.join("\n\n").trim();
    if (!body) return null;

    let initial = false;
    const firstEnd = body.indexOf("\n");
    const first = (firstEnd < 0 ? body : body.slice(0, firstEnd)).trim();
    if (/^You are worker .* managed by (?:Duomu|Collie) \(thread .*\)\. Your task:$/.test(first)) {
      initial = true;
      body = (firstEnd < 0 ? "" : body.slice(firstEnd + 1)).trim();
      const footer = body.lastIndexOf("\n\nHow this works:\n");
      if (footer >= 0) body = body.slice(0, footer).trim();
    }
    if (!body) return null;
    return { body, initial, preview: preview(body) };
  }

  function preview(body) {
    const line = body.split("\n").find((line) => line.trim())?.trim() || "";
    const chars = Array.from(line.replace(/\s+/g, " "));
    return chars.length > 120 ? chars.slice(0, 119).join("") + "…" : chars.join("");
  }

  function html(instruction, key, open) {
    const label = instruction.initial ? tx("pane.taskBackground", "任务背景") : tx("pane.followupInstruction", "追发指令");
    return `<details class="turn machine-instruction" data-i="${esc(key)}" ${open ? "open" : ""}><summary><strong class="machine-instruction-label">${esc(label)}</strong><span class="machine-instruction-preview">${esc(instruction.preview)}</span>${window.duomuIcons.svg("chevron-right", "machine-instruction-chevron")}</summary><div class="turn-body machine-instruction-body">${esc(instruction.body)}</div></details>`;
  }

  window.duomuWorkerInstructions = { parse, html };
})();
