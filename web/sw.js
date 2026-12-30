/* Duomu's service worker: keeps the app shell so an installed app opens
   without waiting on the network. The hub stamps BUILD and SHELL when it
   serves this file (serviceWorker in server.go), so every release is a new
   script: the browser installs it with a fresh copy of the shell and drops the
   old copy. The shell includes local assets fetched on demand by rich messages.
   The page then offers a reload, as for any open page that sees a
   newer hub. API calls never go through here. */
"use strict";
importScripts("/share-storage.js");
const BUILD = "__BUILD__";
const SHELL = ["__SHELL__"];
const PREFIX = "duomu-shell-";
const LEGACY_PREFIX = "collie-shell-";
const CACHE = PREFIX + BUILD;
// Give the entry page its own build URL so an older HTTP cache cannot
// seed a new worker with HTML referencing a different set of assets.
const SHELL_PAGE = "/?__shell=" + encodeURIComponent(BUILD);
const MANIFEST = "/manifest.webmanifest";
const VERSIONED_ICONS = ["/icon.svg", "/icon-dark.svg", "/icon-512.png"];
const isPreview = (url) => url.pathname.startsWith("/preview/");

self.addEventListener("install", (e) => {
  e.waitUntil(caches.open(CACHE)
    // Revalidate each asset so unchanged bundles can reuse their HTTP cache
    // entries across releases while changed assets still come from the hub.
    .then((c) => c.addAll(SHELL.map((u) => new Request(u === "/" ? SHELL_PAGE : u, { cache: u === "/" ? "reload" : "no-cache" }))))
    .then(() => self.skipWaiting()));
});

self.addEventListener("activate", (e) => {
  e.waitUntil(caches.keys()
    .then((ks) => Promise.all(ks.filter((k) => (k.startsWith(PREFIX) || k.startsWith(LEGACY_PREFIX) || k === "collie-img") && k !== CACHE).map((k) => caches.delete(k))))
    .then(() => self.clients.claim()));
});

self.addEventListener("message", (e) => {
  if (e.data?.type === "get-web-build") e.source?.postMessage({ type: "web-build", build: BUILD });
  else if (e.data?.type === "skip-waiting") {
    const skipping = self.skipWaiting();
    if (e.waitUntil) e.waitUntil(skipping);
  }
});

// The cache key a request is answered from, or null to leave it to the
// network: the page itself (with or without ?pair=…) and the shell's files.
function shellKey(req) {
  if (req.method !== "GET") return null;
  const u = new URL(req.url);
  if (u.origin !== location.origin || isPreview(u)) return null;
  if (req.mode === "navigate") return u.pathname === "/" || u.pathname === "/index.html" ? SHELL_PAGE : null;
  if (u.pathname === MANIFEST) return MANIFEST;
  if (!SHELL.includes(u.pathname) && !u.pathname.startsWith("/vendor/")) return null;
  return VERSIONED_ICONS.includes(u.pathname) && u.searchParams.has("v") ? u.pathname + u.search : u.pathname;
}

self.addEventListener("fetch", (e) => {
  const req = e.request, u = new URL(req.url);
  if (req.method === "POST" && req.mode === "navigate" && req.destination === "document" && u.origin === location.origin && u.pathname === "/share") {
    e.respondWith(receiveShare(req));
    return;
  }
  const key = shellKey(req);
  if (key === MANIFEST) e.respondWith(networkFirst(key, req));
  else if (key) e.respondWith(fromShell(key, req));
});

async function receiveShare(req) {
  const { shareItems, prune, putShare, epoch, LIFETIME } = duomuShareStorage;
  try {
    const site = req.headers.get("Sec-Fetch-Site");
    // Fetch Metadata can be added after the worker has received the request.
    const referrer = req.referrer;
    if ((site && site !== "none" && site !== "same-origin") ||
        (referrer && referrer !== "about:client" && new URL(referrer).origin !== location.origin)) {
      throw new Error("Cross-origin share navigation");
    }
    const session = await epoch();
    const form = await req.formData();
    const items = shareItems(form);
    if (!items.length) throw new Error("Empty share");
    const id = crypto.randomUUID();
    await prune();
    if (!await putShare(id, { expires: Date.now() + LIFETIME, items }, session)) throw new Error("Share session ended");
    return Response.redirect(new URL("/#/share?id=" + id, location.origin), 303);
  } catch (err) {
    console.warn("receiving share:", err);
    return Response.redirect(new URL("/#/share?error=1", location.origin), 303);
  }
}

async function openShellCache() {
  try {
    return await caches.open(CACHE);
  } catch (err) {
    console.warn("opening cache:", err);
    return null;
  }
}

async function networkFirst(key, req) {
  let res;
  try {
    res = await fetch(req);
  } catch (err) {
    const c = await openShellCache();
    const hit = c && await c.match(key);
    if (hit) return hit;
    throw err;
  }
  if (res.ok) {
    try {
      const c = await caches.open(CACHE);
      await c.put(key, res.clone());
    } catch (err) {
      console.warn("updating manifest cache:", err);
    }
    return res;
  }
  const c = await openShellCache();
  return (c && await c.match(key)) || res;
}

async function fromShell(key, req) {
  const c = await caches.open(CACHE);
  const hit = await c.match(key);
  if (hit) return hit;
  // Not kept yet (KaTeX fonts, versioned icons, or the cache was cleared on sign-out).
  if (key === SHELL_PAGE) {
    const res = await fetch(SHELL_PAGE, { cache: "reload" });
    if (res.ok) {
      try {
        await c.put(key, res.clone());
      } catch (err) {
        console.warn("updating shell cache:", err);
      }
      return res;
    }
    if (res.status === 409) return fetch(req);
    return res;
  }
  const pathname = new URL(req.url).pathname;
  try {
    const res = await fetch(req);
    if (res.ok) {
      try {
        await c.put(key, res.clone());
      } catch (err) {
        console.warn("updating shell cache:", err);
      }
      return res;
    }
    if (key !== pathname) {
      const fallback = await c.match(pathname);
      if (fallback) return fallback;
    }
    return res;
  } catch (err) {
    if (key !== pathname) {
      const fallback = await c.match(pathname);
      if (fallback) return fallback;
    }
    throw err;
  }
}

// A push from the hub (push.go): a decision that needs you, shown even when
// every page is closed. A page in front of you already shows it. Buttons
// answer it as on the page's own notifications, when all its choices fit.
self.addEventListener("push", (e) => {
  let n = {};
  try { n = e.data ? e.data.json() : {}; } catch (err) { console.warn("push payload:", err); }
  e.waitUntil(pushed(n));
});

const NOTE_CHOICE = 24; // a choice's length on a button (clipNote in app.js)
const clipNote = (s) => (s.length > NOTE_CHOICE ? s.slice(0, NOTE_CHOICE - 1) + "…" : s);

async function pushed(n) {
  const wins = await self.clients.matchAll({ type: "window", includeUncontrolled: true });
  if (!n.always && wins.some((c) => c.visibilityState === "visible" && c.focused && !isPreview(new URL(c.url)))) return;
  const choices = n.choices || [];
  const max = (self.Notification && Notification.maxActions) || 0;
  const fit = !!n.answer && choices.length > 0 && choices.length <= max;
  await self.registration.showNotification(n.title || "Duomu", {
    body: n.body || "", icon: "/icon-512.png", tag: n.tag || "", renotify: !!n.tag,
    data: { url: location.origin + "/" + (n.hash || ""), answer: fit ? n.answer : null, choices: fit ? choices : [] },
    actions: fit ? choices.map((c, i) => ({ action: String(i), title: clipNote(c) })) : [],
  });
}

// A notification opens what it is about (data.url, a #/d/… decision link):
// in the open page if there is one, else a new window (an installed app
// starts cold). One of its buttons answers the decision from here; when that
// fails (the dialog changed, already answered, signed out), the page opens.
self.addEventListener("notificationclick", (e) => {
  e.notification.close();
  e.waitUntil(notificationClicked(e.notification.data || {}, e.action));
});

async function notificationClicked(d, action) {
  const choice = action && d.answer ? (d.choices || [])[+action] : undefined;
  if (choice !== undefined) {
    try {
      const r = await fetch("/api/super/decide", {
        method: "POST", credentials: "same-origin", headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ ...d.answer, choice }),
      });
      if (r.ok) return;
    } catch (err) { console.warn("answering from a notification:", err); }
  }
  await openPage(d.url || "/");
}

async function openPage(url) {
  const wins = await self.clients.matchAll({ type: "window", includeUncontrolled: true });
  const w = wins.find((c) => {
    const u = new URL(c.url);
    return c.frameType === "top-level" && u.origin === location.origin && !isPreview(u);
  });
  if (w) {
    w.postMessage({ type: "open", url });
    await w.focus();
    return;
  }
  await self.clients.openWindow(url);
}
