(() => {
  "use strict";
  const tx = (k, zh, v) => globalThis.DuomuI18n
    ? globalThis.DuomuI18n.t(k, v, zh)
    : v ? String(zh).replace(/\{(\w+)\}/g, (_, m) => v[m] ?? "") : zh;
  const { esc } = window.duomuMarkdown;
  const icon = (name) => window.duomuIcons?.svg(name) || "";
  const CALLOUT = {
    NOTE: ["备注", "file-text"], TIP: ["提示", "zap"], IMPORTANT: ["重要", "info"],
    WARNING: ["警告", "alarm-clock"], CAUTION: ["谨慎", "shield-check"],
  };
  const STEPS = { done: ["已完成", "check"], failed: ["失败", "x"], running: ["进行中", ""], pending: ["待开始", ""] };

  const foldedCodeLines = 12;
  const codePreviewLines = 8;
  function diffCounts(lines) {
    let added = 0, removed = 0, before = 0, after = 0;
    for (const [index, line] of lines.entries()) {
      const header = /^@@ -\d+(?:,(\d+))? \+\d+(?:,(\d+))? @@/.exec(line);
      if (header) {
        before = Number(header[1] ?? 1);
        after = Number(header[2] ?? 1);
        continue;
      }
      if (line.startsWith("diff ")) before = after = 0;
      if (before <= 0 && after <= 0 && ((line.startsWith("--- ") && lines[index + 1]?.startsWith("+++ ")) ||
        (line.startsWith("+++ ") && lines[index - 1]?.startsWith("--- ")))) continue;
      if (line.startsWith("+")) { added++; after--; }
      if (line.startsWith("-")) { removed++; before--; }
      if (line.startsWith(" ")) { before--; after--; }
    }
    return `<span class="md-diff-counts"><span aria-label="${esc(tx("rich.diffAddedAria", "新增 {n} 行", { n: added }))}">+${added}</span><span aria-label="${esc(tx("rich.diffRemovedAria", "删除 {n} 行", { n: removed }))}">−${removed}</span></span>`;
  }

  function codeBlock(raw, language, codePre) {
    const lines = raw.split("\n");
    const stats = language === "diff" ? diffCounts(lines) : "";
    if (lines.length <= foldedCodeLines) return { stats, body: codePre(raw) };
    const full = codePre(raw, ' data-code-full hidden="until-found"');
    const preview = codePre(lines.slice(0, codePreviewLines).join("\n"), ' data-code-preview aria-hidden="true"');
    const button = `<button type="button" class="md-code-fold" aria-expanded="false" data-lines="${lines.length}">${tx("rich.expandCode", "展开代码（{n} 行）", { n: lines.length })}</button>`;
    return { stats, body: full + preview + button };
  }

  function fence(info, source, shareBlocks = false, rowAttr = null) {
    const [tag, ...label] = info.trim().split(/\s+/);
    let kind = tag.toLowerCase().replace(/^language-/, "");
    if (kind === "html" && /^(?:card|preview)$/i.test(label[0])) {
      label.shift();
      kind = "html-card";
    }
    if (!source.trim()) return "";
    const title = label.join(" ");
    if (kind === "mermaid" || kind === "svg" || kind === "html-card") {
      const card = kind === "html-card" ? "html" : kind;
      const defaultTitle = { mermaid: tx("rich.diagram", "图表"), svg: tx("rich.svg", "矢量图"), html: tx("rich.htmlCard", "HTML 卡片") }[card];
      const heading = title || defaultTitle;
      const srcLabel = esc(tx("rich.source", "源码"));
      const sourceButton = card !== "mermaid" ? `<button type="button" data-rich-source aria-label="${srcLabel}" data-tip="${srcLabel}" aria-pressed="false" disabled>${icon("file-code")}</button>` : "";
      const shareLabel = esc(tx("shareCard.diagramModalTitle", "导出图表为图片"));
      const shareButton = card === "mermaid" && shareBlocks ? `<button type="button" data-share-block="mermaid" data-i18n-tip="shareCard.diagramModalTitle" data-i18n-aria="shareCard.diagramModalTitle" aria-label="${shareLabel}" data-tip="${shareLabel}" disabled>${icon("image")}</button>` : "";
      const expandLabel = esc(card === "mermaid" ? tx("rich.expandDiagram", "放大图表") : tx("rich.expandSvg", "放大矢量图"));
      const expandButton = card !== "html" ? `<button type="button" data-rich-expand aria-label="${expandLabel}" data-tip="${expandLabel}" disabled>${icon("maximize-2")}</button>` : "";
      return `<figure class="rich-card" data-rich-card="${card}">
        <figcaption><span>${esc(heading)}</span><span class="rich-actions" title="">${sourceButton}${shareButton}${expandButton}</span></figcaption>
        <div class="rich-canvas"></div><pre class="rich-source" hidden>${esc(source)}</pre>
      </figure>`;
    }
    if (kind !== "kpi" && kind !== "timeline") return "";
    const rows = source.split("\n").map((line, index) => ({ line, index }))
      .filter(({ line }) => line.trim())
      .map(({ line, index }) => ({ cells: line.split(/(?<!\\)\|/).map((cell) => cell.trim().replace(/\\\|/g, "|")), index }));
    const itemAttr = (index) => rowAttr ? rowAttr(index) : "";
    if (kind === "kpi" && rows.every(({ cells }) => cells.length >= 2 && cells.length <= 3)) {
      return `<dl class="rich-kpi">${rows.map(({ cells: [name, value, note], index }) =>
        `<div${itemAttr(index)}><dt>${esc(name)}</dt><dd>${esc(value)}</dd>${note ? `<dd class="rich-kpi-note">${esc(note)}</dd>` : ""}</div>`).join("")}</dl>`;
    }
    if (kind === "timeline" && rows.every(({ cells: [state, line, extra] }) => Object.hasOwn(STEPS, state) && line && extra === undefined)) {
      return `<ol class="rich-timeline">${rows.map(({ cells: [state, line], index }) => {
        const [zhLabel, glyph] = STEPS[state];
        const stepLabel = tx("rich.step." + state, zhLabel);
        return `<li data-step="${state}"${state === "running" ? ' aria-current="step"' : ""}${itemAttr(index)}><span class="rich-step" aria-hidden="true">${icon(glyph)}</span><strong>${stepLabel}</strong><span>${esc(line)}</span></li>`;
      }).join("")}</ol>`;
    }
    return "";
  }

  function inline(text, keep) {
    return (window.duomuMemoryCite?.inline(text, keep) ?? text)
      .replace(/&lt;kbd&gt;([^\u0001\n]+?)&lt;\/kbd&gt;/gi, (_, value) => keep(`<kbd>${value}</kbd>`))
      .replace(/\[\[([^|\]\u0001\n]+)\|([^\]\u0001\n]+)\]\]/g,
        (_, label, detail) => keep(`<button class="rich-entity" type="button" data-rich-entity="${detail}">${icon("file-text")}<span>${label}</span></button>`));
  }

  function highlight(text, keep) {
    return text.replace(/(?<!~)~~(?![~\s])([^~\n]*?[^~\s])~~(?!~)/g, "<del>$1</del>")
      .replace(/(?<![A-Za-z0-9_=])==(?=[^=\s\u0001])([^=\u0001\n]*?[^=\s\u0001])==(?![A-Za-z0-9_=])/gu,
        (_, value) => keep(`<mark class="rich-mark">${value}</mark>`));
  }

  function forgeReference(href) {
    if (!/^https?:\/\/(?:github\.com(?=[:/])|[^/]+\/.*\/-\/)/i.test(href)) return null;
    let url;
    try { url = new URL(href); } catch (error) {
      if (error instanceof TypeError) return null;
      throw error;
    }
    if (url.username || url.password || !/^https?:$/.test(url.protocol)) return null;
    const github = url.hostname === "github.com";
    const path = url.pathname;
    const numbered = github
      ? /^\/[^/]+\/[^/]+\/(pull|issues)\/(\d+)(?:\/|$)/.exec(path)
      : /^\/(?:[^/]+\/){2,}-\/(merge_requests|issues)\/(\d+)(?:\/|$)/.exec(path);
    if (numbered) {
      const type = numbered[1] === "issues" ? "Issue" : "PR";
      return { type, label: `${type} #${numbered[2]}` };
    }
    const release = github
      ? /^\/[^/]+\/[^/]+\/releases\/(tag\/(.+?)|latest)\/?$/.exec(path)
      : /^\/(?:[^/]+\/){2,}-\/releases\/(permalink\/latest|[^/]+)\/?$/.exec(path);
    if (!release) return null;
    const tag = (github ? release[2] || release[1] : release[1]).replace(/^permalink\//, "");
    try {
      return { type: "Release", label: "Release " + decodeURIComponent(tag) };
    } catch (error) {
      if (error instanceof URIError) return { type: "Release", label: "Release " + tag };
      throw error;
    }
  }

  function fileLineReference(target) {
    const suffix = /(?:#L([1-9]\d*)(?:-L?\d+)?|:([1-9]\d*)(?:[-:]\d+)?)$/i.exec(target);
    const path = suffix ? target.slice(0, suffix.index) : target;
    if (suffix?.[2] && !/[./]/.test(path)) return { path: target, line: 0 };
    const number = suffix ? Number(suffix[1] || suffix[2]) : 0;
    return { path, line: Number.isSafeInteger(number) ? number : 0 };
  }

  function references({ cwd, workers, fileLinkAttrs }) {
    const { unesc } = window.duomuMarkdown;
    const workerLinks = new Map(workers);
    const relativePath = /^(?:(?:[\p{L}\p{N}_.@%+~-]+\/)+[\p{L}\p{N}_.@%+~-]+|[\p{L}\p{N}_.@%+~-]+\.[a-z][a-z0-9]{0,9})$/iu;
    const fileExtension = /\.[a-z][a-z0-9]{0,9}$/i;
    const isRelativeReference = (path, line) => relativePath.test(path) &&
      (fileExtension.test(path) ? Boolean(line || path.includes("/")) : Boolean(line && /^\.{1,2}\//.test(path)));
    const barePath = /(?<![\p{L}\p{N}_.@%+~:/-])(?:~?\/)?(?:[\p{L}\p{N}_.@%+~-]+\/)*[\p{L}\p{N}_.@%+~-]+(?:#L[1-9]\d*(?:-L?\d+)?|:[1-9]\d*(?:[-:]\d+)?)?(?![\w/#:-])/giu;
    const workerToken = /\u0001\d+\u0001|(?<![\w-])[\w-]+(?![\w-])/g;
    const url = (href, label, expandedLabel = label) => {
      const ref = forgeReference(href);
      if (!ref) return "";
      const hasType = /^(?:PR|MR|Issue|Release)\b/i.test(expandedLabel?.replace(/<[^>]*>/g, "").trimStart());
      const prefix = label && !hasType ? ref.type + " " : "";
      return `<a class="url chat-ref" href="${esc(href)}" target="_blank" rel="noopener noreferrer" title="${esc(href)}">${prefix}${label || esc(ref.label)}</a>`;
    };
    const file = (attrs, label, line, scope = "") => {
      const styled = attrs.replace('class="fpath', 'class="fpath chat-ref');
      return `<a ${styled}${scope}${line ? ` data-file-line="${line}"` : ""}>${label}</a>`;
    };
    const relative = (path, label, line) =>
      file(`class="fpath" href="#" data-chat-file="${esc(path)}" title="${esc(path)}"`, label, line);
    return {
      url, file, relative,
      code(raw, absolute, label) {
        const { path, line } = fileLineReference(raw);
        if (absolute && line) return file(fileLinkAttrs(path, esc(path), esc(raw)), label, line);
        if (cwd && isRelativeReference(path, line)) return relative(path, label, line);
        return workerLinks.get(raw) || (/^https?:\/\//i.test(raw) && url(raw)) || "";
      },
      paths(text, keep) {
        return text.replace(barePath, (token) => {
          const raw = unesc(token);
          const { path, line } = fileLineReference(raw);
          if (/^(?:~?\/)/.test(path)) {
            return line && relativePath.test(path.replace(/^~?\//, ""))
              ? keep(file(fileLinkAttrs(path, esc(path), token), token, line)) : token;
          }
          const relativePathText = path.replace(/\.+$/, "");
          if (!cwd || !isRelativeReference(relativePathText, line)) return token;
          return keep(relative(relativePathText, line ? token : esc(relativePathText), line)) + (line ? "" : esc(raw.slice(relativePathText.length)));
        });
      },
      workers(text, keep) {
        return workerLinks.size ? text.replace(workerToken, (word) => workerLinks.has(word) ? keep(workerLinks.get(word)) : word) : text;
      },
    };
  }

  function table(markup, columns, source, shareBlocks = false) {
    const size = columns <= 3 ? "small" : "wide";
    const button = (format, label) => `<button type="button" class="md-table-copy" data-table-format="${format}" aria-label="${esc(label)}" title="${esc(label)}">${format}</button>`;
    const shareLabel = tx("shareCard.tableModalTitle", "导出表格为图片");
    const share = shareBlocks ? `<button type="button" class="md-table-share" data-share-block="table" data-i18n-title="shareCard.tableModalTitle" data-i18n-aria="shareCard.tableModalTitle" aria-label="${esc(shareLabel)}" title="${esc(shareLabel)}">${icon("image")}<span data-i18n="shareCard.blockExport">${tx("shareCard.blockExport", "出图")}</span></button>` : "";
    return `<div class="rich-table" data-table-source="${esc(source)}"><div class="md-table-tools">${button("TSV", tx("rich.copyTsv", "复制为 Excel（TSV）"))}${button("MD", tx("rich.copyMd", "复制为 Markdown"))}${share}</div><div class="md-table md-table-${size}" tabindex="0" role="region" aria-label="${esc(tx("md.dataTable", "数据表格"))}">${markup}</div>${size === "wide" ? `<span class="md-table-scroll-hint">${tx("rich.scrollHint", "↔ 左右滑动")}</span>` : ""}</div>`;
  }

  function listItem(text, inlineText, indent, itemAttrs = "") {
    const task = text.match(/^\[([ xX])\](?:\s+|$)(.*)/);
    if (!task) return `<li${itemAttrs}>${inlineText(text)}</li>`;
    const nested = indent ? ` style="--task-depth:${Math.min(8, Math.ceil(indent / 2))}"` : "";
    return `<li class="rich-task"${itemAttrs}${nested}><input type="checkbox" disabled${task[1] !== " " ? " checked" : ""} aria-label="${esc(task[1] !== " " ? tx("rich.taskDone", "已完成") : tx("rich.taskTodo", "待完成"))}"><span>${inlineText(task[2])}</span></li>`;
  }

  function calloutMarker(line) {
    const marker = line.match(/^\[!([A-Z]+)\]\s*(.*)$/i);
    const tone = marker?.[1].toUpperCase();
    return Object.hasOwn(CALLOUT, tone) ? { tone, title: marker[2] } : null;
  }

  function callout({ tone, title }, inlineText, body, headerAttrs = "") {
    const [zhLabel, glyph] = CALLOUT[tone];
    const label = tx("rich.callout." + tone, zhLabel);
    return `<aside class="rich-callout" data-tone="${tone.toLowerCase()}"><strong${headerAttrs}>${icon(glyph)}<span>${title ? inlineText(title) : label}</span></strong>${body ? `<div>${body}</div>` : ""}</aside>`;
  }

  // The input is already escaped and fences are opaque placeholders.
  function detailsBlocks(lines, inlineText, lineAttrs = null) {
    const openTag = /^ {0,3}&lt;details( open)?&gt;[ \t]*(.*?)\s*$/i;
    const summaryTag = /^ {0,3}&lt;summary&gt;(.*?)&lt;\/summary&gt;[ \t]*/i;
    const closeTag = /&lt;\/details&gt;\s*$/i;
    const closeBlock = "</div></details>";
    const tagAttr = (a, b = a) => lineAttrs ? lineAttrs(a, b) : "";
    const heading = (block) => `<details class="rich-details"${block.open ? " open" : ""}><summary${tagAttr(block.summaryLine ?? block.start)}>${icon("chevron-right")}<span>${block.title ? inlineText(block.title) : tx("rich.details", "详情")}</span></summary><div class="rich-details-body">`;
    const stack = [], matches = [];
    for (let i = 0; i < lines.length; i++) {
      const open = openTag.exec(lines[i]);
      if (open) {
        const block = { start: i, open: !!open[1] };
        let body = open[2], summaryLine = i;
        if (!body) {
          while (summaryLine + 1 < lines.length && !lines[summaryLine + 1].trim()) summaryLine++;
          summaryLine++;
          body = lines[summaryLine] ?? "";
        }
        const summary = summaryTag.exec(body);
        if (summary && summaryLine !== i) block.summaryLine = i = summaryLine;
        block.valid = !/^\s*&lt;summary\b/i.test(body) || Boolean(summary && !summary[1].includes("\u0000"));
        block.title = summary?.[1].trim();
        if (summary) body = body.slice(summary[0].length);
        if (summaryLine === block.start || summary) {
          const closeInline = closeTag.exec(body);
          if (closeInline) {
            if (block.valid) matches.push({ ...block, inlineBody: body.slice(0, closeInline.index) });
            continue;
          }
          block.inlineBody = body;
        }
        stack.push(block);
        continue;
      }
      const close = closeTag.exec(lines[i]);
      if (close && stack.length) {
        const block = stack.pop();
        if (block.valid) matches.push({ ...block, end: i, tail: lines[i].slice(0, close.index).trim() });
      }
    }
    const blocks = new Map();
    const content = (text, lineIdx) => text?.trim()
      ? `<p>${lineAttrs ? `<span${tagAttr(lineIdx)}>${inlineText(text)}</span>` : inlineText(text)}</p>`
      : "";
    for (const block of matches) {
      if (stack.length && block.start >= stack[0].start) continue;
      const start = heading(block) + content(block.inlineBody, block.summaryLine ?? block.start);
      blocks.set(block.start, block.end === undefined ? start + closeBlock : start);
      if (block.summaryLine !== undefined) blocks.set(block.summaryLine, "");
      if (block.end !== undefined) blocks.set(block.end, content(block.tail, block.end) + closeBlock);
    }
    return blocks;
  }

  const isEscapedAt = (s, idx) => {
    let bs = 0;
    for (let k = idx - 1; k >= 0 && s[k] === "\\"; k--) bs++;
    return (bs & 1) === 1;
  };
  const hasUnescapedToken = (s, token) => {
    for (let p = s.indexOf(token); p >= 0; p = s.indexOf(token, p + token.length)) {
      if (!isEscapedAt(s, p)) return true;
    }
    return false;
  };
  // Heuristic for \(...\) and \[...\] so genuine LaTeX formulas render while
  // CommonMark-escaped prose like \(parens\) or \[brackets\] unescapes cleanly.
  function looksLikeLatexMath(raw) {
    const s = String(raw || "").trim();
    if (!s || /https?:\/\//i.test(s)) return false;
    if (/\\(?:[A-Za-z]+|[,;:!{}|%#$&_])/.test(s)) return true;
    if (/[=^_+<>~±×÷≈≠≤≥∞∑∫√∂∇∈∉⊂⊆∪∩∀∃→←↔⇒⇔α-ωΑ-Ω]/.test(s)) return true;
    if (/(?:^|\s)-\s*[A-Za-z0-9(\\]|(?<![A-Za-z])[A-Za-z0-9)\]]\s*-\s*(?:\d+|[A-Za-z](?![A-Za-z])|[(\\]|[A-Za-z]\()/.test(s)) return true;
    if (/^(?:\d+(?:\.\d+)?|[A-Za-z])(?:\s*[\/\*]\s*(?:\d+(?:\.\d+)?|[A-Za-z]))+$/.test(s)) return true;
    if (/^(?:\d+[A-Za-z]['′]?|[A-Za-z]['′]?(?:\s*,\s*[A-Za-z]['′]?)*|[A-Za-z]\([^()\n]+\)|\|[^|\n]+\|)$/.test(s)) return true;
    return false;
  }
  function renderMath(tex, displayMode, inlineWrap = false) {
    const src = String(tex || "").trim();
    if (!src) return "";
    const k = typeof katex !== "undefined" ? katex : (typeof globalThis !== "undefined" ? globalThis.katex : null);
    if (k && typeof k.renderToString === "function") {
      try {
        const html = k.renderToString(src, {
          displayMode: !!displayMode,
          throwOnError: false,
          errorColor: "var(--attn)",
          strict: "ignore",
          trust: false,
          maxSize: 20,
          maxExpand: 1000,
        });
        if (displayMode) {
          const mathAria = esc(tx("md.mathAria", "数学公式"));
          return inlineWrap
            ? `<span class="md-math-block" role="region" aria-label="${mathAria}">${html}</span>`
            : `<div class="md-math-block" tabindex="0" role="region" aria-label="${mathAria}">${html}</div>`;
        }
        return `<span class="md-math">${html}</span>`;
      } catch {}
    }
    return displayMode
      ? (inlineWrap
        ? `<span class="md-math-block md-math-fallback"><code>${esc(src)}</code></span>`
        : `<div class="md-math-block md-math-fallback"><code>${esc(src)}</code></div>`)
      : `<span class="md-math md-math-fallback"><code>${esc(src)}</code></span>`;
  }
  // Inline rendering treats each line separately and pairs equal backtick runs.
  function inlineCodeEnds(text) {
    const ends = new Map(), next = new Map();
    for (const { 0: run, index } of [...text.matchAll(/`+|\n/g)].reverse()) {
      if (run === "\n") {
        next.clear();
        continue;
      }
      if (next.has(run.length)) ends.set(index, next.get(run.length));
      // A backslash can escape the first tick, leaving a shorter opening run.
      if (next.has(run.length - 1)) ends.set(index + 1, next.get(run.length - 1));
      next.set(run.length, index + run.length);
    }
    return ends;
  }

  function extractFences(text, storeCode, spans, blocks, hideComments) {
    const fenceStart = /^( {0,3})(`{3,}|~{3,})([^\n]*)$/gm;
    const scanComments = hideComments && text.includes("<!--");
    const tokens = scanComments ? new RegExp(fenceStart.source + /|`+|<!--|\\[\\`<]/.source, "gm") : fenceStart;
    const codeEnds = scanComments ? inlineCodeEnds(text) : null;
    let comments = scanComments;
    let result = "", cursor = 0, open;
    while ((open = tokens.exec(text))) {
      const [line, indent, fence, info] = open;
      if (!fence) {
        if (line[0] === "`") {
          tokens.lastIndex = codeEnds.get(open.index) ?? tokens.lastIndex;
        } else if (comments && line === "<!--") {
          const end = text.indexOf("-->", tokens.lastIndex);
          if (end < 0) {
            comments = false;
          } else {
            result += text.slice(cursor, open.index);
            cursor = tokens.lastIndex = end + 3;
          }
        }
        continue;
      }
      if (fence[0] === "`" && info.includes("`")) {
        if (scanComments) {
          const start = open.index + indent.length;
          tokens.lastIndex = codeEnds.get(start) ?? start + fence.length;
        }
        continue;
      }
      const contentStart = open.index + line.length + 1;
      const closeFence = new RegExp("^ {0,3}" + fence[0] + "{" + fence.length + ",}[ \\t]*$", "gm");
      closeFence.lastIndex = contentStart;
      const close = closeFence.exec(text);
      let code = text.slice(contentStart, close ? close.index : text.length);
      if (indent) code = code.replace(new RegExp("^ {1," + indent.length + "}", "gm"), "");
      if (spans) spans.set(blocks.length, text.slice(open.index, close ? close.index : text.length).split("\n").length - 1);
      result += text.slice(cursor, open.index) + storeCode(info, code);
      if (!close) return result;
      cursor = tokens.lastIndex = close.index + close[0].length;
    }
    return result + text.slice(cursor);
  }

  function extractMathBlocks(text, blocks, blockSpans) {
    const rawLines = text.split("\n");
    const outLines = [];
    for (let i = 0; i < rawLines.length; i++) {
      const line = rawLines[i];
      const trimmed = line.trim();
      if (trimmed.startsWith("$$")) {
        if (trimmed.length > 4 && trimmed.endsWith("$$") && !isEscapedAt(trimmed, trimmed.length - 2)) {
          const inner = trimmed.slice(2, -2);
          if (inner.trim() && !hasUnescapedToken(inner, "$$")) {
            blocks.push(renderMath(inner, true));
            outLines.push(`\u0000${blocks.length - 1}\u0000`);
            continue;
          }
        }
        const afterOpen = trimmed.slice(2);
        if (!hasUnescapedToken(afterOpen, "$$")) {
          let matched = false;
          for (let j = i + 1; j < rawLines.length; j++) {
            const nextTrim = rawLines[j].trim();
            if (!nextTrim || /^\u0000\d+\u0000$/.test(nextTrim)) break;
            const rt = rawLines[j].trimEnd();
            if (rt.endsWith("$$") && !isEscapedAt(rt, rt.length - 2)) {
              const beforeClose = rt.slice(0, -2);
              if (!hasUnescapedToken(beforeClose, "$$")) {
                const expr = [afterOpen, ...rawLines.slice(i + 1, j), beforeClose].join("\n").trim();
                if (expr) {
                  blockSpans?.set(blocks.length, j - i);
                  blocks.push(renderMath(expr, true));
                  outLines.push(`\u0000${blocks.length - 1}\u0000`);
                  i = j;
                  matched = true;
                }
              }
              break;
            }
            if (hasUnescapedToken(rawLines[j], "$$")) break;
          }
          if (matched) continue;
        }
      } else if (trimmed.startsWith("\\[")) {
        if (trimmed.length > 4 && trimmed.endsWith("\\]") && !isEscapedAt(trimmed, trimmed.length - 2)) {
          const inner = trimmed.slice(2, -2);
          if (!hasUnescapedToken(inner, "\\]") && looksLikeLatexMath(inner)) {
            blocks.push(renderMath(inner, true));
            outLines.push(`\u0000${blocks.length - 1}\u0000`);
            continue;
          }
        }
        const afterOpen = trimmed.slice(2);
        if (!hasUnescapedToken(afterOpen, "\\]")) {
          let matched = false;
          for (let j = i + 1; j < rawLines.length; j++) {
            const nextTrim = rawLines[j].trim();
            if (!nextTrim || /^\u0000\d+\u0000$/.test(nextTrim)) break;
            const rt = rawLines[j].trimEnd();
            if (rt.endsWith("\\]") && !isEscapedAt(rt, rt.length - 2)) {
              const beforeClose = rt.slice(0, -2);
              if (!hasUnescapedToken(beforeClose, "\\]")) {
                const expr = [afterOpen, ...rawLines.slice(i + 1, j), beforeClose].join("\n").trim();
                if (looksLikeLatexMath(expr)) {
                  blockSpans?.set(blocks.length, j - i);
                  blocks.push(renderMath(expr, true));
                  outLines.push(`\u0000${blocks.length - 1}\u0000`);
                  i = j;
                  matched = true;
                }
              }
              break;
            }
            if (hasUnescapedToken(rawLines[j], "\\]")) break;
          }
          if (matched) continue;
        }
      }
      outLines.push(line);
    }
    return outLines.join("\n");
  }
  const findLatexClose = (s, start, closeCh) => {
    for (let j = start; j < s.length; j++) {
      const ch = s[j];
      if (ch === "`") return -1;
      if (ch === "\\") {
        if (s[j + 1] === closeCh) return j;
        j++;
      }
    }
    return -1;
  };
  const findDoubleDollarClose = (s, start) => {
    for (let j = start; j < s.length - 1; j++) {
      if (s[j] === "`") return -1;
      if (s[j] === "\\") { j++; continue; }
      if (s[j] === "$" && s[j + 1] === "$") return j;
    }
    return -1;
  };
  const findDollarClose = (s, start) => {
    let braces = 0;
    for (let j = start; j < s.length; j++) {
      const ch = s[j];
      if (ch === "`") return -1;
      if (ch === "\\") { j++; continue; }
      if (ch === "{") { braces++; continue; }
      if (ch === "}") { if (--braces < 0) return -1; continue; }
      if (ch === "$") {
        if (j === start || braces !== 0) return -1;
        if (s[j + 1] === "$") return -1;
        if (/\s/.test(s[j - 1])) return -1;
        if (j + 1 < s.length && /[A-Za-z0-9_${]/.test(s[j + 1])) return -1;
        return j;
      }
    }
    return -1;
  };
  const INLINE_MATH_CJK_RE = /[\u3000-\u303f\u3040-\u30ff\u3400-\u4dbf\u4e00-\u9fff\uac00-\ud7af\uff00-\uffef]/;
  const LATEX_TEXT_CMD_RE = /\\(?:text[a-z]*|math[a-z]*|operatorname\*?|mbox|hbox)\s*\{[^{}]*\}/g;
  const isInlineDollarMath = (raw) => {
    const s = String(raw || "");
    if (!s) return false;
    let stripped = s;
    for (let k = 0; k < 3; k++) {
      const next = stripped.replace(LATEX_TEXT_CMD_RE, "");
      if (next === stripped) break;
      stripped = next;
    }
    if (INLINE_MATH_CJK_RE.test(stripped)) return false;
    if (!s.includes("\\") && /^\d+(?:,\d{3})*(?:\.\d+)?/.test(s)) {
      if (/[A-Za-z]{2,}|[–—~]|^\d+(?:,\d{3})*(?:\.\d+)?\s+\(\d/.test(s)) return false;
    }
    return true;
  };
  window.duomuMarkdownMath = { extractMathBlocks, looksLikeLatexMath, renderMath, findLatexClose, findDoubleDollarClose, findDollarClose, isInlineDollarMath };
  window.duomuRichContent = { extractFences, fence, codeBlock, inline, highlight, references, fileLineReference, table, listItem, calloutMarker, callout, detailsBlocks };
})();
