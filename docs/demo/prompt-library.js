const colliePromptLibrary = (() => {
  "use strict";
  const PATH = "/api/super/saved-prompts";
  const MAX_FIELD_NAME = 48, MAX_TITLE_RUNES = 60, MAX_TEXT_RUNES = 4000, MAX_ITEMS = 32;
  const FIELD_RE = new RegExp(String.raw`\{\{\?([^{}\r\n]{1,${MAX_FIELD_NAME}})\}\}`, "gu");
  const textOf = (value) => String(value ?? "");

  function fields(text) {
    return [...new Set([...textOf(text).matchAll(FIELD_RE)].map((match) => match[1].trim()).filter(Boolean))];
  }

  function uniqueFieldName(base, existing) {
    base = textOf(base).trim();
    if (!base || /[{}\r\n]/.test(base) || [...base].length > MAX_FIELD_NAME) return null;
    if (!existing.has(base)) return base;
    for (let n = 2; ; n++) {
      const suffix = ` ${n}`;
      const label = [...base].slice(0, MAX_FIELD_NAME - suffix.length).join("") + suffix;
      if (!existing.has(label)) return label;
    }
  }

  function fill(text, values) {
    return textOf(text).replace(FIELD_RE, (raw, label) => values?.get(label.trim()) || raw);
  }

  function append(before, text) {
    const draft = textOf(before);
    if (!draft) return textOf(text);
    const separator = draft.endsWith("\n\n") ? "" : draft.endsWith("\n") ? "\n" : "\n\n";
    return draft + separator + textOf(text);
  }

  function title(item) {
    const explicit = textOf(item?.title).trim();
    if (explicit) return explicit;
    const firstLine = textOf(item?.text).trim().split("\n", 1)[0];
    return [...firstLine].slice(0, 24).join("");
  }

  function highlight(text, esc, values) {
    const source = textOf(text);
    let html = "", from = 0;
    for (const match of source.matchAll(FIELD_RE)) {
      const key = match[1].trim();
      if (!key) continue;
      const value = values?.get(key) || "";
      html += esc(source.slice(from, match.index));
      html += `<mark class="prompt-field${value ? " filled" : ""}">${esc(value || key)}</mark>`;
      from = match.index + match[0].length;
    }
    return html + esc(source.slice(from));
  }

  // The full server snapshot is also the optimistic-concurrency token. Loads
  // and mutations are ordered locally so a late response cannot restore older data.
  function createStore(api) {
    let items = [], generation = 0;
    async function load() {
      const current = ++generation;
      const data = await api(PATH, { hub: false });
      if (current === generation) items = Array.isArray(data.items) ? data.items : [];
      return items;
    }
    async function mutate(body) {
      const current = ++generation;
      const data = await api(PATH, { body: { ...body, expected: items }, hub: false });
      if (current === generation && Array.isArray(data.items)) items = data.items;
      return items;
    }
    function clear() { generation++; items = []; }
    return { get items() { return items; }, load, mutate, clear };
  }

  return { PATH, MAX_TITLE_RUNES, MAX_TEXT_RUNES, MAX_ITEMS, fields, uniqueFieldName, fill, append, title, highlight, createStore };
})();
