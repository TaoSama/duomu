// The same demo when nothing waits for an answer except two messages pinned for later.
export function pinnedOnly(demo) {
  const anchor = "const pinnedIds = [entries[1].id];";
  if (!demo.includes(anchor)) throw new Error(`demo.js no longer has "${anchor}"`);
  return demo.replace(anchor, () => `${anchor}
  pinnedIds.length = 0;
  agents.forEach((a) => { if (a.status === "blocked") a.status = "idle"; });
  entries.push(
    entry("collie", "首页改版已通过验收。新版本什么时候发布？", { id: "pin-1", options: ["今天发布", "明天发布"] }),
    entry("collie", "发布说明已经整理好，请过目。", { id: "pin-2", check: true }));
  [...earlierEntries, ...entries].forEach((e) => { if (e.id.startsWith("pin-")) deferredIds.add(e.id); else dismissed.add(e.id); });`);
}
