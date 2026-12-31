// Long made-up conversations for the demo build, used by chat-latency.mjs and
// scripts/test/chat-rendering-browser.test.mjs.
import { readFileSync } from "node:fs";
import { resolve } from "node:path";

// Runs inside demo.js, next to its data.
function fixture({ messages, earlier, panes }) {
  const code = (i) => "```go\n" + Array.from({ length: 24 }, (_, k) => `func step${i}_${k}(ctx context.Context, n int) error { return run(ctx, n+${k}) }`).join("\n") + "\n```";
  const table = (i) => "| 接口 | 场景 | P50 | P99 |\n| --- | --- | ---: | ---: |\n" + Array.from({ length: 12 }, (_, k) => `| \`GET /api/items/${i}/${k}\` | 翻页与筛选 | ${k + 3}.4 | ${k * 7 + 20}.1 |`).join("\n");
  const prose = (i) => `第 ${i} 条示例回复。**结论**：分页排序补上 \`id\` 兜底后稳定。\n\n- 改动在 \`~/code/shop-api/internal/orders/list${i}.go\`\n- 说明见 [文档](https://example.com/docs/${i})\n- 回归 200 轮通过\n\n后续按同样的方式检查其余接口，结果会写进报告。`;
  const body = (i) => prose(i) + (i % 5 === 0 ? "\n\n" + code(i) : "") + (i % 7 === 0 ? "\n\n" + table(i) : "") + (i % 11 === 0 ? "\n\n> 引用一段说明\n> 第二行" : "");
  const at = (n) => new Date(Date.now() - n * 4 * 60000).toISOString();
  const make = (base, n, last) => Array.from({ length: n }, (_, i) => ({
    id: "e" + (base + i), role: i % 2 ? "collie" : "user", thread: "chat:main", at: at(last - i),
    text: i % 2 ? body(i) : `第 ${i} 个问题：订单分页在同一秒内有重复，帮我查一下原因。`,
  }));
  entries.splice(0, entries.length, ...make(200000, messages, messages));
  earlierEntries.splice(0, earlierEntries.length, ...make(100000, earlier, earlier + 300));
  const last = entries.at(-1);
  last.text = "选一个方案继续？"; last.options = ["方案甲", "方案乙", "先不做"];
  readID = last.id;
  for (const a of agents) if (a.status === "blocked") a.status = "idle";
  window.benchPanes = [];
  const thread = (p, n) => Array.from({ length: n }, (_, i) => i % 4 === 0
    ? { kind: "user", text: `${p} 的第 ${i} 个问题，请继续检查。`, at: at(n - i) }
    : i % 4 === 3 ? { kind: "assistant", text: body(i + p.length), at: at(n - i), turn_done: true }
      : tool("Bash", `go test ./internal/orders/${i}`, "ok shop-api/internal/orders 0.4s\n".repeat(6)));
  for (let k = 0; k < panes; k++) {
    const id = `b${k}:p1`;
    agents.push(agent({ pane_id: id, workspace_id: `b${k}`, name: `bench-${k}`, kind: "claude", status: "idle", cwd: "/home/alex/code/shop-api", topic: `示例会话 ${k}`, run: ["sonnet", "medium"] }));
    chats[id] = thread(id, 120);
    railHistory[id] = thread(id + "h", 600);
    window.benchPanes.push(id);
  }
  // Pages of 120, like the hub; a cursor is the count of messages before it.
  window.benchEarlier = (id, before) => {
    const all = railHistory[id], end = Math.min(all.length, Math.round(before / 1024)), from = Math.max(0, end - 120);
    return { messages: all.slice(from, end), earlier: from * 1024, generation: `demo-rail-${id}` };
  };
  window.benchPatch = (id, patch) => {
    for (const s of streams) if (s.path === `/api/panes/${encodeURIComponent(id)}/chat`) s.emit("patch", patch);
  };
  window.benchSuper = () => { for (const s of streams) if (s.path === "/api/events") s.emit("super", sup()); };
  window.benchLen = (id) => chats[id].length;
  window.benchEvents = (type) => { for (const s of streams) if (s.path === "/api/events") s[type]?.(new Event(type.slice(2))); };
  window.benchAppend = (id, msg) => { chats[id].push(msg); };
}

const LONG = { messages: 200, earlier: 600, panes: 40 };
// demo.js of a build with the fixture in place and rtt ms added to each answer.
export function demoScript(dir, rtt, size = LONG) {
  const mark = "  // ───────────────────────────── streams\n";
  let src = readFileSync(resolve(dir, "demo.js"), "utf8");
  const swap = (from, to) => {
    if (!src.includes(from)) throw new Error(`demo.js no longer contains ${JSON.stringify(from)}`);
    src = src.replace(from, () => to);
  };
  swap(mark, `  (${fixture})(${JSON.stringify(size)});\n` + mark);
  swap("    await wait(60);\n", `    await wait(${rtt});\n`);
  swap("this.prime(); }, 30);", `this.prime(); }, ${rtt});`);
  swap("const pageSize = 4;", "const pageSize = 60;");
  // The hub answers one pane's earlier page like an external session's.
  swap("    if ((m = /^\\/api\\/external\\/([^/]+)\\/earlier$/.exec(p)))",
    "    if ((m = /^\\/api\\/panes\\/(b\\d+[^/]*)\\/earlier$/.exec(p))) return json(window.benchEarlier(decodeURIComponent(m[1]), Number(q.get('before'))));\n    if ((m = /^\\/api\\/external\\/([^/]+)\\/earlier$/.exec(p)))");
  return src;
}
