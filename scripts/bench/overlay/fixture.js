// Runs in the page around demo.js: scales the demo to a large installation and
// gives every API call a configurable round trip. All content is made up.
(() => {
  "use strict";
  const scale = window.__benchScale || { projects: 40, agents: 240, external: 160, history: 120, entries: 400, codeLines: 6000, diffLines: 5000, mdSections: 220 };
  const pad = (n, w = 3) => String(n).padStart(w, "0");
  const kinds = ["claude", "codex", "agy"], statuses = ["working", "idle", "idle", "done", "idle", "blocked"];
  const words = ["cache", "order", "search", "invoice", "theme", "retry", "index", "export", "login", "queue"];
  const ago = (min) => new Date(Date.now() - min * 60000).toISOString();
  const project = (i) => "/home/alex/code/project-" + pad(i % scale.projects, 2);
  window.__benchScaleDemo = ({ agents, workers, external, history, entries, agent }) => {
    for (let i = 0; i < scale.agents; i++) {
      const id = "wb" + pad(i), kind = kinds[i % 3], word = words[i % words.length];
      const tree = i % 4 === 0 ? "/.claude/worktrees/" + word + "-" + pad(i) : "";
      agents.push(agent({
        pane_id: id + ":p1", workspace_id: id, name: word + "-task-" + pad(i), kind, status: statuses[i % statuses.length],
        cwd: project(i) + tree, topic: "Improve " + word + " handling, part " + i,
        git: { worktree: tree ? word + "-" + pad(i) : "main", main_worktree: !tree, branch: tree ? "feat/" + word + "-" + i : "main" },
        run: ["model-a", "medium"],
      }));
      if (i % 2 === 0) workers.push({
        name: word + "-task-" + pad(i), kind, cwd: project(i), task: "Improve " + word + " handling, part " + i, thread: "chat:main",
        pane_id: id + ":p1", workspace_id: id, machine: "", created_by: "collie", created_at: ago(20 + i), status: statuses[i % statuses.length],
        last_report: "Step " + i + " finished.", report_at: ago(10 + i), searchable: true,
      });
    }
    for (let i = 0; i < scale.external; i++) external.push({
      id: "bx" + pad(i), kind: kinds[i % 3], pid: 9000 + i, cwd: project(i), app: "Terminal", surface: "cli", started: ago(100 + i),
      session: "bx-session-" + pad(i), title: "Review " + words[i % words.length] + " change " + i, updated: ago(30 + i), status: "idle", can_send: false, live: i % 3 === 0,
    });
    for (let i = 0; i < scale.history; i++) history.push({
      id: "bh" + pad(i), kind: kinds[i % 3], cwd: project(i), name: "past-" + pad(i), session: "bh-session-" + pad(i),
      ended: ago(600 + i * 9), topic: "Archived " + words[i % words.length] + " work " + i,
    });
    const extra = [];
    for (let i = 0; i < scale.entries; i++) extra.push({
      id: "e" + (100000 + i), role: i % 2 ? "collie" : "user", thread: "chat:main", at: ago(4000 - i * 4),
      text: (i % 2 ? "Finished the " : "Please check the ") + words[i % words.length] + " module, item " + i + ".\n\n- first point about " + words[(i + 3) % words.length] + "\n- second point with `code_" + i + "`\n\nSee ~/code/project-01/internal/module.go for details.",
    });
    entries.unshift(...extra);
  };
  const codeLine = (i) => i % 12 === 0 ? "func handleItem" + i + "(ctx context.Context, id int64) (*Item, error) {"
    : i % 12 === 11 ? "}" : "\tif value := lookup(\"" + words[i % words.length] + "_" + i + "\", " + i + "); value != nil { return value, nil } // step " + i;
  const files = {
    "bench-code.go": () => "package bench\n\n" + Array.from({ length: scale.codeLines }, (_, i) => codeLine(i)).join("\n") + "\n",
    "bench-small.go": () => "package bench\n\n" + Array.from({ length: 200 }, (_, i) => codeLine(i)).join("\n") + "\n",
    "bench-mid.go": () => "package bench\n\n" + Array.from({ length: 2400 }, (_, i) => codeLine(i)).join("\n") + "\n",
    "bench-doc.md": () => Array.from({ length: scale.mdSections }, (_, i) => `## Section ${i}\n\nParagraph about **${words[i % 10]}** with a [link](https://example.com/${i}) and \`inline_${i}\`.\n\n- item one\n- item two\n\n${i % 5 ? "" : "| Name | Value |\n| --- | --- |\n| a | " + i + " |\n| b | " + (i + 1) + " |\n\n"}${i % 4 ? "" : "```go\n" + Array.from({ length: 12 }, (_, j) => codeLine(i * 12 + j)).join("\n") + "\n```\n"}`).join("\n"),
  };
  const patch = () => {
    const out = ["diff --git a/bench-code.go b/bench-code.go", "--- a/bench-code.go", "+++ b/bench-code.go"];
    for (let i = 0; i < scale.diffLines; i += 50) {
      out.push(`@@ -${i + 1},50 +${i + 1},50 @@`);
      for (let j = 0; j < 50; j++) out.push((j % 5 === 1 ? "-" : j % 5 === 2 ? "+" : " ") + codeLine(i + j));
    }
    return out.join("\n") + "\n";
  };
  const requests = window.__benchRequests = [];
  const cache = new Map();
  const memo = (key, make) => { if (!cache.has(key)) cache.set(key, make()); return cache.get(key); };
  const wait = () => new Promise((resolve) => setTimeout(resolve, window.__benchRTT ?? 20));
  window.__benchWrapFetch = () => {
    const demo = window.fetch;
    window.fetch = async (input, init) => {
      const url = new URL(typeof input === "string" ? input : input.url, location.href);
      const at = url.pathname.indexOf("/api/");
      if (at < 0) return demo(input, init);
      const path = url.pathname.slice(at);
      const row = { path: path + url.search, start: performance.now() };
      requests.push(row);
      const done = (response) => { row.end = performance.now(); return response; };
      const name = (url.searchParams.get("path") || "").split("/").pop();
      if (path === "/api/file" && files[name]) {
        await wait();
        init?.signal?.throwIfAborted();
        const blob = new Blob([memo(name, files[name])]);
        return done(new Response(init?.method === "HEAD" ? null : blob, { headers: { "Content-Type": "application/octet-stream", "X-File-Kind": "text", "X-File-Size": String(blob.size), "X-File-Path": encodeURIComponent("~/code/" + name) } }));
      }
      if (path === "/api/file/diff") {
        await wait();
        return done(name === "bench-code.go"
          ? Response.json({ status: "modified", base: "HEAD", added: 1000, removed: 1000, patch: memo("patch", patch) })
          : Response.json({ status: "clean" }));
      }
      return done(await demo(input, init));
    };
  };
})();
