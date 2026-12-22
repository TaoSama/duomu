// Hydrate rich cards only after Markdown has inserted their escaped source.
(() => {
  "use strict";
  const tx = (k, zh, v) => globalThis.DuomuI18n
    ? globalThis.DuomuI18n.t(k, v, zh)
    : v ? String(zh).replace(/\{(\w+)\}/g, (_, m) => v[m] ?? "") : zh;
  const { esc } = window.duomuMarkdown;
  const { svg: icon } = window.duomuIcons;
  const SVG_NS = "http://www.w3.org/2000/svg";
  const htmlTags = new Set("article section header footer h1 h2 h3 h4 p div span small strong em b i code kbd mark pre dl dt dd ul ol li table thead tbody tr th td details summary label input hr br".split(" "));
  const svgTags = new Set("svg g title desc line polyline polygon path rect circle ellipse text tspan defs linearGradient radialGradient stop clipPath marker".split(" "));
  const svgGeometry = new Set("viewBox width height x y x1 y1 x2 y2 cx cy rx ry r fx fy fr dx dy offset stroke-width stroke-dasharray stroke-dashoffset stroke-miterlimit fill-opacity stroke-opacity stop-opacity opacity font-size markerWidth markerHeight refX refY".split(" "));
  const svgDefinitions = new Set(["linearGradient", "radialGradient", "clipPath", "marker"]);
  const svgReferences = new Set(["clip-path", "marker-start", "marker-mid", "marker-end"]);
  const svgPaint = new Set("fill stroke stop-color".split(" "));
  const svgEnums = {
    "fill-rule": /^(evenodd|nonzero)$/, "clip-rule": /^(evenodd|nonzero)$/,
    "stroke-linejoin": /^(miter|round|bevel)$/, "stroke-linecap": /^(butt|round|square)$/,
    "font-weight": /^(normal|bold|[1-9]00)$/, "text-anchor": /^(start|middle|end)$/,
    "dominant-baseline": /^(auto|middle|central|hanging|alphabetic)$/,
    markerUnits: /^(userSpaceOnUse|strokeWidth)$/,
    orient: /^(?:auto(?:-start-reverse)?|[+-]?(?:\d+(?:\.\d*)?|\.\d+)(?:deg|grad|rad|turn)?)$/,
    "gradientUnits": /^(userSpaceOnUse|objectBoundingBox)$/,
    "preserveAspectRatio": /^(?:none|x(?:Min|Mid|Max)Y(?:Min|Mid|Max)(?: (?:meet|slice))?)$/,
  };
  const paletteNames = ["bg", "bg-2", "bg-3", "line", "line-2", "fg", "t-meta", "t-secondary",
    "accent", "info", "ok", "attn", "danger", "sans", "mono", "fs-body", "fs-meta", "fs-small", "lh-ui", "round"];
  const literalPaint = /^(?:[a-z]+|#[\da-f]{3,8}|(?:rgb|hsl)a?\([\d.,%/ +\-]+\))$/i;
  const themePaint = /^var\(\s*--(?:bg|bg-2|bg-3|fg|t-meta|accent|info|ok|attn|danger|line|line-2)\s*(,|(?=\)))/i;
  const numbers = /^[\dEe.,% +\-]+$/;
  const transforms = /^(?:(?:translate|scale|rotate|skewX|skewY|matrix)\([\dEe., +\-]+\)[ ,]*)+$/;
  const fragment = /^url\(#([A-Za-z_][\w.-]*)\)$/;
  const localId = /^[A-Za-z_][\w.-]*$/;
  const limit = 100000;
  let svgSequence = 0;

  function validPaint(value) {
    let variable;
    while ((variable = themePaint.exec(value)) && value.endsWith(")")) {
      if (!variable[1]) return variable[0].length === value.length - 1;
      value = value.slice(variable[0].length, -1).trim();
    }
    return literalPaint.test(value);
  }

  function safeSVG(source) {
    if (source.length > limit || /<!DOCTYPE/i.test(source)) return null;
    const doc = new DOMParser().parseFromString(source, "image/svg+xml");
    const root = doc.documentElement;
    if (root.localName !== "svg" || doc.querySelector("parsererror")) return null;
    const ids = new Map();
    const prefix = `rich-svg-${++svgSequence}-`;
    root.querySelectorAll("[id]").forEach((el) => {
      if (svgDefinitions.has(el.localName) && localId.test(el.id)) ids.set(el.id, prefix + el.id);
    });
    function copy(node, depth = 0) {
      if (depth > 64) return null;
      if (node.nodeType === Node.TEXT_NODE) return document.createTextNode(node.data);
      const name = node.localName;
      if (!svgTags.has(name) || (node.namespaceURI && node.namespaceURI !== SVG_NS)) return null;
      const el = document.createElementNS(SVG_NS, name);
      for (const { namespaceURI, localName: key, value: raw } of node.attributes) {
        if (namespaceURI) continue;
        const value = raw.trim();
        const ref = fragment.exec(value)?.[1];
        if (key === "id" && svgDefinitions.has(name) && ids.has(value)) {
          el.id = ids.get(value);
        } else if ((svgPaint.has(key) || svgReferences.has(key)) && ids.has(ref)) {
          el.setAttribute(key, `url(#${ids.get(ref)})`);
        } else if ((svgPaint.has(key) && validPaint(value))
          || (svgGeometry.has(key) && numbers.test(value))
          || (key === "points" && numbers.test(value))
          || (key === "d" && /^[\dEeMmZzLlHhVvCcSsQqTtAa., +\-]+$/.test(value))
          || ((key === "transform" || key === "gradientTransform") && transforms.test(value))
          || (Object.hasOwn(svgEnums, key) && svgEnums[key].test(value))
          || key === "aria-label") {
          el.setAttribute(key, value);
        } else if (key === "data-note") {
          el.dataset.note = value;
          el.setAttribute("role", "button");
          el.setAttribute("tabindex", "0");
          el.setAttribute("aria-pressed", "false");
        }
      }
      for (const child of node.childNodes) {
        const safe = copy(child, depth + 1);
        if (safe) el.append(safe);
      }
      return el;
    }
    const svg = copy(root);
    if (svg) {
      if (!svg.querySelector("[data-note]")) svg.setAttribute("role", "img");
      svg.classList.toggle("rich-svg-light", svgNeedsLightBackground(svg));
    }
    return svg;
  }

  function safeHTML(source) {
    const template = document.createElement("template");
    template.innerHTML = source;
    const content = document.createElement("div");
    function copy(parent, children) {
      for (const node of children) {
        if (node.nodeType === Node.TEXT_NODE) {
          parent.append(document.createTextNode(node.data));
          continue;
        }
        const tag = node.localName;
        if (!htmlTags.has(tag) || node.namespaceURI !== "http://www.w3.org/1999/xhtml") continue;
        const el = document.createElement(tag);
        if (tag === "details" && node.hasAttribute("open")) el.open = true;
        if (tag === "input") {
          if (node.type !== "checkbox" && node.type !== "radio") continue;
          el.type = node.type;
          if (node.defaultChecked) el.defaultChecked = true;
        }
        if (node.hasAttribute("aria-label")) el.setAttribute("aria-label", node.getAttribute("aria-label"));
        copy(el, node.childNodes);
        parent.append(el);
      }
    }
    copy(content, template.content.childNodes);
    return content.innerHTML;
  }

  function palette(computed = getComputedStyle(document.documentElement)) {
    return Object.fromEntries(paletteNames.map((name) => [`--${name}`, computed.getPropertyValue(`--${name}`).trim()]));
  }
  const bareCSP = "default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; form-action 'none'";
  const frameHead = (csp) => `<!doctype html><html lang="${globalThis.DuomuI18n?.isEn?.() ? "en" : "zh-CN"}"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><meta http-equiv="Content-Security-Policy" content="${csp}">`;
  const cardStyle = `
    body{display:flow-root;margin:4px 0; color:var(--fg); font:var(--fs-body)/var(--lh-ui) var(--sans); overflow-wrap:anywhere}
    :is(h1,h2,h3,h4,p,ul,ol,dl,pre){margin:0 0 .55em}
    :is(summary,label){cursor:pointer;color:var(--t-secondary)}
    details{margin-bottom:.55em}
    input{accent-color:var(--accent)}
    pre{white-space:pre-wrap}
    :is(code,kbd,pre){font-family:var(--mono)}
    table{border-collapse:collapse}
    :is(td,th){padding:.25em .45em;text-align:start;border-bottom:1px solid var(--line-2)}
    :is(code,kbd,mark){color:inherit;background:var(--bg-3)}`;

  // Only this app-owned script runs. The card markup is rebuilt from the semantic allowlist.
  const cardScript = "data:text/javascript," + encodeURIComponent(`
    const body = document.body;
    function size() {
      parent.postMessage({ type: "collie-html-card-size", height: Math.ceil(body.getBoundingClientRect().height) + 8 }, "*");
    }
    addEventListener("message", (event) => {
      if (event.source !== parent || event.data?.type !== "collie-html-card-theme") return;
      for (const [key, value] of Object.entries(event.data.palette)) {
        document.documentElement.style.setProperty(key, value);
      }
      document.documentElement.style.colorScheme = event.data.theme;
    });
    new ResizeObserver(size).observe(body);
    size();
  `);

  function syncHTML(frame) {
    frame.contentWindow?.postMessage({
      type: "collie-html-card-theme", palette: palette(),
      theme: document.documentElement.dataset.theme === "dark" ? "dark" : "light",
    }, "*");
  }

  function mountHTML(canvas, title, source) {
    const frame = document.createElement("iframe");
    frame.title = title;
    frame.setAttribute("sandbox", "allow-scripts");
    frame.className = "rich-html-card";
    frame.height = 140;
    frame.addEventListener("load", () => syncHTML(frame), { once: true });
    frame.srcdoc = frameHead(bareCSP + "; script-src data:") +
      `<style>${cardStyle}</style></head><body>${safeHTML(source)}<script src="${cardScript}"></script></body></html>`;
    canvas.append(frame);
  }

  window.addEventListener("message", (event) => {
    if (event.origin !== "null" || event.data?.type !== "collie-html-card-size" || !Number.isFinite(event.data.height)) return;
    const frame = [...document.querySelectorAll(".rich-html-card")].find((element) => element.contentWindow === event.source);
    if (frame) frame.height = Math.max(8, event.data.height);
  });

  const base = new URL(".", document.currentScript.src);
  let diagramScripts;
  const diagramStyle = `
    html{background:var(--bg-2);color-scheme:var(--diagram-scheme, light)}
    body{margin:0;color:var(--fg);font:var(--fs-small)/var(--lh-ui) var(--sans)}
    svg{display:block;width:100%;height:auto;max-height:350px;margin:auto}
    .diagram-scroll{overflow:auto;overscroll-behavior-x:contain}
    .diagram-scroll svg{max-height:none}
    svg .node :is(rect,polygon,path,circle,ellipse){fill:var(--bg)!important;stroke:var(--line-2)!important}
    svg .node :is(text,tspan){fill:var(--fg)!important}
    svg :is(rect.actor,.labelBox){fill:var(--bg)!important;stroke:var(--line-2)!important}
    svg :is(text.actor,.labelText,.loopText,.messageText),
    svg :is(text.actor,.labelText,.loopText,.messageText) tspan{fill:var(--fg)!important}
    svg :is(.actor-line,.loopLine,.messageLine0,.messageLine1,.transition){stroke:var(--t-meta)!important}
    svg :is(.flowchart-link,.edge-thickness-normal){stroke:var(--t-meta)!important}
    svg marker path{stroke:var(--t-meta)!important;fill:var(--t-meta)!important}
    svg .edgeLabel :is(rect,.labelBkg){fill:var(--bg-2)!important}
    svg .edgeLabel :is(text,tspan){fill:var(--t-meta)!important}
    svg .cluster rect{fill:var(--bg-3)!important;stroke:var(--line-2)!important}
    svg .cluster-label :is(text,tspan){fill:var(--fg)!important}
    svg :is(.entityBox,.classGroup rect){fill:var(--bg)!important;stroke:var(--line-2)!important}
    svg :is(.entityLabel,.classGroup text,.classGroup tspan){fill:var(--fg)!important}
    svg :is(.relationshipLine,.relation){stroke:var(--t-meta)!important}
    svg .relationshipLabelBox{fill:var(--bg-2)!important}
    svg .relationshipLabel{fill:var(--t-meta)!important}
    svg .node :is(.state-start,.state-end){fill:var(--t-meta)!important}
    svg#duomu-diagram[aria-roledescription="gantt"] :is(.titleText,.sectionTitle,.tick text,.taskTextOutsideLeft,.taskTextOutsideRight),
    svg#duomu-diagram[aria-roledescription="pie"] :is(.pieTitleText,.legend text){fill:var(--fg)!important}
    svg#duomu-diagram[aria-roledescription="gantt"] :is(.grid .tick line,.grid .domain){stroke:var(--line-2)!important}
    svg#duomu-diagram[aria-roledescription="gantt"] :is(.section0,.section2){fill:var(--bg)!important}
    svg#duomu-diagram[aria-roledescription="gantt"] :is(.section1,.section3){fill:var(--bg-3)!important}
    svg#duomu-diagram[aria-roledescription="gantt"] .taskText, svg#duomu-diagram[aria-roledescription="pie"] .slice{
      fill:var(--fg)!important;stroke:var(--bg)!important;stroke-width:3px!important;
      paint-order:stroke fill!important;stroke-linejoin:round!important
    }
    [role=button]{cursor:pointer}
    svg [role=button]:is(:focus-visible,[aria-pressed=true]) :is(rect,polygon,path,circle,ellipse){stroke:var(--info)!important}
    #note:not(:empty){margin-top:5px;color:var(--t-meta)}`;

  function cachedScript(path) {
    return fetch(new URL(path, base)).then(async (response) => {
      if (!response.ok) throw new Error(tx("rich.readFail", `读取 ${path} 失败 (${response.status})`, { path, status: response.status }));
      const script = await response.text();
      return "data:text/javascript," + encodeURIComponent(script);
    });
  }

  function offlineDiagramScripts() {
    diagramScripts ||= Promise.all(["vendor/mermaid/mermaid.min.js", "rich-diagram.js"].map(cachedScript))
      .catch((error) => { diagramScripts = null; throw error; });
    return diagramScripts;
  }

  const narrowDiagram = matchMedia("(max-width: 760px), (max-height: 500px) and (pointer: coarse)");
  function syncDiagram(frame) {
    const colors = { ...palette(), "--diagram-scheme": document.documentElement.dataset.theme === "dark" ? "dark" : "light" };
    frame.contentWindow?.postMessage({ type: "duomu-diagram-render", source: frame.diagramSource, palette: colors, narrow: narrowDiagram.matches, selectNodeHint: tx("rich.selectNode", "选择节点查看说明") }, "*");
  }
  function showDiagramError(canvas, source) {
    canvas.replaceChildren();
    const note = document.createElement("p");
    note.className = "rich-visual-note";
    note.textContent = tx("rich.diagramFail", "无法渲染图表");
    const code = document.createElement("pre");
    code.textContent = source;
    canvas.append(note, code);
  }

  async function mountDiagram(canvas, title, source) {
    let scripts;
    try {
      scripts = await offlineDiagramScripts();
    } catch (error) {
      console.warn("Mermaid assets:", error);
      if (canvas.isConnected) showDiagramError(canvas, source);
      return;
    }
    if (!canvas.isConnected) return;
    const frame = document.createElement("iframe");
    frame.className = "rich-diagram";
    frame.title = title;
    frame.setAttribute("sandbox", "allow-scripts");
    frame.diagramSource = source;
    const cachedHeight = diagramHeights.get(diagramKey(source));
    if (cachedHeight) frame.style.height = `${cachedHeight}px`;
    frame.addEventListener("load", () => syncDiagram(frame), { once: true });
    frame.srcdoc = frameHead(bareCSP + "; script-src data:") +
      `<style>${diagramStyle}</style></head><body><div id="diagram"></div><div id="note" role="status"></div>${scripts.map((url) => `<script src="${url}"></script>`).join("")}</body></html>`;
    canvas.append(frame);
  }

  let offscreenDiagram = null;
  let offscreenDiagramSeq = 0;
  let offscreenDiagramQueue = Promise.resolve();
  let offscreenIdleTimer = 0;
  const offscreenCancels = new Set();

  function raceAbort(promise, signal) {
    if (!signal) return promise;
    if (signal.aborted) return Promise.reject(signal.reason || new Error("Aborted"));
    return new Promise((resolve, reject) => {
      const onAbort = () => reject(signal.reason || new Error("Aborted"));
      signal.addEventListener("abort", onAbort, { once: true });
      Promise.resolve(promise).then(
        (value) => { signal.removeEventListener("abort", onAbort); resolve(value); },
        (error) => { signal.removeEventListener("abort", onAbort); reject(error); },
      );
    });
  }

  function disposeDiagramRenderer() {
    if (offscreenIdleTimer) {
      clearTimeout(offscreenIdleTimer);
      offscreenIdleTimer = 0;
    }
    const active = offscreenDiagram;
    offscreenDiagram = null;
    if (active?.frame) active.frame.remove();
    for (const cancel of Array.from(offscreenCancels)) cancel();
    offscreenCancels.clear();
  }

  function scheduleDiagramRendererCleanup() {
    if (offscreenIdleTimer) clearTimeout(offscreenIdleTimer);
    offscreenIdleTimer = setTimeout(() => {
      offscreenIdleTimer = 0;
      disposeDiagramRenderer();
    }, 10000);
  }

  async function ensureOffscreenDiagram(width, signal) {
    signal?.throwIfAborted?.();
    if (offscreenDiagram?.frame?.isConnected) {
      const existing = offscreenDiagram;
      existing.frame.style.width = `${Math.max(320, Math.round(width || 600))}px`;
      await raceAbort(existing.ready, signal);
      signal?.throwIfAborted?.();
      if (offscreenDiagram === existing && existing.frame.isConnected) return existing.frame;
    }
    disposeDiagramRenderer();
    const scripts = await raceAbort(offlineDiagramScripts(), signal);
    signal?.throwIfAborted?.();
    if (!document.body) throw new Error(tx("rich.diagramFail", "无法渲染图表"));
    const frame = document.createElement("iframe");
    frame.setAttribute("sandbox", "allow-scripts");
    frame.setAttribute("aria-hidden", "true");
    frame.style.cssText = `position:fixed;left:-99999px;top:0;width:${Math.max(320, Math.round(width || 600))}px;height:1px;opacity:0;pointer-events:none;border:0;visibility:hidden`;
    const ready = new Promise((resolve, reject) => {
      let settled = false;
      const cleanup = () => {
        frame.removeEventListener("load", onLoad);
        signal?.removeEventListener?.("abort", onAbort);
        offscreenCancels.delete(onDispose);
      };
      const onLoad = () => {
        if (settled) return;
        settled = true;
        cleanup();
        resolve();
      };
      const abortWith = (reason) => {
        if (settled) return;
        settled = true;
        cleanup();
        if (offscreenDiagram?.frame === frame) offscreenDiagram = null;
        frame.remove();
        reject(reason);
      };
      const onAbort = () => abortWith(signal.reason || new Error("Aborted"));
      const onDispose = () => abortWith(new Error("Disposed"));
      frame.addEventListener("load", onLoad, { once: true });
      signal?.addEventListener?.("abort", onAbort, { once: true });
      offscreenCancels.add(onDispose);
    });
    frame.srcdoc = frameHead(bareCSP + "; script-src data:") +
      `<style>${diagramStyle}</style></head><body><div id="diagram"></div><div id="note" role="status"></div>${scripts.map((url) => `<script src="${url}"></script>`).join("")}</body></html>`;
    document.body.append(frame);
    offscreenDiagram = { frame, ready };
    await ready;
    signal?.throwIfAborted?.();
    return frame;
  }

  function renderDiagramSVG(source, { palette: customPalette = null, narrow = false, width = 600, signal = null } = {}) {
    if (signal?.aborted) return Promise.reject(signal.reason || new Error("Aborted"));
    const prev = offscreenDiagramQueue;
    const run = async () => {
      signal?.throwIfAborted?.();
      if (offscreenIdleTimer) {
        clearTimeout(offscreenIdleTimer);
        offscreenIdleTimer = 0;
      }
      const frame = await ensureOffscreenDiagram(width, signal);
      signal?.throwIfAborted?.();
      const content = frame.contentWindow;
      if (!content) {
        disposeDiagramRenderer();
        throw new Error(tx("rich.diagramFail", "无法渲染图表"));
      }
      const id = `offscreen-${++offscreenDiagramSeq}`;
      const colors = {
        ...palette(),
        "--diagram-scheme": document.documentElement.dataset.theme === "dark" ? "dark" : "light",
        ...(customPalette || {}),
      };
      let succeeded = false;
      try {
        const svg = await new Promise((resolve, reject) => {
          let settled = false;
          const finish = (err, value) => {
            if (settled) return;
            settled = true;
            window.removeEventListener("message", receive);
            signal?.removeEventListener?.("abort", onAbort);
            offscreenCancels.delete(onDispose);
            if (err) reject(err);
            else resolve(value);
          };
          const receive = (event) => {
            if (event.source !== content || event.origin !== "null" || event.data?.type !== "duomu-diagram-svg" || event.data?.id !== id) return;
            if (typeof event.data.svg === "string" && event.data.svg) finish(null, event.data.svg);
            else finish(new Error(tx("rich.diagramFail", "无法渲染图表")));
          };
          const onAbort = () => {
            if (offscreenDiagram?.frame === frame) {
              offscreenDiagram = null;
              frame.remove();
            }
            finish(signal.reason || new Error("Aborted"));
          };
          const onDispose = () => finish(new Error("Disposed"));
          window.addEventListener("message", receive);
          signal?.addEventListener?.("abort", onAbort, { once: true });
          offscreenCancels.add(onDispose);
          try {
            content.postMessage({ type: "duomu-diagram-render-export", id, source, palette: colors, narrow: !!narrow }, "*");
          } catch (error) {
            finish(error);
          }
        });
        succeeded = true;
        return svg;
      } finally {
        if (!succeeded || signal?.aborted) {
          if (offscreenDiagram?.frame === frame) disposeDiagramRenderer();
          else frame.remove();
        } else if (offscreenDiagram?.frame?.isConnected) {
          scheduleDiagramRendererCleanup();
        }
      }
    };
    const turn = prev.then(() => (signal?.aborted ? Promise.reject(signal.reason || new Error("Aborted")) : run()));
    offscreenDiagramQueue = turn.catch(() => {});
    return raceAbort(turn, signal);
  }

  // Remember the rendered height per diagram source so a revisited card mounts
  // at its final height immediately instead of 112px -> final in two jumps.
  const diagramHeights = new Map();
  const diagramKey = (source) => source + "|" + (narrowDiagram.matches ? "n" : "w");
  window.addEventListener("message", (event) => {
    if (event.origin !== "null" || !["duomu-diagram-size", "duomu-diagram-error"].includes(event.data?.type)) return;
    const frame = [...document.querySelectorAll("iframe.rich-diagram")].find((element) => element.contentWindow === event.source);
    if (!frame) return;
    if (event.data.type === "duomu-diagram-error") showDiagramError(frame.parentNode, frame.diagramSource);
    else if (Number.isFinite(event.data.height)) {
      const maxHeight = narrowDiagram.matches ? 1200 : 390;
      const height = Math.min(maxHeight, Math.max(24, event.data.height));
      frame.style.height = `${height}px`;
      if (frame.diagramSource) diagramHeights.set(diagramKey(frame.diagramSource), height);
      frame.diagramWidth = Number(event.data.width) || 0;
      frame.diagramHeight = Number(event.data.diagramHeight) || 0;
      const actions = frame.closest(".rich-card")?.querySelectorAll("[data-rich-expand], [data-share-block=\"mermaid\"]");
      actions?.forEach((button) => { button.disabled = false; });
    }
  });

  function svgNeedsLightBackground(svg) {
    const paint = [svg, ...svg.querySelectorAll("[fill], [stroke], [stop-color]")].flatMap((element) =>
      [...svgPaint].map((attribute) => element.getAttribute(attribute)).filter(Boolean),
    );
    if (paint.some((value) => /^(?:var\(|currentcolor$)/i.test(value))) return false;
    const colors = paint.filter((value) => value !== "none" && !fragment.test(value));
    if (!colors.length) return true; // SVG's default fill is black.
    const context = document.createElement("canvas").getContext("2d");
    return colors.some((value) => {
      context.fillStyle = "#ffffff";
      context.fillStyle = value;
      return /^#[\da-f]{6}$/i.test(context.fillStyle) &&
        [1, 3, 5].every((offset) => parseInt(context.fillStyle.slice(offset, offset + 2), 16) < 128);
    });
  }

  function mountSVG(canvas, title, source) {
    const svg = safeSVG(source);
    if (!svg) {
      canvas.nextElementSibling.hidden = false;
      return;
    }
    if (!svg.hasAttribute("aria-label")) svg.setAttribute("aria-label", title);
    canvas.append(svg);
    canvas.closest(".rich-card").querySelector("[data-rich-expand]").disabled = false;
    if (!svg.querySelector("[data-note]")) return;
    const note = document.createElement("p");
    note.className = "rich-visual-note";
    note.setAttribute("role", "status");
    note.textContent = tx("rich.selectGraphic", "选择图形查看说明");
    canvas.append(note);
    function select(event) {
      const point = event.target.closest("[data-note]");
      if (!point) return;
      event.preventDefault();
      svg.querySelector('[aria-pressed="true"]')?.setAttribute("aria-pressed", "false");
      point.setAttribute("aria-pressed", "true");
      note.textContent = point.dataset.note;
    }
    svg.addEventListener("click", select);
    svg.addEventListener("keydown", (event) => {
      if (event.key === "Enter" || event.key === " ") select(event);
    });
  }

  function mount(figure) {
    const { richCard } = figure.dataset;
    const title = figure.querySelector("figcaption > span").textContent.trim();
    const source = figure.querySelector(".rich-source").textContent;
    const canvas = figure.querySelector(".rich-canvas");
    if (source.length > limit) {
      canvas.nextElementSibling.hidden = false;
      return;
    }
    if (richCard === "html") mountHTML(canvas, title, source);
    if (richCard === "svg") mountSVG(canvas, title, source);
    const toggle = figure.querySelector("[data-rich-source]");
    if (toggle && canvas.firstElementChild) toggle.disabled = false;
    if (richCard === "mermaid") void mountDiagram(canvas, title, source);
  }

  const threadMarkup = new WeakMap();
  function replaceThread(thread, html, focused = null) {
    if (!focused && !html.includes('data-rich-card="') && !html.includes('class="rich-details"') && !html.includes('class="md-code-fold"')) {
      thread.innerHTML = html;
      return;
    }

    // Keep unchanged rich messages connected, including sandboxed frames.
    // Moving a row through a detached fragment would reload its iframe.
    const template = document.createElement("template");
    template.innerHTML = html;
    const current = new Map();
    [...thread.children].forEach((row, index) => {
      const saved = threadMarkup.get(row);
      if (saved) current.set(saved.id, { row, index, markup: saved.markup });
    });

    const focusedIndex = focused ? [...thread.children].indexOf(focused.row) : -1;
    let lastKept = -1;
    const kept = new Set();
    const nodes = [...template.content.childNodes].map((row) => {
      if (row.nodeType !== Node.ELEMENT_NODE || !row.matches(".say")) return row;
      const focusMarkup = focusedIndex > lastKept ? row.outerHTML : "";
      if (focusMarkup && focused.patch(focused.row, row)) {
        lastKept = focusedIndex;
        kept.add(focused.row);
        threadMarkup.set(focused.row, { id: focused.row.querySelector(".msg[data-id]").dataset.id, markup: focusMarkup });
        return focused.row;
      }
      const msg = row.querySelector(".msg[data-id]:has([data-rich-card], .rich-details, .md-code-fold)");
      const id = msg?.dataset.id;
      if (!id) return row;
      const markup = row.outerHTML;
      const match = current.get(id);
      if (match && match.markup === markup && match.index > lastKept) {
        lastKept = match.index;
        kept.add(match.row);
        return match.row;
      }
      if (match) {
        const previous = match.row.querySelectorAll(".rich-details");
        msg.querySelectorAll(".rich-details").forEach((detail, i) => {
          if (previous[i]?.firstElementChild.innerHTML === detail.firstElementChild.innerHTML) {
            detail.open = previous[i].open;
          }
        });
      }
      threadMarkup.set(row, { id, markup });
      return row;
    });

    for (const row of [...thread.childNodes]) {
      if (!kept.has(row)) row.remove();
    }
    const batch = document.createDocumentFragment();
    for (const row of nodes) {
      if (kept.has(row)) thread.insertBefore(batch, row);
      else batch.append(row);
    }
    thread.append(batch);
  }
  window.duomuRichText = { replaceThread, safeSVG, palette, renderDiagramSVG, disposeDiagramRenderer };

  const mounted = new WeakSet();
  const pending = new IntersectionObserver((entries, observer) => {
    for (const { target, isIntersecting } of entries) {
      if (!isIntersecting) continue;
      observer.unobserve(target);
      if (mounted.has(target) || !target.isConnected) continue;
      mounted.add(target);
      mount(target);
    }
  }, { rootMargin: "200px" });
  const tableTarget = ".md-table-wide, .md-table-wide > table";
  const tableSizes = new ResizeObserver((entries) => {
    for (const { target } of entries) {
      const region = target.closest(".md-table-wide");
      if (region?.isConnected) region.toggleAttribute("data-scrollable", region.scrollWidth > region.clientWidth + 1);
    }
  });
  function eachMatch(root, selector, callback) {
    if (root.nodeType !== Node.ELEMENT_NODE) return;
    if (root.matches(selector)) callback(root);
    root.querySelectorAll(selector).forEach(callback);
  }
  function watch(root) {
    eachMatch(root, "[data-rich-card]", (figure) => pending.observe(figure));
    eachMatch(root, tableTarget, (el) => tableSizes.observe(el));
  }
  const cards = new MutationObserver((changes) => {
    for (const change of changes) {
      change.addedNodes.forEach(watch);
      for (const removed of change.removedNodes) {
        if (removed.isConnected) continue;
        eachMatch(removed, "[data-rich-card]", (figure) => pending.unobserve(figure));
        eachMatch(removed, tableTarget, (el) => tableSizes.unobserve(el));
      }
    }
  });
  cards.observe(document.body, { childList: true, subtree: true });
  watch(document.body);
  new MutationObserver(() => {
    document.querySelectorAll(".rich-html-card").forEach(syncHTML);
    document.querySelectorAll(".rich-diagram").forEach(syncDiagram);
  }).observe(document.documentElement, { attributes: true, attributeFilter: ["data-theme", "data-skin"] });

  function setCodeOpen(block, open) {
    const button = block.querySelector(".md-code-fold");
    const code = block.querySelector("[data-code-full]");
    if (open) code.removeAttribute("hidden");
    else code.setAttribute("hidden", "until-found");
    block.querySelector("[data-code-preview]").hidden = open;
    button.setAttribute("aria-expanded", String(open));
    button.textContent = open ? tx("rich.collapseCode", "收起代码") : tx("rich.expandCode", "展开代码（{n} 行）", { n: button.dataset.lines });
  }

  document.addEventListener("beforematch", (event) => {
    if (event.target.matches("[data-code-full]")) setCodeOpen(event.target.closest(".md-code"), true);
  });
  document.addEventListener("keydown", (event) => {
    if (!(event.ctrlKey || event.metaKey) || event.altKey || event.shiftKey || event.key.toLowerCase() !== "f") return;
    if ("onbeforematch" in HTMLElement.prototype || document.querySelector("dialog[open]")) return;
    for (const button of document.querySelectorAll('.md-code-fold[aria-expanded="false"]')) {
      if (button.getClientRects().length) setCodeOpen(button.closest(".md-code"), true);
    }
  }, true);

  document.addEventListener("click", (event) => {
    const button = event.target.closest("[data-rich-entity], [data-rich-expand], [data-rich-source], .md-code-fold");
    if (!button || button.disabled) return;
    if (button.matches(".md-code-fold")) {
      setCodeOpen(button.closest(".md-code"), button.getAttribute("aria-expanded") === "false");
      return;
    }
    const figure = button.closest("[data-rich-card]");
    if (figure) {
      const source = figure.querySelector(".rich-source");
      const canvas = figure.querySelector(".rich-canvas");
      if (button.matches("[data-rich-source]")) {
        const showSource = source.hidden;
        source.hidden = !showSource;
        canvas.hidden = showSource;
        window.duomuRichViewer.updateSourceButton(button, showSource);
      } else {
        const title = figure.querySelector("figcaption > span").textContent;
        window.duomuRichViewer.open({ title, source: source.textContent, canvas });
      }
      return;
    }
    const title = button.textContent.trim();
    const dialog = document.createElement("dialog");
    dialog.className = "rich-dialog";
    dialog.setAttribute("aria-label", title);
    dialog.innerHTML = `<header class="rich-dialog-head"><strong>${esc(title)}</strong><button type="button" aria-label="${esc(tx("common.close", "关闭"))}">${icon("x")}</button></header>`;
    dialog.querySelector("button").addEventListener("click", () => dialog.close());
    dialog.addEventListener("close", () => dialog.remove(), { once: true });
    const detail = document.createElement("p");
    detail.textContent = button.dataset.richEntity;
    dialog.append(detail);
    document.body.append(dialog);
    dialog.showModal();
  });
})();
