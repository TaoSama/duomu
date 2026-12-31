// Starts the hub of internal/duomu/small_model_failover_fixture_test.go: the real
// page and API, with every model provider answered by the test process itself.
import { execFileSync, spawn } from "node:child_process";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";

const pkg = fileURLToPath(new URL("../../internal/duomu", import.meta.url));

export async function startSmallModelHub() {
  const dir = mkdtempSync(path.join(tmpdir(), "duomu-small-model-hub-"));
  const binary = path.join(dir, "duomu.test");
  const cleanUp = () => rmSync(dir, { recursive: true, force: true });
  process.once("exit", cleanUp);
  // The build check vets the package.
  execFileSync("go", ["test", "-vet=off", "-gcflags=-l -dwarf=false", "-ldflags=-w -s", "-c", "-o", binary, "."], { cwd: pkg, stdio: "inherit" });
  const child = spawn(binary, ["-test.run", "^TestSmallModelFailoverFixtureHub$", "-test.timeout", "8m"], {
    cwd: pkg, env: { ...process.env, SMALL_MODEL_FIXTURE_HUB: "1" }, stdio: ["pipe", "pipe", "inherit"],
  });
  const exited = new Promise((resolve) => child.on("exit", resolve));
  const hub = await new Promise((resolve, reject) => {
    let output = "";
    child.stdout.setEncoding("utf8").on("data", (chunk) => {
      output += chunk;
      const ready = /^fixture-hub (.+)$/m.exec(output);
      if (ready && output.endsWith("\n")) resolve(JSON.parse(ready[1]));
    });
    void exited.then(() => reject(new Error(`the hub ended early:\n${output}`)));
  });
  const post = async (url, body, headers = {}) => {
    const res = await fetch(url, { method: body ? "POST" : "GET", headers, body: body && JSON.stringify(body) });
    const text = await res.text();
    return { status: res.status, data: res.headers.get("content-type")?.startsWith("application/json") ? JSON.parse(text) : text };
  };
  return {
    ...hub,
    // Another device: the same API without the page.
    api: (route, body) => post(hub.origin + route, body, { Authorization: `Bearer ${hub.token}`, "Content-Type": "application/json" }),
    async control(command) {
      const { status, data } = await post(hub.control, command);
      if (status !== 200) throw new Error(data);
      return data;
    },
    async stop() {
      child.stdin.end();
      await exited;
      cleanUp();
    },
  };
}
