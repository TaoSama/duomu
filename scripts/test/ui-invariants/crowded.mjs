// The same demo with more than its layout was drawn for: eight computers, long
// names, and the larger text of a phone's own text size setting.
const EXTRA = ["linux-build-server-a", "linux-b", "studio-render-workstation", "laptop-air", "laptop-pro-16"];
export const COMPUTERS = 3 + EXTRA.length;

export function crowd(demo) {
  const insert = (body, anchor, code) => {
    if (!body.includes(anchor)) throw new Error(`demo.js no longer has "${anchor}"`);
    return body.replace(anchor, () => anchor + code);
  };
  const machines = EXTRA.map((id) => ({ id, name: id, os: "linux/amd64", home: "/home/alex", online: true, version: "v0.2.41", agents: ["claude"] }));
  const agents = EXTRA.map((id, i) => ({
    pane_id: `m${i}:p1@${id}`, workspace_id: `m${i}@${id}`, name: `task-${i}`, kind: "claude", status: "idle",
    cwd: "/home/alex/code/tool", topic: `Task ${i}`, run: ["", ""],
  }));
  return insert(
    insert(demo, "const state = () => {", `if (!machines.some((m) => m.id === ${JSON.stringify(EXTRA[0])})) machines.push(...${JSON.stringify(machines)});`),
    "const agents = [", agents.map((a) => `agent(${JSON.stringify(a)}),`).join(""),
  );
}

// Text sizes are tokens, so scaling them enlarges text and leaves the layout alone.
export const scaleText = (page, scale) => page.evaluate((factor) => {
  const root = document.documentElement, style = getComputedStyle(root);
  const sizes = [...style].filter((name) => name.startsWith("--fs-"));
  for (const name of sizes) root.style.removeProperty(name);
  const plain = sizes.map((name) => [name, getComputedStyle(root).getPropertyValue(name).trim()]);
  for (const [name, value] of plain) if (value) root.style.setProperty(name, `calc((${value}) * ${factor})`);
}, scale);
