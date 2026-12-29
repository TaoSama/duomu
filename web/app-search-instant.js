// Search results the page can give before the hub answers: the messages already
// in memory, and answers it has seen before. The hub's answer replaces them.
duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get searchLocalEntries() { return searchLocalEntries; },
    get localSearchContext() { return localSearchContext; },
    get narrowSearchHits() { return narrowSearchHits; },
    get rememberSearch() { return rememberSearch; },
    get recallSearch() { return recallSearch; },
  };

  // Matching and snippets follow the hub (super_search.go), so a row keeps its
  // text when the hub's answer arrives.
  const SNIPPET = 140, LEAD = 36, REMEMBERED = 24;
  const oneLine = (s) => s.split(/\s+/).filter(Boolean).join(" ");
  const cleaned = new WeakMap(); // entry → { text, clean, low }
  const remembered = new Map();
  let rememberedFor = null;

  function clean(entry) {
    let text = String(entry.text || "");
    if (entry.role === "user") {
      const picked = text.indexOf("\n\n[The human picked");
      if (picked >= 0) text = text.slice(0, picked);
      const files = text.lastIndexOf("附件：\n");
      if (files >= 0) {
        const names = oneLine(text.slice(files + 4));
        text = names ? `${text.slice(0, files).trim()} 📎 ${names}`.trim() : text.slice(0, files).trim();
      }
    }
    const lines = text
      .replace(/```[^\n`]*\n?([\s\S]*?)(?:```|$)/g, " $1 ")
      .replace(/\[image:[^\]]+\]/g, " ")
      .replace(/\[([^\]\n]+)\]\([^)\n]+\)/g, "$1")
      .split("\n")
      .map((line) => line.replace(/^\s*[#>*•]+\s+/, "").replace(/^\s*-\s+/, "").replace(/\*\*|__|`/g, "").trim());
    return oneLine(lines.join(" ")) || oneLine(text);
  }

  function cleanedOf(entry) {
    let row = cleaned.get(entry);
    if (!row || row.text !== entry.text) {
      const value = clean(entry);
      cleaned.set(entry, row = { text: entry.text, clean: value, low: value.toLowerCase() });
    }
    return row;
  }

  const clip = (text) => {
    const chars = [...text];
    return chars.length > SNIPPET ? chars.slice(0, SNIPPET - 1).join("").trimEnd() + "…" : text;
  };

  // Counts code points like the hub; the caller has matched every term already.
  function snippet(text, low, term) {
    const chars = [...text];
    if (chars.length <= SNIPPET) return text;
    const at = [...low.slice(0, low.indexOf(term))].length, termEnd = at + [...term].length;
    let start = Math.max(0, at - LEAD), end = start + SNIPPET;
    if (end > chars.length) { end = chars.length; start = Math.max(0, end - SNIPPET); }
    if (termEnd > end && termEnd <= chars.length) {
      if (termEnd - at >= SNIPPET) { start = at; end = Math.min(chars.length, at + SNIPPET); }
      else { end = termEnd; start = Math.max(0, end - SNIPPET); }
    }
    const out = chars.slice(start, end).join("");
    return (start > 0 ? "…" + out.trimStart() : out).trimEnd() + (end < chars.length ? "…" : "");
  }

  // Newest first, shaped like the hub's results.
  function searchLocalEntries(q, limit) {
    const terms = [...new Set(q.toLowerCase().split(/\s+/).map((term) => term.replace(/\*+$/, "")).filter(Boolean))];
    const entries = shared.sup?.entries || [], hits = [];
    for (let i = entries.length - 1; i >= 0 && hits.length < limit; i--) {
      const entry = entries[i];
      if (!entry.id || entry.removed || (entry.role !== "user" && entry.role !== "collie")) continue;
      const row = cleanedOf(entry);
      if (!terms.every((term) => row.low.includes(term))) continue;
      hits.push({ id: entry.id, role: entry.role, at: entry.at, snippet: terms.length ? snippet(row.clean, row.low, terms[0]) : clip(row.clean) });
    }
    return hits;
  }

  // The messages around a hit, or null when the page does not reach back far enough.
  function localSearchContext(id, before) {
    const entries = (shared.sup?.entries || []).filter((entry) => !entry.removed);
    return entries.findIndex((entry) => entry.id === id) > before ? entries : null;
  }

  // Session hits whose shown text still contains everything typed.
  function narrowSearchHits(hits, q, caseSensitive) {
    const fold = (text) => caseSensitive ? text : text.toLowerCase();
    const terms = fold(q).split(/\s+/).filter(Boolean);
    return terms.length ? hits.filter((hit) => terms.every((term) => fold(hit.snippet || "").includes(term))) : [];
  }

  function memory() {
    if (rememberedFor !== shared.signOutVersion) { remembered.clear(); rememberedFor = shared.signOutVersion; }
    return remembered;
  }

  function rememberSearch(key, result) {
    const store = memory();
    store.delete(key);
    store.set(key, result);
    if (store.size > REMEMBERED) store.delete(store.keys().next().value);
  }

  const recallSearch = (key) => memory().get(key);
});
