// Pure helpers for Duomu Bookmarks: plain-text extraction, auto-title,
// search query parsing (is:bookmark), filtering, sorting, and source-question lookup.
(() => {
  "use strict";

  const plain = (s) => String(s || "")
    .replace(/```[^\n`]*\n?([\s\S]*?)(?:```|$)/g, " $1 ")
    .replace(/\[image:[^\]]+\]/g, " ")
    .replace(/\[([^\]\n]+)\]\([^)\n]+\)/g, "$1")
    .replace(/<oai-mem-citation>[\s\S]*?<\/oai-mem-citation>/gi, "")
    .replace(/[*`#>]+/g, "")
    .replace(/(^|\s)_+|_+(\s|$)/g, "$1$2")
    .replace(/\s+/g, " ")
    .trim();

  const itemCache = typeof WeakMap === "function" ? new WeakMap() : null;
  const plainOf = (b) => {
    if (!b || typeof b !== "object") return plain(b);
    const raw = b.content;
    if (!itemCache) return plain(raw);
    let rec = itemCache.get(b);
    if (rec && rec.content === raw) return rec.plain;
    const text = plain(raw);
    rec = { content: raw, plain: text, hayKey: "", hay: "" };
    itemCache.set(b, rec);
    return text;
  };

  const extractTitle = (text, fallback = "未命名书签") => {
    const line = String(text || "").trim().split(/\r?\n/).map((l) => l.trim()).find(Boolean) || fallback;
    const clean = plain(line).replace(/^结论[:：]\s*/, "");
    return clean.length > 34 ? clean.slice(0, 33) + "…" : clean || fallback;
  };

  const sort = (list) => [...(list || [])].sort(
    (a, b) => (b.pinned ? 1 : 0) - (a.pinned ? 1 : 0)
      || ((Number(b.created_at) || 0) - (Number(a.created_at) || 0))
      || String(b.id || "").localeCompare(String(a.id || ""))
  );

  const parseSearchQuery = (rawQ) => {
    const tokens = String(rawQ || "").trim().split(/\s+/).filter(Boolean);
    let onlyBookmark = false;
    const terms = [];
    for (const t of tokens) {
      if (/^(?:is|type):(?:bookmark|bm|书签)$/i.test(t)) {
        onlyBookmark = true;
        continue;
      }
      terms.push(t);
    }
    return {
      onlyBookmark,
      cleanQ: terms.join(" "),
      terms: [...new Set(terms.map((x) => x.toLowerCase()))],
    };
  };

  const haystack = (b) => {
    const body = plainOf(b);
    if (itemCache && b && typeof b === "object") {
      const rec = itemCache.get(b);
      const key = `${b.title || ""}\0${b.note || ""}\0${b.source_query || ""}\0${b.source_topic || ""}\0${(b.tags || []).join(",")}`;
      if (rec && rec.hayKey === key) return rec.hay;
      const hay = [
        b.title,
        body,
        b.note,
        b.source_query,
        b.source_topic,
        ...(b.tags || []),
      ].join(" ").toLowerCase();
      if (rec) { rec.hayKey = key; rec.hay = hay; }
      return hay;
    }
    return [
      b.title,
      body,
      b.note,
      b.source_query,
      b.source_topic,
      ...(b.tags || []),
    ].join(" ").toLowerCase();
  };

  const filter = (list, f = {}) => {
    const all = sort(list);
    const q = String(f.q || "").trim().toLowerCase();
    const terms = q ? q.split(/\s+/).filter(Boolean) : [];
    return all.filter((b) => {
      if (f.entry && b.source_entry_id !== f.entry) return false;
      if (f.pinned && !b.pinned) return false;
      if (f.topic && b.source_topic !== f.topic) return false;
      if (f.tag && !(b.tags || []).includes(f.tag)) return false;
      if (terms.length) {
        const hay = haystack(b);
        if (!terms.every((t) => hay.includes(t))) return false;
      }
      return true;
    });
  };

  const matchSearch = (list, rawQ) => {
    const { terms } = parseSearchQuery(rawQ);
    const all = sort(list);
    if (!terms.length) return all;
    return all.filter((b) => {
      const hay = haystack(b);
      return terms.every((t) => hay.includes(t));
    });
  };

  const findSourceQuery = (entry, entries, youLabel = "你") => {
    if (!entry || entry.role === "user") return { text: "", id: "", who: "" };
    const list = entries || [];
    const idx = list.findIndex((x) => x.id === entry.id);
    if (entry.re?.entry) {
      const ref = list.find((x) => x.id === entry.re.entry);
      if (ref && ref.role === "user") return { text: plain(ref.text), id: ref.id, who: youLabel };
    }
    for (let i = idx - 1; i >= 0; i--) {
      const cur = list[i];
      if (cur.role === "user") {
        if (!entry.topic || !cur.topic || cur.topic === entry.topic) {
          return { text: plain(cur.text), id: cur.id, who: youLabel };
        }
      }
    }
    for (let i = idx - 1; i >= 0; i--) {
      if (list[i].role === "user") return { text: plain(list[i].text), id: list[i].id, who: youLabel };
    }
    return { text: "", id: "", who: "" };
  };

  const parseTagsInput = (raw) => [
    ...new Set(
      String(raw || "")
        .split(/[,，\s]+/u)
        .map((x) => x.replace(/^#/, "").trim())
        .filter(Boolean)
    ),
  ];

  globalThis.duomuBookmarks = {
    plain,
    plainOf,
    extractTitle,
    sort,
    parseSearchQuery,
    filter,
    matchSearch,
    findSourceQuery,
    parseTagsInput,
  };
})();
