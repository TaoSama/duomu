/* ⌘-click on macOS (Ctrl-click elsewhere) or middle-click on anything that would open
 * inside Collie (the file reader, the Feishu reader, the image viewer, the
 * memory view) opens its original link in a new browser tab instead; a plain
 * click is unchanged. One listener runs before every in-app handler. */
collieApp.register(function* (shared) {
  "use strict";
  yield { memoryHash };

  const fileHash = (path, machine, sameMachine = machine !== undefined, fallback = false) =>
    (0, shared.wideFileHash)(path, machine, null, sameMachine, fallback);
  function memoryHash(file) { return "#/auto/memory?" + new URLSearchParams({ file }); }
  const webImage = (src) => /^https?:/i.test(src) ? src : "";
  // The full-page reader shows files only; a folder stays in the in-place one.
  const isFolder = (path) => String(path || "").endsWith("/");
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
      if (fileCwd === undefined || isFolder(el.dataset.chatFile)) return "";
      return fileHash((0, shared.relativeFilePath)(fileCwd === "/" ? "/" : fileCwd + "/", el.dataset.chatFile), fileOrigin);
    }],
    ["a.fpath[data-relative-file]", (el) => {
      const source = el.closest("#rv-body") ? shared.rvCur : shared.fvCur;
      if (!source || isFolder(el.dataset.relativeFile)) return "";
      return fileHash((0, shared.relativeFilePath)(source.path, el.dataset.relativeFile), source.machine, true);
    }],
    // The same computer the in-place reader would read from: the open file's
    // inside the readers, else the conversation's.
    ["a.fpath", (el) => {
      const { path, machine, fallback } = (0, shared.fileLinkTarget)(el);
      if (!path || isFolder(path)) return "";
      if (el.closest("#fv-body")) {
        const target = machine ?? shared.fvCur?.machine;
        return fileHash(path, target, target !== undefined, fallback);
      }
      const context = el.closest("#rv-body") ? shared.rvCur?.machine : (0, shared.fileContextMachine)();
      return fileHash(path, machine ?? context, machine !== undefined, fallback);
    }],
    [".thumb[data-img]", (el) => {
      const { img, imgMachine } = el.dataset;
      if (img.startsWith(shared.LOCAL_PATH)) return ""; // still being sent, on no computer yet
      return fileHash(img, imgMachine ?? (0, shared.fileContextMachine)(), imgMachine !== undefined);
    }],
    [".md-img-btn[data-img-url]", (el) => el.dataset.imgUrl],
    [".rv-img img[data-wide-img]", (el) => fileHash(el.dataset.wideImg, shared.rvCur?.machine)],
    [".mem-cite[data-mem-cite-file]", (el) => memoryHash(el.dataset.memCiteFile)],
    [".mem-search-hit[data-path]", (el) => memoryHash(el.dataset.path)],
    ["[data-task-memory]", (el) => el.dataset.taskMemory ? memoryHash(el.dataset.taskMemory) : "#/auto/memory"],
    [".msg img, .mem-body img, .fv-md img, .rv-md img", (el) => el.closest(".avatar") ? "" : webImage(el.currentSrc || el.getAttribute("src") || "")],
  ];
  function originalLink(target) {
    for (const [selector, resolve] of resolvers) {
      const el = target.closest(selector);
      if (el) return resolve(el) || "";
    }
    return "";
  }
  // The browser's own new-tab gesture: ⌘ on macOS (Ctrl-click there is the
  // context menu), Ctrl elsewhere; Alt-click downloads, so it is left alone.
  const isMac = /Mac|iPhone|iPad/.test(navigator.platform || "");
  const newTabClick = (e) => e.button === 1 || (e.button === 0 && !e.altKey &&
    (isMac ? e.metaKey && !e.ctrlKey : e.ctrlKey && !e.metaKey));
  // A web or in-app address; anything else (javascript:, a malformed URL) is not opened.
  function tabURL(url) {
    if (!url) return "";
    try {
      const u = new URL(url, location.href);
      return u.protocol === "http:" || u.protocol === "https:" ? u.href : "";
    } catch {
      return "";
    }
  }
  function handle(e) {
    if (!newTabClick(e) || !(e.target instanceof Element) || e.target.closest("[contenteditable], input, textarea")) return;
    // Releasing a modifier-drag that selected text on the target is not a click
    // on it; a selection left elsewhere on the page does not count.
    const selection = e.type === "click" ? globalThis.getSelection?.() : null;
    if (selection && !selection.isCollapsed && selection.containsNode(e.target, true)) return;
    // A real link opens in a new tab by itself; only keep the app from also
    // opening it in place.
    const anchor = e.target.closest("a[href]");
    const href = anchor?.getAttribute("href") || "";
    if (href && href !== "#") {
      if (e.type === "click") e.stopImmediatePropagation();
      return;
    }
    const url = tabURL(originalLink(e.target));
    if (!url) return;
    e.preventDefault();
    e.stopImmediatePropagation();
    if (e.type === "mousedown") return; // no autoscroll; the auxclick opens it
    window.open(url, "_blank", "noopener");
  }
  // Capture on window runs before the app's capture listeners on document.
  window.addEventListener("click", handle, true);
  window.addEventListener("auxclick", handle, true);
  window.addEventListener("mousedown", (e) => { if (e.button === 1) handle(e); }, true);
});
