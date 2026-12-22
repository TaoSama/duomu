// Runs in an opaque iframe scoped to a single offline diagram.
(() => {
  "use strict";
  const host = document.querySelector("#diagram");
  const note = document.querySelector("#note");
  const notes = new Map();
  const diagramKind = /^(flowchart|graph|sequenceDiagram|stateDiagram(?:-v2)?|erDiagram|classDiagram(?:-v2)?|gantt|pie)(?=\s|$)/;
  const horizontalFlow = /^((?:flowchart|graph)[ \t]+)(?:LR|RL)(?=[;\s]|$)/;
  const readableFont = 13;
  const narrowGanttWidth = 720;
  let requested = false;
  let renderPromise = null;

  function textScale(svg) {
    const sizes = [...svg.querySelectorAll("text")].map((label) => parseFloat(getComputedStyle(label).fontSize));
    return readableFont / Math.min(...sizes.filter((size) => size > 0));
  }

  async function draw(source, narrow) {
    const render = async (text) => {
      const { svg } = await mermaid.render("duomu-diagram", text, host);
      host.innerHTML = svg;
      return host.querySelector("svg");
    };
    let svg = await render(source);
    if (!narrow) return;
    const viewBox = () => svg.viewBox.baseVal;
    if (horizontalFlow.test(source) && viewBox().width * textScale(svg) > host.clientWidth && viewBox().width > viewBox().height) {
      svg = await render(source.replace(horizontalFlow, "$1TD"));
    }
    host.classList.add("diagram-scroll");
    svg.style.minWidth = `${Math.ceil(viewBox().width * textScale(svg))}px`;
  }

  const exportStyles = ["color", "fill", "fill-opacity", "fill-rule", "stroke", "stroke-opacity", "stroke-width",
    "stroke-dasharray", "stroke-dashoffset", "stroke-linecap", "stroke-linejoin", "stroke-miterlimit",
    "opacity", "font-family", "font-size", "font-weight", "font-style", "letter-spacing", "text-anchor",
    "dominant-baseline", "alignment-baseline", "stop-color", "stop-opacity", "paint-order", "filter",
    "flood-color", "flood-opacity", "marker-start", "marker-mid", "marker-end", "clip-path"];
  const localReference = /^(?:#[\w:.-]+|url\(["']?#[\w:.-]+["']?\))$/i;
  const srcdocReference = /^url\(["']?about:srcdoc(#[\w:.-]+)["']?\)$/i;
  const excluded = "script, style, foreignObject, image, animate, animateMotion, animateTransform, set";
  function normalizeLocalRef(value) {
    if (!value) return "";
    const srcdoc = srcdocReference.exec(value);
    if (srcdoc) return `url("${srcdoc[1]}")`;
    return value;
  }
  function exportDiagram() {
    const svg = host.querySelector("svg");
    if (!svg) return "";
    const clone = svg.cloneNode(true);
    const originals = [svg, ...svg.querySelectorAll("*")];
    const copies = [clone, ...clone.querySelectorAll("*")];
    originals.forEach((node, index) => {
      const copy = copies[index];
      if (node.closest(excluded)) {
        copy.remove();
        return;
      }
      for (const attr of [...copy.attributes]) {
        const normalized = normalizeLocalRef(attr.value);
        if (normalized !== attr.value) copy.setAttribute(attr.name, normalized);
        if (/^on/i.test(attr.name) || attr.name === "style" || attr.name === "xml:base" ||
          ((attr.localName === "href" || /url\s*\(/i.test(normalized)) && !localReference.test(normalized))) {
          copy.removeAttributeNode(attr);
        }
      }
      const computed = getComputedStyle(node);
      const properties = node.matches("text,tspan,textPath") ? exportStyles : exportStyles.filter((key) => !/^(?:font|text|letter|dominant|alignment)/.test(key));
      for (const property of properties) {
        const value = normalizeLocalRef(computed.getPropertyValue(property));
        if (value && (!/url\s*\(/i.test(value) || localReference.test(value))) copy.style.setProperty(property, value);
      }
    });
    if (svg.matches('[aria-roledescription="gantt"], [aria-roledescription="pie"]')) {
      clone.style.backgroundColor = getComputedStyle(document.documentElement).backgroundColor;
    }
    let { width, height } = svg.viewBox.baseVal;
    if (width <= 0 || height <= 0) {
      ({ width, height } = svg.getBoundingClientRect());
      if (width > 0 && height > 0) clone.setAttribute("viewBox", `0 0 ${width} ${height}`);
    }
    clone.setAttribute("width", width);
    clone.setAttribute("height", height);
    return new XMLSerializer().serializeToString(clone);
  }

  function resize() {
    const box = host.querySelector("svg")?.viewBox?.baseVal;
    parent.postMessage({
      type: "duomu-diagram-size",
      height: Math.ceil(document.body.getBoundingClientRect().height),
      width: Math.ceil(box?.width || 0),
      diagramHeight: Math.ceil(box?.height || 0),
    }, "*");
  }

  function raiseNote(event, node, detail) {
    event.preventDefault();
    host.querySelector('[aria-pressed="true"]')?.setAttribute("aria-pressed", "false");
    node.setAttribute("aria-pressed", "true");
    note.textContent = detail;
  }

  window.addEventListener("message", async (event) => {
    if (event.source !== parent) return;
    if (event.data?.type === "duomu-diagram-export") {
      if (renderPromise) {
        try { await renderPromise; } catch {}
      }
      let svg = "";
      try {
        svg = exportDiagram();
      } catch (error) {
        console.warn("Mermaid export:", error);
      }
      parent.postMessage({ type: "duomu-diagram-svg", svg }, "*");
      return;
    }
    if (event.data?.type === "duomu-diagram-render-export") {
      const id = event.data.id;
      let svg = "";
      try {
        if (event.data.palette) {
          for (const [name, value] of Object.entries(event.data.palette)) {
            document.documentElement.style.setProperty(name, value);
          }
        }
        const source = String(event.data.source || "").trim()
          .replace(/^\s*%%\s+@note\s+([-\p{L}\p{M}\p{N}_]+)[ \t]+([^\n]+)$/gmu, "")
          .trim();
        const kind = diagramKind.exec(source)?.[1];
        if (!kind || /%%\s*\{/.test(source)) throw new Error("Unsupported diagram or configuration directive");
        host.classList?.remove?.("diagram-scroll");
        host.innerHTML = "";
        document.getElementById?.("dduomu-diagram")?.remove?.();
        mermaid.initialize({
          startOnLoad: false, securityLevel: "strict", htmlLabels: false,
          maxTextSize: 12000, maxEdges: 200, theme: "neutral",
          flowchart: { htmlLabels: false, useMaxWidth: true },
          ...(kind === "gantt" && event.data.narrow ? { gantt: { useWidth: narrowGanttWidth } } : {}),
        });
        await draw(source, !!event.data.narrow);
        for (const link of host.querySelectorAll("a")) link.replaceWith(...link.childNodes);
        svg = exportDiagram();
      } catch (error) {
        console.warn("Mermaid render-export:", error);
      }
      parent.postMessage({ type: "duomu-diagram-svg", id, svg }, "*");
      return;
    }
    if (event.data?.type !== "duomu-diagram-render") return;
    for (const [name, value] of Object.entries(event.data.palette)) document.documentElement.style.setProperty(name, value);
    if (requested) return;
    requested = true;
    const source = event.data.source.trim().replace(/^\s*%%\s+@note\s+([-\p{L}\p{M}\p{N}_]+)[ \t]+([^\n]+)$/gmu, (_, id, description) => {
      notes.set(id, description.trim());
      return "";
    }).trim();
    renderPromise = (async () => {
      try {
        const kind = diagramKind.exec(source)?.[1];
        if (!kind || /%%\s*\{/.test(source)) throw new Error("Unsupported diagram or configuration directive");
        mermaid.initialize({
          startOnLoad: false, securityLevel: "strict", htmlLabels: false,
          maxTextSize: 12000, maxEdges: 200, theme: "neutral",
          flowchart: { htmlLabels: false, useMaxWidth: true },
          ...(kind === "gantt" && event.data.narrow ? { gantt: { useWidth: narrowGanttWidth } } : {}),
        });
        await draw(source, event.data.narrow);
        for (const link of host.querySelectorAll("a")) {
          link.replaceWith(...link.childNodes);
        }
        for (const node of host.querySelectorAll("g.node, g:has(> rect.actor[name])")) {
          const id = node.getAttribute("data-id") || node.id.match(/^duomu-diagram-(?:flowchart|state)-(.*)-\d+$/)?.[1] ||
            node.querySelector(":scope > rect.actor[name]")?.getAttribute("name");
          const detail = notes.get(id);
          if (!detail) continue;
          node.setAttribute("tabindex", "0");
          node.setAttribute("role", "button");
          node.setAttribute("aria-label", node.textContent.trim());
          node.setAttribute("aria-pressed", "false");
          node.addEventListener("click", (event) => raiseNote(event, node, detail));
          node.addEventListener("keydown", (event) => {
            if (event.key === "Enter" || event.key === " ") raiseNote(event, node, detail);
          });
        }
        note.textContent = host.querySelector('[role="button"]') ? (event.data.selectNodeHint || "选择节点查看说明") : "";
        new ResizeObserver(resize).observe(document.body);
        resize();
      } catch (error) {
        console.warn("Mermaid:", error);
        parent.postMessage({ type: "duomu-diagram-error" }, "*");
      }
    })().finally(() => { renderPromise = null; });
    await renderPromise;
  });
})();
