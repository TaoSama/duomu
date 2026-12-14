collieApp.register(function* (shared) {
  "use strict";
  yield {
    get openFileDirectory() { return openFileDirectory; },
    get directoryContains() { return directoryContains; },
    get renderDirectoryPath() { return renderDirectoryPath; },
    get clearDirectoryView() { return clearDirectoryView; },
    get directoryHistoryIndex() { return directoryHistoryIndex; },
    get saveDirectoryView() { return saveDirectoryView; },
  };

  const directoryBody = (0, shared.$)("#fv-body"), pathBar = (0, shared.$)("#fv-path");
  const ancestors = (0, shared.$)("#fv-ancestors"), directoryTitle = (0, shared.$)("#fv-name");
  const views = new Map();
  let active, request, pendingImage;
  let imageSeq = 0;
  const statusText = (code) => ({
    missing: [globalThis.CollieI18n?.t("dir.missing") ?? "找不到这个文件夹"],
    denied: [globalThis.CollieI18n?.t("dir.denied") ?? "没有权限打开这个文件夹", globalThis.CollieI18n?.t("dir.deniedDetail") ?? "请确认 Duomu 在这台电脑上有读取权限。"],
    offline: [globalThis.CollieI18n?.t("dir.offline") ?? "这台电脑现在不在线", globalThis.CollieI18n?.t("dir.offlineDetail") ?? "电脑上线后可以重试。"],
    unsupported: [globalThis.CollieI18n?.t("dir.unsupported") ?? "文件夹所在的 Duomu 版本暂不支持目录预览"],
    limit: [globalThis.CollieI18n?.t("dir.limit") ?? "这个文件夹里的项目太多，请打开更具体的路径"],
    unreadable: [globalThis.CollieI18n?.t("dir.unreadable") ?? "打不开这个文件夹"],
    broken: [globalThis.CollieI18n?.t("dir.broken") ?? "链接目标不可用"],
    empty: [globalThis.CollieI18n?.t("dir.empty") ?? "这个文件夹是空的"],
    loading: [globalThis.CollieI18n?.t("reader.loading") ?? "读取中…"],
  }[code]);
  const statuses = { missing: 1, denied: 1, offline: 1, unsupported: 1, limit: 1, unreadable: 1, broken: 1, empty: 1, loading: 1 };
  function element(tag, className, text) {
    const node = document.createElement(tag);
    node.className = className;
    if (text !== undefined) node.textContent = text;
    return node;
  }
  function button(text, className, click) {
    const node = element("button", className, text);
    node.type = "button";
    node.addEventListener("click", click);
    return node;
  }
  const stripSlash = (path) => path.replace(/\/+$/, "") || "/";
  const join = (path, name) => (path === "/" ? "" : path) + "/" + name;
  const nameOf = (path) => path.split("/").at(-1) || "/";
  const parentOf = (path) => path.slice(0, path.lastIndexOf("/")) || "/";
  const directoryContains = (parent, path) => parent === path || path.startsWith(join(parent, ""));

  function clearDirectoryView(reset = false) {
    request?.abort();
    active = null;
    ancestors.hidden = true;
    ancestors.replaceChildren();
    pathBar.classList.remove("fv-directory-path", "fv-deep-path");
    pathBar.removeAttribute("title");
    directoryBody.classList.remove("fv-directory");
    if (reset) views.clear();
  }
  function saveDirectoryView(target) {
    if (!active) return;
    active.scroll = directoryBody.scrollTop;
    if (target) active.selected = target.closest("[data-directory-item]")?.dataset.directoryItem;
  }
  function directoryHistoryIndex(path, machine, start) {
    for (let i = shared.navCur - 1; i >= start; i--) {
      const view = views.get(i);
      if (view?.location === path && view.machine === machine && shared.fileHistory.get(i) === start) return i;
    }
    return -1;
  }
  function renderDirectoryPath(path, machine, root, { directory = true, size, cached } = {}) {
    path = stripSlash(path);
    if (!directoryContains(root, path)) root = directory ? path : parentOf(path);
    const parts = path === root ? [] : path.slice(join(root, "").length).split("/");
    const names = [root];
    for (const part of parts) names.push(join(names.at(-1), part));

    const location = element("span", "fv-location", (0, shared.machineName)(machine));
    const crumbs = element("span", "fv-crumbs");
    const prefix = root === "/" ? "" : root.slice(0, root.lastIndexOf("/") + 1);
    if (prefix) crumbs.append(element("span", "fv-path-prefix", prefix));
    const crumb = (p, className) => {
      const name = nameOf(p);
      const link = button(name, className, () => (0, shared.openDirectoryCrumb)(p, machine));
      link.title = name;
      link.setAttribute("aria-label", globalThis.CollieI18n?.t("dir.crumbBack", { name }) ?? ("返回 " + name));
      return link;
    };
    const deep = names.length > 3;
    ancestors.hidden = true;
    ancestors.replaceChildren();
    const visible = deep ? [root, null, ...names.slice(-2)] : names;
    for (const [i, p] of visible.entries()) {
      if (i && visible[i - 1] !== "/") crumbs.append(element("span", "fv-path-divider", "/"));
      if (p === null) {
        const more = button("…", "fv-crumb fv-crumb-more", () => {
          ancestors.hidden = !ancestors.hidden;
          more.setAttribute("aria-expanded", String(!ancestors.hidden));
        });
        more.setAttribute("aria-label", globalThis.CollieI18n?.t("dir.expandMid") ?? "展开中间目录");
        more.setAttribute("aria-controls", ancestors.id);
        more.setAttribute("aria-expanded", "false");
        ancestors.append(...names.slice(1, -2).map((p) => crumb(p, "fv-ancestor")));
        crumbs.append(more);
      } else if (p === path) {
        const current = element("span", "fv-crumb fv-path-current", nameOf(p));
        current.title = nameOf(p);
        current.setAttribute("aria-current", "location");
        crumbs.append(current);
      } else crumbs.append(crumb(p, "fv-crumb"));
    }
    pathBar.classList.add("fv-directory-path");
    pathBar.classList.toggle("fv-deep-path", deep || (!directory && names.length === 3));
    pathBar.title = location.textContent + " · " + path;
    pathBar.replaceChildren(location, crumbs);
    if (size !== undefined) pathBar.append(element("span", "fv-path-size", "· " + (0, shared.fmtSize)(size)));
    if (cached) pathBar.prepend(element("span", "fv-path-size", globalThis.CollieI18n?.t("reader.cachedTag") ?? "缓存内容 ·"));
  }

  function renderStatus(code, retry) {
    const [heading, detail] = statusText(code);
    const box = element("div", "fv-directory-state");
    box.setAttribute("role", "status");
    box.innerHTML = (0, shared.ico)(code === "offline" ? "wifi-off" : "folder");
    box.append(element("h4", "", heading));
    if (detail) box.append(element("p", "", detail));
    if (retry) box.append(button(globalThis.CollieI18n?.t("auto.retry") ?? "重试", "btn", retry));
    directoryBody.replaceChildren(box);
  }
  function loops(view, target, location = view.location) {
    return target && [...views.values()].some((ancestor) => ancestor !== view && ancestor.machine === view.machine &&
      ancestor.real === target && ancestor.location !== location && directoryContains(ancestor.location, location));
  }
  const isDirectoryImage = (item) => item.kind === "file" && shared.IMG_EXT.test(item.name);

  async function directoryPage(view, cursor, signal, pages) {
    if (!pages) return (0, shared.fetchDirectory)(view.location, view.machine, cursor, signal);
    let pending = pages.get(cursor);
    if (!pending) {
      pending = (0, shared.fetchDirectory)(view.location, view.machine, cursor, signal);
      pages.set(cursor, pending);
    }
    try {
      const page = await pending;
      if (page !== pending && pages.get(cursor) === pending) pages.set(cursor, page);
      return page;
    } catch (err) {
      if (pages.get(cursor) === pending) pages.delete(cursor);
      throw err;
    }
  }

  async function readDirectoryImages(view, signal, items, cursor, pages) {
    const images = items.filter(isDirectoryImage);
    while (cursor !== "") {
      const page = await directoryPage(view, cursor, signal, pages);
      if (signal.aborted) break;
      images.push(...page.items.filter(isDirectoryImage));
      cursor = page.next || "";
    }
    return images;
  }

  function loadDirectoryImages(view, signal) {
    if (view.galleryLoad?.signal === signal) return view.galleryLoad.promise;
    const load = { signal };
    load.promise = (async () => {
      if (!view.next) return view.items.filter(isDirectoryImage);
      try {
        const pages = view.galleryPages ??= new Map();
        return await readDirectoryImages(view, signal, view.items, view.next, pages);
      } catch (err) {
        if (err.code !== "expired" || signal.aborted) throw err;
        const first = await (0, shared.fetchDirectory)(view.location, view.machine, "", signal);
        return readDirectoryImages(view, signal, first.items, first.next || "");
      }
    })();
    view.galleryLoad = load;
    load.promise.then((images) => { load.images = images; }, () => {
      if (view.galleryLoad === load) delete view.galleryLoad;
    });
    return load.promise;
  }

  async function openDirectoryImage(view, name, row) {
    const { signal } = request;
    if (pendingImage?.row === row && pendingImage.signal === signal && (0, shared.isLightboxOpen)(pendingImage.items)) return;
    const seq = ++imageSeq;
    pendingImage = { row, signal };
    const isCurrent = () => seq === imageSeq && active === view && !signal.aborted;
    const slides = (images) => images.map((image) => ({ path: join(view.location, image.name), machine: view.machine, name: image.name }));
    try {
      const galleryLoad = view.galleryLoad;
      const complete = galleryLoad?.signal === signal ? galleryLoad.images : undefined;
      const loaded = complete ?? view.items.filter(isDirectoryImage);
      const index = loaded.findIndex((image) => image.name === name);
      if (index < 0) {
        (0, shared.toast)(globalThis.CollieI18n?.t("dir.imgMissing") ?? "这张图片已不在目录中", "attn", { nearFile: true });
        return;
      }
      const initialItems = slides(loaded);
      (0, shared.openLightbox)(initialItems, index);
      pendingImage.items = initialItems;
      if (complete || (!view.next && !view.galleryLoad)) return;
      const images = await loadDirectoryImages(view, signal);
      if (isCurrent()) (0, shared.updateLightbox)(initialItems, slides(images));
    } catch (err) {
      if (isCurrent() && err.message !== "unauthorized") {
        const message = err.status === 503 ? statusText("offline").join(globalThis.CollieI18n?.isEn?.() ? ". " : "。") : (globalThis.CollieI18n?.t("dir.imgReadFail") ?? "无法读取目录图片，请重试");
        (0, shared.toast)(message, "attn", { nearFile: true });
      }
    } finally {
      if (seq === imageSeq) pendingImage = null;
    }
  }

  function appendRows(list, view, items) {
    for (const item of items) {
      const path = join(view.location, item.name), directory = item.kind === "directory";
      const unavailable = item.kind === "broken" || (item.real && (item.real === view.real || loops(view, item.real)));
      const disabled = unavailable || item.kind === "special";
      const row = button("", "fv-directory-row", () => {
        row.focus({ preventScroll: true });
        if (isDirectoryImage(item)) return openDirectoryImage(view, item.name, row);
        (0, shared.openReaderLink)(path, view.machine, { directory });
      });
      row.dataset.directoryItem = item.name;
      row.disabled = disabled;
      // ⌘/Ctrl-click opens a file in the full-page reader in a new tab.
      if (!directory && !disabled) row.dataset.tabUrl = (0, shared.wideFileHash)(path, view.machine, null, true);
      const label = element("span", "fv-directory-label");
      label.innerHTML = (0, shared.ico)(directory ? "folder" : "file-text");
      label.append(element("span", "", item.name));
      row.title = item.name;
      row.setAttribute("aria-label", directory ? (globalThis.CollieI18n?.t("dir.itemFolder", { name: item.name }) ?? (item.name + "，文件夹")) : (globalThis.CollieI18n?.t("dir.itemFile", { name: item.name }) ?? (item.name + "，文件")));
      const size = element("span", "fv-directory-size", item.size === undefined ? "" : (0, shared.fmtSize)(item.size));
      const tail = element("span", "fv-directory-arrow");
      if (directory && !disabled) tail.innerHTML = (0, shared.ico)("chevron-right");
      if (disabled) {
        const reason = unavailable ? (globalThis.CollieI18n?.t("dir.broken") ?? "链接目标不可用") : (globalThis.CollieI18n?.t("dir.unsupportedPreview") ?? "不支持预览");
        label.append(element("small", "fv-directory-reason", reason));
        row.setAttribute("aria-label", row.getAttribute("aria-label") + (globalThis.CollieI18n?.isEn?.() ? ", " : "，") + reason);
      }
      row.append(label, size, tail);
      const li = element("li", "");
      li.append(row);
      list.append(li);
    }
  }
  function renderPagination(list, view) {
    directoryBody.querySelector(".fv-directory-pagination")?.remove();
    if (!view.paged) return;
    const foot = element("div", "fv-directory-pagination");
    const label = element("span", "", view.next ? (globalThis.CollieI18n?.t("dir.shownSome", { n: view.items.length }) ?? ("已显示 " + view.items.length + " 项")) : (globalThis.CollieI18n?.t("dir.shownAll", { n: view.items.length }) ?? ("已显示全部 " + view.items.length + " 项")));
    label.setAttribute("role", "status");
    foot.append(label);
    if (view.next) {
      let expired = false;
      const more = button(globalThis.CollieI18n?.t("dir.loadMore") ?? "加载更多", "btn", async () => {
        if (expired) { load(view); return; }
        const offset = view.items.length;
        more.disabled = true;
        label.textContent = globalThis.CollieI18n?.t("reader.loading") ?? "读取中…";
        try {
          const cursor = view.next;
          const pages = view.galleryPages ??= new Map();
          const page = await directoryPage(view, cursor, request.signal, pages);
          if (active !== view) return;
          pages.delete(cursor);
          view.items.push(...page.items);
          view.next = page.next;
          appendRows(list, view, page.items);
          renderPagination(list, view);
          const first = list.children[offset]?.querySelector("button");
          if (first) {
            first.scrollIntoView({ block: "center" });
            const target = first.disabled ? list.children[offset] : first;
            if (first.disabled) target.tabIndex = -1;
            target.focus({ preventScroll: true });
          } else directoryTitle.focus({ preventScroll: true });
        } catch (err) {
          if (active !== view) return;
          label.textContent = err.code === "expired" ? (globalThis.CollieI18n?.t("dir.expired") ?? "目录列表已过期") : (globalThis.CollieI18n?.t("dir.loadMoreFail", { n: view.items.length }) ?? ("读取失败，已保留 " + view.items.length + " 项"));
          more.textContent = globalThis.CollieI18n?.t("auto.retry") ?? "重试";
          more.disabled = false;
          expired = err.code === "expired";
          more.focus();
        }
      });
      foot.append(more);
    }
    directoryBody.append(foot);
  }
  function renderList(view) {
    if (!view.items.length) {
      renderStatus("empty");
      return;
    }
    const labels = element("div", "fv-directory-columns");
    labels.setAttribute("aria-hidden", "true");
    labels.append(element("span", "", globalThis.CollieI18n?.t("dir.colName") ?? "名称"), element("span", "fv-directory-size", globalThis.CollieI18n?.t("dir.colSize") ?? "大小"));
    const list = element("ul", "fv-directory-list");
    appendRows(list, view, view.items);
    directoryBody.replaceChildren(labels, list);
    renderPagination(list, view);
    const selected = view.selected && [...list.querySelectorAll("button")].find((button) => button.dataset.directoryItem === view.selected);
    (selected || directoryTitle).focus({ preventScroll: true });
    directoryBody.scrollTop = view.scroll ?? 0;
  }
  async function load(view) {
    request?.abort();
    const req = request = new AbortController();
    delete view.galleryPages;
    delete view.galleryLoad;
    renderStatus("loading");
    try {
      const page = await (0, shared.fetchDirectory)(view.path, view.machine, "", req.signal);
      if (req.signal.aborted) return;
      if (loops(view, page.real, page.path)) {
        renderStatus("broken");
        return;
      }
      Object.assign(view, { location: page.path, real: page.real, items: page.items, next: page.next, paged: Boolean(page.next) });
      (0, shared.setDirectoryLocation)(page.path, view.machine, view.root);
      renderList(view);
    } catch (err) {
      if (req.signal.aborted) return;
      const code = Object.hasOwn(statuses, err.code) ? err.code : err.status === 503 ? "offline" : "unreadable";
      const retry = ["unsupported", "limit"].includes(code) ? null : () => load(view);
      renderStatus(code, retry);
    }
  }
  function openFileDirectory(path, machine, root, fromHistory) {
    const index = shared.navCur;
    for (const key of views.keys()) if (!shared.fileHistory.has(key)) views.delete(key);
    const saved = fromHistory && views.get(index);
    const view = active = saved || { path, machine, root, location: stripSlash(path) };
    views.set(index, view);
    request = new AbortController();
    directoryBody.classList.add("fv-directory");
    (0, shared.setDirectoryLocation)(view.location, machine, root);
    if (view.items) renderList(view);
    else {
      directoryTitle.focus({ preventScroll: true });
      load(view);
    }
  }
});
