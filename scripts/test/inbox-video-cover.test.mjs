import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const windowListeners = new Map();
const context = vm.createContext({
  window: {
    duomuIcons: { svg: () => "<svg></svg>" },
    addEventListener(type, fn) { windowListeners.set(type, fn); },
  },
  document: { addEventListener() {} },
  URL,
});
for (const file of ["lark-doc-icons.js", "markdown.js", "rich-content.js", "inbox-emoji.js", "inbox-message.js"]) {
  vm.runInContext(readFileSync(new URL(`../../web/${file}`, import.meta.url), "utf8"), context);
}
const { render, forwardView, isPosterFailed, markPosterFailed, clearTransientPosterFailures } = context.window.duomuInboxMessage;

test("video cards render covers, gray fallback without height jump, and forwarded video posters", () => {
  const noPosterHTML = render({
    kind: "media",
    nodes: [{
      kind: "video", text: "无封面.mp4", tone: "1048576", value: "9000", meta: "video/mp4",
      url: "/api/inbox/media?id=1&kind=video",
    }],
  });
  assert.match(noPosterHTML, /class="im-video-btn no-poster"/);
  assert.doesNotMatch(noPosterHTML, /class="im-video-poster"/);
  assert.match(noPosterHTML, /class="im-video-play"/);
  assert.match(noPosterHTML, /class="im-video-dur">0:09<\/span>/);
  assert.match(noPosterHTML, /class="im-file-dl" href="\/api\/inbox\/media\?id=1&amp;kind=video&amp;download=1"/);

  const forwardVideo = forwardView({
    kind: "forward", title: "转发视频",
    forward: {
      type: "messages", count: 1,
      entries: [{
        sender_name: "林然", text: "[视频]",
        view: {
          kind: "media",
          nodes: [{
            kind: "video", text: "fwd.mp4", tone: "2097152", value: "15000", meta: "video/mp4",
            url: "/api/inbox/media?id=1&kind=video",
            children: [{ kind: "image", text: "fwd.mp4", tone: "poster", url: "/api/inbox/media?id=1&kind=image" }],
          }],
        },
      }],
    },
  }, true);
  assert.match(forwardVideo, /class="im-video-poster" src="\/api\/inbox\/media\?id=1&amp;kind=image"/);

  const css = readFileSync(new URL("../../web/inbox-message.css", import.meta.url), "utf8");
  assert.match(css, /\.im-video-stage\s*\{[^}]*\baspect-ratio:\s*16\s*\/\s*9\s*;[^}]*\bbackground:\s*var\(--bg-3\)\s*;/s);
  assert.doesNotMatch(css, /\.im-video-btn\.no-poster\s+\.im-video-stage\s*\{[^}]*\baspect-ratio:/s);
  assert.match(css, /\.im-video-poster\s*\{[^}]*\bobject-fit:\s*cover\s*;/s);
  assert.match(css, /\.im-video-poster\[hidden\]\s*\{\s*display:\s*none\s*;\s*\}/);
});

test("failed video posters distinguish 403 long cooldown from transient failures that recover after cooldown or online", () => {
  const forbiddenPoster = "/api/inbox/media?id=9&message=10&key=0123456789abcdef0123&kind=image&sig=bad403";
  const transientPoster = "/api/inbox/media?id=9&message=11&key=img_v3_flaky&kind=image&sig=tmp502";
  const offlinePoster = "/api/inbox/media?id=9&message=12&key=img_v3_offline&kind=image&sig=net0";
  const goodPoster = "/api/inbox/media?id=9&message=13&key=img_v3_good&kind=image&sig=ok";
  const makeView = (poster) => ({
    kind: "media",
    nodes: [{
      kind: "video", text: "clip.mp4", tone: "4096", value: "5000", meta: "video/mp4",
      url: "/api/inbox/media?id=9&message=10&key=file_v3_clip&kind=video&sig=v",
      children: [{ kind: "image", text: "clip.mp4", tone: "poster", url: poster }],
    }],
  });

  // Before failure, poster renders normally.
  assert.equal(isPosterFailed(forbiddenPoster), false);
  const before = render(makeView(forbiddenPoster));
  assert.match(before, /class="im-video-poster" src="\/api\/inbox\/media\?id=9&amp;message=10&amp;key=0123456789abcdef0123&amp;kind=image&amp;sig=bad403"/);
  assert.match(before, /data-preview-poster="/);

  // 1) Confirmed 403 stays suppressed across 60s and online events, without broken img or data-preview-poster.
  const t0 = Date.now();
  markPosterFailed(forbiddenPoster, { status: 403, now: t0 });
  assert.equal(isPosterFailed(forbiddenPoster, t0 + 1000), true);
  assert.equal(isPosterFailed(forbiddenPoster, t0 + 61_000), true);
  const after403 = render(makeView(forbiddenPoster));
  assert.match(after403, /class="im-video-btn no-poster"/);
  assert.match(after403, /class="im-video-stage no-poster"/);
  assert.doesNotMatch(after403, /<img\b/);
  assert.doesNotMatch(after403, /data-preview-poster=/);

  // 2) Transient 502 / offline failures suppress immediate retries, then recover after 60s cooldown.
  markPosterFailed(transientPoster, { status: 502, now: t0 });
  markPosterFailed(offlinePoster, { status: 0, now: t0 });
  assert.equal(isPosterFailed(transientPoster, t0 + 30_000), true);
  assert.equal(isPosterFailed(offlinePoster, t0 + 30_000), true);
  assert.doesNotMatch(render(makeView(transientPoster)), /<img\b/);
  assert.equal(isPosterFailed(transientPoster, t0 + 60_000), false);
  assert.match(render(makeView(transientPoster)), /class="im-video-poster"/);

  // 3) Network recovery (online event) clears transient failures immediately while keeping confirmed 403 suppressed.
  markPosterFailed(transientPoster, { status: 503, now: t0 });
  markPosterFailed(offlinePoster, { status: 0, now: t0 });
  const onOnline = windowListeners.get("online");
  assert.equal(typeof onOnline, "function");
  onOnline();
  assert.equal(isPosterFailed(transientPoster, t0 + 1000), false);
  assert.equal(isPosterFailed(offlinePoster, t0 + 1000), false);
  assert.equal(isPosterFailed(forbiddenPoster, t0 + 1000), true);
  assert.match(render(makeView(transientPoster)), /class="im-video-poster"/);
  assert.doesNotMatch(render(makeView(forbiddenPoster)), /<img\b/);

  // 4) Bounded cap evicts oldest entries without unbounded growth.
  clearTransientPosterFailures();
  for (let i = 0; i < 270; i++) {
    markPosterFailed(`/api/inbox/media?id=cap&i=${i}`, { status: 502, now: t0 + i });
  }
  assert.equal(isPosterFailed("/api/inbox/media?id=cap&i=0", t0 + 270), false);
  assert.equal(isPosterFailed("/api/inbox/media?id=cap&i=269", t0 + 270), true);
  clearTransientPosterFailures();

  // Healthy posters remain unaffected; non-media URLs are ignored.
  markPosterFailed("https://evil.example/poster.png", { status: 403 });
  assert.equal(isPosterFailed("https://evil.example/poster.png"), false);
  assert.match(render(makeView(goodPoster)), /class="im-video-poster" src="\/api\/inbox\/media\?id=9&amp;message=13&amp;key=img_v3_good&amp;kind=image&amp;sig=ok"/);

  // Verify status detection, error handler, and video player wiring in preview modules.
  const controlsSrc = readFileSync(new URL("../../web/app-file-preview-controls.js", import.meta.url), "utf8");
  assert.match(controlsSrc, /function posterFailureStatus\(img, posterURL\)/);
  assert.match(controlsSrc, /performance\?\.getEntriesByName/);
  assert.match(controlsSrc, /markPosterFailed\?\.\(posterURL,\s*\{\s*status\s*\}\)/);
  assert.match(controlsSrc, /img\.hidden\s*=\s*true;/);
  assert.match(controlsSrc, /img\.removeAttribute\("src"\);/);
  assert.match(controlsSrc, /img\.closest\("\.im-video-stage"\)\?\.classList\.add\("no-poster"\);/);
  assert.match(controlsSrc, /delete btn\.dataset\.previewPoster;/);

  const renderSrc = readFileSync(new URL("../../web/app-file-preview-rendering.js", import.meta.url), "utf8");
  assert.match(renderSrc, /!window\.duomuInboxMessage\?\.isPosterFailed\?\.\(poster\)\)\s*video\.poster\s*=\s*poster;/);
});
