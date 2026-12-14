/* ⌘-click (Ctrl-click off macOS) or middle-click on anything that would open
 * inside Collie (the file reader, the Feishu reader, the image viewer, the
 * memory view) opens its original link in a new browser tab instead; a plain
 * click is unchanged. One listener runs before every in-app handler. */
collieApp.register(function* (shared) {
  "use strict";
  yield {};

  const fileHash = (path, machine, sameMachine = machine !== undefined, fallback = false) =>
    (0, shared.wideFileHash)(path, machine, null, sameMachine, fallback);
  const memoryHash = (file) => "#/auto/memory?" + new URLSearchParams({ file });
  const webImage = (src) => /^https?:/i.test(src) ? src : "";
  // The original link of an element the app opens in place, or "" when it has
  // none (a diff, an unresolved quote): such clicks are left to the app.
  // Rows that know their link at render time carry it as data-tab-url.
  const resolvers = [
    ["[data-tab-url]", (el) => el.dataset.tabUrl],
    ["[data-lark-read]", (el) => el.dataset.larkUrl],
    ["a[data-cite-path]", (el) => {
      const machine = (0, shared.resolveCiteMachine)(el.dataset.citeMachine);
      return machine ? fileHash(el.dataset.citePath, machine.machine) : "";
    }],
    ["a.fpath[data-chat-file]", (el) => {
      const { fileCwd, fileOrigin = "" } = el.closest(".msg")?.dataset || {};
      if (fileCwd === undefined) return "";
      return fileHash((0, shared.relativeFilePath)(fileCwd === "/" ? "/" : fileCwd + "/", el.dataset.chatFile), fileOrigin);
    }],
    ["a.fpath[data-relative-file]", (el) => {
      const source = el.closest("#rv-body") ? shared.rvCur : shared.fvCur;
      return source ? fileHash((0, shared.relativeFilePath)(source.path, el.dataset.relativeFile), source.machine, true) : "";
    }],
    ["a.fpath", (el) => {
      const { path, machine, fallback } = (0, shared.fileLinkTarget)(el);
      return path ? fileHash(path, machine ?? (el.closest("#fv-body") ? shared.fvCur?.machine : undefined), machine !== undefined, fallback) : "";
    }],
    [".thumb[data-img]", (el) => fileHash(el.dataset.img, el.dataset.imgMachine)],
    [".md-img-btn[data-img-url]", (el) => el.dataset.imgUrl],
    [".rv-img img[data-wide-img]", (el) => fileHash(el.dataset.wideImg, shared.rvCur?.machine)],
    [".mem-cite[data-mem-cite-file]", (el) => memoryHash(el.dataset.memCiteFile)],
    ["[data-task-memory]:not([data-task-memory=''])", (el) => memoryHash(el.dataset.taskMemory)],
    [".msg img, .mem-body img, .fv-md img, .rv-md img", (el) => el.closest(".avatar") ? "" : webImage(el.currentSrc || el.getAttribute("src") || "")],
  ];
  function originalLink(target) {
    for (const [selector, resolve] of resolvers) {
      const el = target.closest(selector);
      if (el) return resolve(el) || "";
    }
    return "";
  }
  const newTabClick = (e) => e.button === 1 || (e.button === 0 && (e.metaKey || e.ctrlKey));
  function handle(e) {
    if (!newTabClick(e) || !(e.target instanceof Element) || e.target.closest("[contenteditable], input, textarea")) return;
    // A real link opens in a new tab by itself; only keep the app from also
    // opening it in place.
    const anchor = e.target.closest("a[href]");
    const href = anchor?.getAttribute("href") || "";
    if (href && href !== "#") {
      if (e.type === "click") e.stopImmediatePropagation();
      return;
    }
    const url = originalLink(e.target);
    if (!url) return;
    e.preventDefault();
    e.stopImmediatePropagation();
    if (e.type === "mousedown") return; // no autoscroll; the auxclick opens it
    window.open(new URL(url, location.href).href, "_blank", "noopener");
  }
  // Capture on window runs before the app's capture listeners on document.
  window.addEventListener("click", handle, true);
  window.addEventListener("auxclick", handle, true);
  window.addEventListener("mousedown", (e) => { if (e.button === 1) handle(e); }, true);
});
