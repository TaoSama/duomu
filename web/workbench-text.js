(() => {
  // Quoted paths can include spaces. Unquoted paths end at whitespace,
  // punctuation or an optional source line number. URLs have their own scheme.
  const localPath = /(?<![A-Za-z0-9_.%#/\\-])(?:[A-Za-z]:[\\/]|\\\\(?=[^\\\s])|~\/|\.{1,2}[\\/]|\/(?!\/))[\p{L}\p{N}._~@%+=/\\-]+/gu;
  const quotedPath = /`((?:[A-Za-z]:[\\/]|\\\\|~\/|\.{1,2}[\\/]|\/(?!\/))[^\n`]+)`/gu;
  const remoteURL = /([A-Za-z][A-Za-z0-9+.-]+:\/\/[^\s`<>"，。！？；、（）]+)/gu;
  const pathTokens = new RegExp([quotedPath.source, remoteURL.source, localPath.source].join("|"), "gu");
  // A bare slash can be prose or an app route. Require a path prefix or a nested file.
  const rootedPath = /^(?:[A-Za-z]:|\\\\|~\/|\.{1,2}[\\/]|\/(?:Users|home|data\d*|tmp|var|etc|opt|private|mnt|Volumes|root|usr|srv|workspaces?|Library|run|media|nix|snap)\/)/;
  const nestedFile = /^\/(?:[^/]+\/){2,}[^/]+\.[A-Za-z0-9]+$/;
  const hanAfterExtension = /(\.[A-Za-z0-9]+)\p{Script=Han}+$/u;
  const directoryPostposition = /(?<=[A-Za-z0-9])(?:[里上下]面?|内|中)$/u;
  const clean = (value) => String(value ?? "")
    .replace(/^[ \t]*```[^\n]*$/gm, "")
    .replace(/\bfile:\/\/(?:localhost(?=\/))?\/(?=[A-Za-z]:\/)/gi, "")
    .replace(/\bfile:\/\/(?:localhost(?=\/))?(?=\/)/gi, "")
    .replace(/<oai-mem-citation>[\s\S]*?<\/oai-mem-citation>/gi, "")
    .replace(/\[image:[^\]\n]+\]/g, "")
    .replace(/\[([^\]\n]+)\]\([^)\n]+\)/g, "$1")
    .replace(/^[ \t]*(?:[#>*•+-]+|\d+[.)])[ \t]+/gm, "")
    .replace(/\*\*|__/g, "").trim();
  const plain = (value) => value.replaceAll("`", "");
  const basename = (path) => path.replace(/[\\/]+$/, "").split(/[\\/]/).at(-1) || (globalThis.DuomuI18n?.t("wb.fileFallback", null, "文件") ?? "文件");
  function paths(raw, encode, renderPath) {
    const text = clean(raw);
    let previous = 0, output = "";
    for (const match of text.matchAll(pathTokens)) {
      if (match[2]) continue;
      const quoted = match[1];
      const path = quoted || match[0].replace(hanAfterExtension, "$1").replace(directoryPostposition, "");
      if (!quoted && !rootedPath.test(path) && !nestedFile.test(path)) continue;
      output += encode(plain(text.slice(previous, match.index))) + renderPath(basename(path), path);
      previous = match.index + (quoted ? match[0].length : path.length);
    }
    return output + encode(plain(text.slice(previous)));
  }

  const preview = (raw) => paths(raw, (value) => value, (name) => name);
  function clamp(value, max) {
    const letters = Array.from(value);
    return letters.length <= max ? value : letters.slice(0, max - 1).join("").trimEnd() + "…";
  }
  const line = (raw, max = 160) => clamp(preview(raw).replace(/\s+/g, " ").trim(), max);
  function heading(raw) {
    const first = preview(raw).split("\n", 1)[0]?.trim() || "";
    return first.split(/：|:(?![\d/])/, 1)[0].trim() || first;
  }
  const title = (raw, max = 56) => clamp(heading(raw), max);
  function briefTitle(raw) {
    const value = heading(raw);
    const phrase = value.split(/[，,]/, 1)[0].trim() || value;
    const max = 12;
    const letters = Array.from(phrase);
    if (letters.length <= max) return phrase;
    const prefix = letters.slice(0, max - 1).join("");
    const identifier = phrase.match(/^(?:\p{Script=Han}{0,4}\s*)\b([A-Za-z][A-Za-z0-9]*(?:[-_.][A-Za-z0-9]+)+)(?![\w…-]|\.[A-Za-z0-9])/u);
    if (identifier && identifier[0].length > prefix.length) return identifier[1];
    const whole = /[\w-]/.test(letters[max - 1]) ? prefix.replace(/[\w-]+$/, "") : prefix;
    const opens = [];
    for (const paren of whole.matchAll(/[()（）]/g)) {
      if (paren[0] === "(" || paren[0] === "（") opens.push(paren.index);
      else opens.pop();
    }
    const label = whole.slice(0, opens[0]).trimEnd();
    return label ? label + "…" : "";
  }
  const markup = (raw, esc) => paths(raw, esc, (name, path) => `<span class="wb-file-chip" title="${esc(path)}">${esc(name)}</span>`);

  window.duomuWorkbenchText = { preview, title, briefTitle, line, markup };
})();
