import { test } from "node:test";
import assert from "node:assert/strict";
import { createRuntime } from "./sidebar-runtime-harness.mjs";

test("sidebar hides Collie worker residual shells while keeping user terminals", () => {
  const rt = createRuntime({
    sideView: "all",
    agents: [
      {
        pane_id: "w1:p1@host-a",
        workspace_id: "w1@host-a",
        workspace_label: "active-worker",
        name: "active-worker",
        kind: "agy",
        status: "working",
        is_agent: true,
        machine: "host-a",
        cwd: "/work/demo-repo",
      },
    ],
    shells: [
      {
        pane_id: "w2:p1@host-a",
        workspace_id: "w2@host-a",
        workspace_label: "failed-worker-a",
        name: "failed-worker-a",
        status: "shell",
        is_agent: false,
        worker_shell: true,
        machine: "host-a",
        cwd: "/work/demo-repo",
      },
      {
        pane_id: "w3:p1@host-a",
        workspace_id: "w3@host-a",
        workspace_label: "orphan-worker-b",
        name: "orphan-worker-b",
        status: "shell",
        is_agent: false,
        worker_shell: true,
        machine: "host-a",
        cwd: "/work/demo-repo",
      },
      {
        pane_id: "w4:p1@host-a",
        workspace_id: "w4@host-a",
        workspace_label: "my-shell",
        name: "my-shell",
        status: "shell",
        is_agent: false,
        machine: "host-a",
        cwd: "/work/demo-repo",
      },
    ],
    workers: [
      { name: "active-worker", pane_id: "w1:p1@host-a", status: "working", ended: false },
    ],
  });

  const html = rt.render();
  assert.deepEqual([...rt.shared.sideAllRows.map((r) => r.id)], ["w1:p1@host-a", "w4:p1@host-a"]);
  assert.deepEqual([...rt.extractRowIds(html)], ["w1:p1@host-a", "w4:p1@host-a"]);

  // Also verify status view's 终端 group hides worker shells and keeps user shells.
  const rtStatus = createRuntime({
    sideView: "status",
    storeSeed: { sideFold: { "status:term": false } },
    shells: [
      {
        pane_id: "w2:p1@host-a",
        workspace_id: "w2@host-a",
        workspace_label: "failed-worker-a",
        name: "failed-worker-a",
        status: "shell",
        is_agent: false,
        worker_shell: true,
        machine: "host-a",
        cwd: "/work/demo-repo",
      },
      {
        pane_id: "w4:p1@host-a",
        workspace_id: "w4@host-a",
        workspace_label: "my-shell",
        name: "my-shell",
        status: "shell",
        is_agent: false,
        machine: "host-a",
        cwd: "/work/demo-repo",
      },
    ],
  });
  rtStatus.render();
  const termGroup = rtStatus.shared.sideGroups(rtStatus.shared.sideAllRows, "status").find((g) => g.key === "term");
  assert.deepEqual([...termGroup.rows.map((r) => r.id)], ["w4:p1@host-a"]);
  assert.deepEqual([...rtStatus.extractRowIds(rtStatus.extractGroupHTML("status:term"))], ["w4:p1@host-a"]);
});
