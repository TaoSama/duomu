#!/bin/sh
# Builds the browser-only demo into docs/demo/: the real web app plus
# scripts/demo/demo.js, which answers its API with made-up data.
#
#   sh scripts/demo.sh
set -eu
cd "$(dirname "$0")/.."
out=docs/demo
if [ -n "${DUOMU_DEMO_OUTPUT:-}" ]; then
  out=$DUOMU_DEMO_OUTPUT
  # A custom output is a new directory. Keep the normal in-place rebuild
  # limited to the repository's own demo directory.
  mkdir -- "$out"
else
  rm -rf "$out"
  mkdir -p "$out"
fi
cp -R web/vendor web/fonts web/main-route.js web/imgedit.js web/icons.js web/view-state.js web/list-fold.js web/list-fold.css web/threads.js web/time.js web/tasks.js web/bookmarks.js web/router-recovery.js web/top-alert-model.js web/conn-state-model.js web/dock-badge.js web/report-source.js web/topics.js web/prompt-library.js web/prompt-buttons-presets.js web/prompt-buttons.js web/search-task-query.js web/transcript-search-model.js web/kb-map-layout.js web/task-delivery.js web/machines.js web/ext-conv.js web/ext-inbox.js web/ext-small-model.js web/ext-small-model-failover.js web/ext-prompt-buttons.js web/ext-prompt-buttons.css web/ext-msg-triggers-chats.js web/ext-msg-triggers-view.js web/ext-msg-triggers.js web/feishu-emoji.js web/lark-bot-settings.js web/header_status.js web/mobile-platform.js web/mobile-tabbar-platform.css web/workbench-reading.js web/workbench-cards.js web/workbench-collage.js web/workbench-collage.css web/workbench-edit.js web/workbench.js web/workbench-views.js web/workbench-shell.js web/workbench-today-data.js web/workbench-today-status.js web/workbench-today-brief.js web/workbench-today-capture.js web/workbench-today.js web/workbench-triage.js web/workbench-add.js web/workbench-text.js web/workbench-readouts.js web/workbench-snooze.js web/workbench-tools.js web/wheel.js web/screencache.js web/markdown.js web/clipboard-rich.js web/rich-content.js web/rich-text.js web/rich-viewer.js web/rich-text.css web/rich-diagram.js web/chat-unread.js web/highlight.js web/skins.css web/icon.svg web/icon-dark.svg web/icon-512.png web/nav-reply.svg web/nav-market.svg "$out/"
cp web/i18n.js web/i18n-*.js "$out/"
cp web/app.css web/app-*.css "$out/"
cp web/share.css web/share-storage.js web/share.js web/share-card.css web/share-card.js "$out/"
cp web/feedback-diagnostics.js web/diagnostics.js web/diagnostics.css web/stats.js web/stats.css web/machine-disk.js web/machine-disk.css web/machine-monitor-charts.js web/machine-monitor-blackbox.js web/machine-monitor.js web/machine-monitor.css web/delivery-receipts.js web/delivery-receipts.css web/html-selection.js web/image-zoom.js web/file-quotes.js web/file-quotes.css web/paste-cards.js web/html-viewer.html web/media.css web/inbox-message.css web/inbox-emoji.js web/inbox-mention.js web/inbox-message.js web/inbox-lark-render.js web/inbox-lark.js web/inbox-list.js web/inbox-filters.js web/inbox-history.js web/inbox-read-progress.js web/inbox-github-read.js web/inbox-github.js web/inbox-github.css web/workbench.css web/workbench-view.css web/workbench-today.css web/workbench-today-brief.css web/workbench-today-capture.css web/workbench-today-status.css web/workbench-triage.css web/workbench-tools.css web/icons.css "$out/"
cp web/inbox-profile.js web/inbox-profile.css web/inbox-docs.js web/lark-doc-icons.js "$out/"
cp web/inbox-group-receipts.js web/inbox-group-receipts.css web/workbench-messages.js web/workbench-messages.css "$out/"
cp web/worker-turn-files.js web/worker-instructions.js web/heartbeat-card.js web/pane-startup.js web/xfer-sha256.js web/xfer-upload.js web/xfer-download.js web/worker-turn-files.css web/archive-delete.js web/archive-delete.css "$out/"
cp scripts/demo/demo.js scripts/demo/inbox-docs-demo.js scripts/demo/leader-settings-demo.js scripts/demo/timers-demo.js scripts/demo/machine-monitor-demo.js scripts/demo/kb-demo.js scripts/demo/demo-qr.png scripts/demo/bench-pagination.html "$out/"
# Extension icons with their licenses, which the hub hands out from the manifests (extensions/*/icon.*).
mkdir "$out/ext-icons" && for f in extensions/*/icon.png extensions/*/icon.svg; do
  id=$(basename "$(dirname "$f")"); cp "$f" "$out/ext-icons/$id.${f##*.}"; cp "extensions/$id/icon.LICENSE" "$out/ext-icons/$id.LICENSE"
done
cp scripts/demo/github.svg scripts/demo/github.LICENSE "$out/ext-icons/"
# Use paths relative to the demo directory when serving it on GitHub Pages.
for file in web/shell-*.js web/app.js web/app-*.js web/ext.js; do
  sed -e 's#src="/icon.svg"#src="icon.svg"#g' -e 's#"/icon.svg"#"icon.svg"#g' -e 's#"/icon-dark.svg"#"icon-dark.svg"#g' -e 's#"/icon-512.png"#"icon-512.png"#g' -e 's#"/nav-reply.svg"#"nav-reply.svg"#g' -e 's#"/nav-market.svg"#"nav-market.svg"#g' -e 's#"/api/qr?text=#"demo-qr.png?text=#g' "$file" > "$out/${file##*/}"
done
# Install the date and summary fixtures after demo.js.
cat scripts/demo/workbench-agenda-demo.js >> "$out/workbench-today-data.js"
sed -e 's#href="/#href="#g' -e 's#src="/#src="#g' \
    -e 's#<script src="vendor/katex/katex.min.js"></script>#<script src="inbox-docs-demo.js"></script>\n<script src="demo.js"></script>\n<script src="kb-demo.js"></script>\n<script src="vendor/katex/katex.min.js"></script>#' \
    -e 's#<script src="app-automation-settings.js"></script>#<script src="app-automation-settings.js"></script>\n<script src="leader-settings-demo.js"></script>\n<script src="timers-demo.js"></script><script src="machine-monitor-demo.js"></script>#' \
    -e 's#<title>Duomu</title>#<title>Duomu 演示</title>#' \
    -e '/rel="manifest"/d' -e '/<script id="early-api">/,/<\/script>/d' web/index.html > "$out/index.html"
cat >> "$out/app-router.css" <<'CSS'

/* demo only */
.demo-badge { position: fixed; right: 12px; bottom: calc(12px + env(safe-area-inset-bottom)); z-index: 999; font: 500 12px/1 var(--sans); padding: 7px 10px; border-radius: 999px; background: var(--fg); color: var(--bg); text-decoration: none; opacity: .85; }
.demo-badge:hover { opacity: 1; }
body:has(.conv-dock) .demo-badge { bottom: calc(182px + env(safe-area-inset-bottom)); }
@media (min-width: 761px) and (not (pointer: coarse)) {
  body:has(#v-duomu.is-focus-read:not([hidden])) .demo-badge { bottom: calc(56px + env(safe-area-inset-bottom)); }
}
body:has(.doc-card) .demo-badge { bottom: auto; top: 16px; }
body:has(#v-wb.wb-messages-open:not([hidden])) .demo-badge { top: auto; bottom: 2px; padding: 3px 5px; color: var(--t-meta); background: var(--bg); }
body:has(#v-wb:not([hidden]) :is(.menu:not([hidden]), .wb-frame-page.wb-fullscreen)) .demo-badge { display: none; }
/* On touch and narrow screens a chat's input card and the tab bar reach the bottom edge: sit at the top of the
   messages, below whatever bars the header shows, and give way to what opens there. */
@media (pointer: coarse), (max-width: 760px) {
  :is(#v-duomu, #detail) > .viewer { anchor-name: --demo-messages; }
  body:has(:is(#v-duomu, #detail):not([hidden])) .demo-badge { bottom: auto; top: calc(104px + env(safe-area-inset-top)); top: calc(anchor(--demo-messages top, 100px) + 4px); }
  body.mob-drawer-open .demo-badge,
  body:has(:is(#v-duomu, #detail):not([hidden]) .d-head :is(.menu:not([hidden]), .task-panel:not([hidden]), .hs-wrap.is-open)) .demo-badge { display: none; }
}
body:has(#wb-assistant[open]) .demo-badge { bottom: calc(72px + env(safe-area-inset-bottom)); }
body:has(#transcript-view[open]) .demo-badge { bottom: calc(64px + env(safe-area-inset-bottom)); }
@media (max-width: 760px), (max-height: 500px) and (pointer: coarse) {
  body:has(#v-wb:not([hidden])) .demo-badge { top: auto; bottom: calc(68px + env(safe-area-inset-bottom)); }
  body:has(#v-wb.wb-triage-open:not([hidden])) .demo-badge { bottom: calc(120px + env(safe-area-inset-bottom)); }
  body:has(#v-wb.wb-messages-open:not(.inbox-detail-open, [hidden])) .demo-badge { bottom: calc(68px + env(safe-area-inset-bottom)); }
  body:has(#v-wb.wb-messages-open.inbox-detail-open:not([hidden])) .demo-badge { display: none; }
  body:has(.doc-card) .demo-badge { display: none; }
  .inbox-profile:modal .profile-actions::after {
    content: "模拟数据"; align-self: center; margin-inline-start: auto; color: var(--t-meta); font-size: var(--fs-small);
  }
  .inbox-profile:lang(en):modal .profile-actions::after { content: "Demo data"; }
  body:has(.qbar:not([hidden]), .qt-menu:not([hidden]), .qd:not([hidden]), .toast.has-act) .demo-badge { bottom: auto; top: max(52px, env(safe-area-inset-top)); }
}
@media (max-width: 360px) {
  .demo-badge, body:has(.conv-dock) .demo-badge { bottom: auto; top: max(52px, env(safe-area-inset-top)); }
  body:has(.d-head .hdr-slots:not([hidden])) .demo-badge { top: max(96px, env(safe-area-inset-top)); }
}
CSS
echo "built $out"
