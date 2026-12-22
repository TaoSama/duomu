(() => {
  "use strict";

  const tx = (k, zh) => globalThis.DuomuI18n ? globalThis.DuomuI18n.t(k, undefined, zh) : zh;
  const { svg: icon } = window.duomuIcons;
  const { esc } = window.duomuMarkdown;
  const zoomStep = 1.35;
  const narrow = matchMedia("(max-width: 760px), (max-height: 500px) and (pointer: coarse)");

  function updateSourceButton(button, showSource) {
    const label = showSource ? tx("rich.preview", "预览") : tx("rich.source", "源码");
    button.setAttribute("aria-pressed", String(showSource));
    button.setAttribute("aria-label", label);
    button.dataset.tip = label;
    button.removeAttribute?.("title");
    button.innerHTML = icon(showSource ? "image" : "file-code");
  }

  function frameSVG(frame, signal) {
    return new Promise((resolve, reject) => {
      signal.throwIfAborted();
      const content = frame?.contentWindow;
      if (!content) throw new Error(tx("rich.diagramFail", "无法渲染图表"));
      function receive(event) {
        if (event.source !== content || event.origin !== "null" || event.data?.type !== "duomu-diagram-svg") return;
        window.removeEventListener("message", receive);
        if (typeof event.data.svg === "string" && event.data.svg) resolve(event.data.svg);
        else reject(new Error(tx("rich.diagramFail", "无法渲染图表")));
      }
      window.addEventListener("message", receive, { signal });
      signal.addEventListener("abort", () => reject(signal.reason), { once: true });
      content.postMessage({ type: "duomu-diagram-export" }, "*");
    });
  }

  function staticSVG(svg, context = svg, appearance = null) {
    const copy = svg.cloneNode(true);
    const computed = getComputedStyle(context);
    // SVG images have a separate document and cannot inherit from the chat.
    for (const [name, value] of Object.entries({ ...window.duomuRichText.palette(computed), ...appearance?.palette })) {
      copy.style.setProperty(name, value);
    }
    for (const property of ["color", "font-family", "font-size", "font-weight", "font-style", "letter-spacing"]) {
      copy.style.setProperty(property, computed.getPropertyValue(property));
    }
    if (appearance) {
      copy.style.setProperty("color", appearance.color);
      copy.style.setProperty("font-family", appearance.font);
    }
    const dark = appearance?.dark ?? document.documentElement.dataset.theme === "dark";
    if (svg.classList.contains("rich-svg-light") && dark) {
      copy.style.backgroundColor = computed.getPropertyValue("--logo-bg").trim();
    }

    const box = svg.viewBox.baseVal;
    const absoluteLength = (name) => {
      const length = svg[name].baseVal;
      return svg.hasAttribute(name) && [SVGLength.SVG_LENGTHTYPE_NUMBER, SVGLength.SVG_LENGTHTYPE_PX].includes(length.unitType)
        ? length.value : 0;
    };
    let width = absoluteLength("width");
    let height = absoluteLength("height");
    if (box.width > 0 && box.height > 0) {
      width ||= height ? height * box.width / box.height : box.width;
      height ||= width * box.height / box.width;
    } else {
      if (!width || !height) {
        const canvas = svg.parentElement;
        const hidden = canvas?.hidden;
        if (hidden) canvas.hidden = false;
        try {
          const rect = svg.getBoundingClientRect();
          width ||= rect.width || 300;
          height ||= rect.height || 150;
        } finally {
          if (hidden) canvas.hidden = true;
        }
      }
      copy.setAttribute("viewBox", `0 0 ${width} ${height}`);
    }
    copy.setAttribute("width", width);
    copy.setAttribute("height", height);
    return new XMLSerializer().serializeToString(copy);
  }

  function open({ title, source, canvas }) {
    const dialog = document.createElement("dialog");
    dialog.id = "rich-viewer-modal";
    dialog.className = "rich-dialog rich-viewer";
    dialog.setAttribute("aria-label", title);
    const zoomOut = esc(tx("rich.zoomOut", "缩小")), zoomIn = esc(tx("rich.zoomIn", "放大"));
    const dlSvg = esc(tx("rich.downloadSvg", "下载 SVG")), srcLbl = esc(tx("rich.source", "源码")), closeLbl = esc(tx("common.close", "关闭"));
    dialog.innerHTML = `
      <header class="rich-dialog-head"><strong title="${esc(title)}">${esc(title)}</strong>
        <span class="rich-actions">
          <button type="button" data-zoom-out aria-label="${zoomOut}" data-tip="${zoomOut}" disabled>−</button>
          <output aria-label="${esc(tx("rich.zoomScaleAria", "缩放倍率"))}">100%</output>
          <button type="button" data-zoom-in aria-label="${zoomIn}" data-tip="${zoomIn}" disabled>+</button>
          <a data-download aria-label="${dlSvg}" data-tip="${dlSvg}">${icon("arrow-down")}</a>
          <button type="button" data-viewer-source aria-label="${srcLbl}" data-tip="${srcLbl}" aria-pressed="false">${icon("file-code")}</button>
          <button type="button" data-close aria-label="${closeLbl}" data-tip="${closeLbl}" autofocus>${icon("x")}</button>
        </span>
      </header>
      <div class="rich-viewer-stage"><img class="is-svg" draggable="false" alt="${esc(title)}" hidden></div>
      <div class="rich-viewer-source" hidden>
        <p class="rich-visual-note" role="status" hidden>${tx("rich.diagramPreviewFail", "无法预览图表")}</p>
        <pre></pre>
      </div>`;

    const stage = dialog.querySelector(".rich-viewer-stage");
    const img = stage.querySelector("img");
    const sourcePanel = dialog.querySelector(".rich-viewer-source");
    sourcePanel.querySelector("pre").textContent = source;
    const out = dialog.querySelector("[data-zoom-out]");
    const plus = dialog.querySelector("[data-zoom-in]");
    const download = dialog.querySelector("[data-download]");
    const sourceButton = dialog.querySelector("[data-viewer-source]");
    const controller = new AbortController();
    let url, ready = false;
    const inlineSVG = canvas.querySelector(":scope > svg");
    const zoom = window.duomuImageZoom.create({
      root: dialog, stage, image: img, percent: dialog.querySelector("output"),
      scaleLabel: (scale) => `${Math.round(scale * 100)}%`,
      narrow: () => narrow.matches,
    });

    function fit() {
      if (!ready || stage.hidden) return;
      const available = stage.getBoundingClientRect();
      const maxWidth = inlineSVG ? Math.min(available.width - 32, 720) : available.width - 32;
      const scale = Math.min(maxWidth / img.naturalWidth, (available.height - 32) / img.naturalHeight);
      img.style.width = `${Math.max(0, img.naturalWidth * scale)}px`;
      img.style.height = `${Math.max(0, img.naturalHeight * scale)}px`;
      zoom.render(true);
    }
    const resize = new ResizeObserver(fit);
    resize.observe(stage);

    function showSource(show) {
      sourcePanel.hidden = !show;
      stage.hidden = show;
      out.disabled = plus.disabled = show || !ready;
      updateSourceButton(sourceButton, show);
      if (!show) fit();
    }
    sourceButton.addEventListener("click", () => showSource(sourcePanel.hidden));
    out.addEventListener("click", () => zoom.zoomTo(zoom.scale / zoomStep));
    plus.addEventListener("click", () => zoom.zoomTo(zoom.scale * zoomStep));
    dialog.querySelector("[data-close]").addEventListener("click", () => dialog.close());
    stage.addEventListener("wheel", (event) => {
      if (!ready) return;
      event.preventDefault();
      zoom.wheel(event, event.deltaY);
    }, { passive: false });
    dialog.addEventListener("keydown", (event) => {
      if (!stage.hidden && ready) zoom.key(event);
    });
    dialog.addEventListener("close", () => {
      controller.abort();
      resize.disconnect();
      if (url) URL.revokeObjectURL(url);
      dialog.remove();
    }, { once: true });
    document.body.append(dialog);
    dialog.showModal();

    async function load() {
      const signal = AbortSignal.any([controller.signal, AbortSignal.timeout(5000)]);
      try {
        const markup = inlineSVG ? staticSVG(inlineSVG) : await frameSVG(canvas.querySelector("iframe"), signal);
        if (controller.signal.aborted) return;
        url = URL.createObjectURL(new Blob([markup], { type: "image/svg+xml" }));
        img.src = url;
        await img.decode();
        if (controller.signal.aborted) return;
        if (!img.naturalWidth || !img.naturalHeight) throw new Error(tx("rich.noDiagramSize", "图表没有可用尺寸"));
        ready = true;
        img.hidden = false;
        fit();
        download.href = url;
        download.download = `${title}.svg`;
        out.disabled = plus.disabled = stage.hidden;
      } catch (error) {
        if (controller.signal.aborted) return;
        console.warn("SVG viewer:", error);
        showSource(true);
        sourceButton.disabled = true;
        sourcePanel.querySelector("[role=status]").hidden = false;
      }
    }
    void load();
  }

  window.duomuRichViewer = { open, updateSourceButton, frameSVG, staticSVG };
})();
