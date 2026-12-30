import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { spawnSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";
import { git, initRepo, makeCommit, makeTempRoot } from "./release-publish-harness.mjs";

const entry = fileURLToPath(new URL("../release-ci.mjs", import.meta.url));
const names = [
  "duomu-darwin-amd64", "duomu-darwin-arm64", "duomu-linux-amd64", "duomu-linux-arm64",
  "collie-darwin-amd64", "collie-darwin-arm64", "collie-linux-amd64", "collie-linux-arm64",
  "LICENSE", "checksums.txt",
];
const version = "v2026.0101.4";
const asset = (name, index) => ({
  id: index + 1, name, size: name.length, state: "uploaded",
  digest: "sha256:" + createHash("sha256").update(name).digest("hex"),
});

function fixture(t, { item = null, createFailure = null, tagged = true, largeHistory = false, loudUpload = false, badUpload = null, finishedNotes = null } = {}) {
  const temp = makeTempRoot(t, "duomu-release-ci-");
  const checkout = path.join(temp, "checkout");
  const bare = path.join(temp, "origin");
  initRepo(checkout);
  initRepo(bare);
  git(["remote", "add", "origin", bare], checkout);
  makeCommit(checkout, "fix: exercise release workflow");
  if (tagged) git(["tag", "-a", version, "-m", version], checkout);
  git(["push", "origin", "HEAD:main", "--tags"], checkout);
  fs.mkdirSync(path.join(checkout, "dist"));
  for (const name of names) fs.writeFileSync(path.join(checkout, "dist", name), name);
  const statePath = path.join(temp, "release.json");
  const notesFile = path.join(temp, "notes.md");
  fs.writeFileSync(statePath, JSON.stringify({ item, createFailure, largeHistory, loudUpload, badUpload, finishedNotes, uploadCalls: [], writes: [] }));
  fs.writeFileSync(path.join(temp, "gh"), `#!/usr/bin/env node
const fs = require("node:fs");
const crypto = require("node:crypto");
const path = require("node:path");
const file = process.env.TEST_RELEASE_STATE;
const state = JSON.parse(fs.readFileSync(file));
const args = process.argv.slice(2);
function save() { fs.writeFileSync(file, JSON.stringify(state)); }
function fail(message) { console.error(message); process.exit(1); }
function metadata({ tag_name, draft, prerelease, assets, body }) {
  const unfinished = /^<!-- duomu-release:(ci-install-only|pending) -->/.test(body ?? "");
  return { tag_name, draft, prerelease, assets, unfinished };
}
const query = args.includes("--jq") ? args[args.indexOf("--jq") + 1] : "";
if (args[0] === "api" && args.includes("--include")) {
  if (!state.item || state.item.draft || !args.at(-1).endsWith("/" + state.item.tag_name)) {
    console.log("HTTP/2.0 404 Not Found\\r\\n\\r\\n{}");
    fail("HTTP 404");
  }
  console.log("HTTP/2.0 200 OK\\r\\nContent-Type: application/json\\r\\n\\r\\n" +
    JSON.stringify(query ? metadata(state.item) : state.item));
} else if (args[0] === "api" && args.includes("--paginate")) {
  const history = state.largeHistory
    ? Array.from({ length: 100 }, (_, i) => ({ tag_name: "v2025.0101." + (i + 1), body: "x".repeat(64 * 1024) }))
    : [];
  const pages = [history, state.item ? [state.item] : []];
  if (args.includes("--slurp")) {
    console.log(JSON.stringify(pages));
  } else {
    if (!query.includes('.[] | select(.tag_name == ')) fail("missing tag filter");
    for (const page of pages) {
      for (const item of page) {
        if (query.includes(JSON.stringify(item.tag_name))) console.log(JSON.stringify(metadata(item)));
      }
    }
  }
} else if (args[0] === "api" && args.includes("DELETE")) {
  const id = Number(args.at(-1).split("/").at(-1));
  state.item.assets = state.item.assets.filter(asset => asset.id !== id);
  state.writes.push("delete:" + id);
  save();
} else if (args[0] === "release" && args[1] === "create") {
  if (state.item || !args.includes("--verify-tag") || !args.includes("--draft")) fail("invalid create");
  state.writes.push("create:" + args[2]);
  if (state.createFailure !== "before") {
    state.item = { tag_name: args[2], draft: true, assets: [], body: args[args.indexOf("--notes") + 1] };
  }
  const failure = state.createFailure;
  state.createFailure = null;
  save();
  if (failure) fail("HTTP 500");
} else if (args[0] === "release" && args[1] === "upload") {
  if (args[2] !== state.item.tag_name) fail("wrong release");
  const files = args.slice(3, args.indexOf("--repo"));
  state.uploadCalls.push(files.map(file => path.basename(file)));
  let failed = false;
  for (const source of files) {
    const name = path.basename(source);
    if (state.item.assets.some(asset => asset.name === name)) fail("duplicate upload");
    if (name === "checksums.txt" && state.item.assets.length !== 9) fail("manifest uploaded before its payloads");
    const bad = state.badUpload?.name === name && state.badUpload.times-- > 0;
    if (bad && !state.badUpload.silent) { failed = true; continue; }
    const data = fs.readFileSync(source);
    state.writes.push("upload:" + name);
    state.item.assets.push({ id: 100 + state.writes.length, name, size: data.length, state: bad ? "starter" : "uploaded",
      digest: "sha256:" + crypto.createHash("sha256").update(data).digest("hex") });
  }
  save();
  if (state.finishedNotes) fs.writeFileSync(process.env.TEST_NOTES_FILE, state.finishedNotes);
  if (failed) fail("HTTP 502");
  if (state.loudUpload) console.log("x".repeat(2 * 1024 * 1024));
} else if (args[0] === "release" && args[1] === "edit") {
  if (args[2] !== state.item.tag_name || state.item.assets.length !== 10) fail("incomplete draft");
  state.writes.push("publish:" + args[2]);
  state.item.draft = false;
  if (args.includes("--notes")) state.item.body = args[args.indexOf("--notes") + 1];
  save();
} else {
  fail("unexpected gh call: " + JSON.stringify(args));
}
`, { mode: 0o755 });

  const revision = git(["rev-parse", "HEAD"], checkout).trim();
  const run = (...args) => spawnSync(process.execPath, [entry, "--revision", revision, ...args], {
    cwd: checkout, encoding: "utf8", env: {
      ...process.env, PATH: temp + path.delimiter + process.env.PATH,
      COLLIE_RELEASE_REPO: "example/fixture", TEST_RELEASE_STATE: statePath,
      TEST_NOTES_FILE: notesFile,
    },
  });
  const notes = text => {
    fs.writeFileSync(notesFile, text);
    return ["--notes-file", notesFile];
  };
  function selected() {
    const result = run();
    assert.equal(result.status, 0, result.stderr);
    return result.stdout.trim();
  }
  return { checkout, selected, run, notes, notesFile, state: () => JSON.parse(fs.readFileSync(statePath)) };
}

test("publication finds a draft after a multi-megabyte page of unrelated releases", t => {
  const fx = fixture(t, {
    item: { tag_name: version, draft: true, assets: [asset(names[0], 0)] },
    largeHistory: true,
  });
  assert.equal(fx.selected(), version);
  const result = fx.run("--publish", version, ...fx.notes("Install"));
  assert.equal(result.status, 0, result.stderr);
  assert.deepEqual(fx.state().writes, [...names.slice(1).map(name => "upload:" + name), "publish:" + version]);
  assert.equal(fx.selected(), "");
});

test("publication writes generated notes at draft creation and replaces old installation-only drafts", t => {
  const body = "<!-- duomu-release:zh -->\n修复说明\n<!-- duomu-release:en -->\nFix notes\n<!-- duomu-release:end -->";
  for (const draft of [null, {
    tag_name: version, draft: true, assets: [], body: "<!-- duomu-release:ci-install-only -->\n\nInstall",
  }]) {
    const fx = fixture(t, { item: draft });
    const result = fx.run("--publish", version, ...fx.notes(body));
    assert.equal(result.status, 0, result.stderr);
    assert.equal(fx.state().item.draft, false);
    assert.equal(fx.state().item.body, body);
  }
});

test("publication drains verbose uploads without hitting the child-process output limit", t => {
  const fx = fixture(t, { loudUpload: true });
  const result = fx.run("--publish", version, ...fx.notes("Install"));
  assert.equal(result.status, 0, result.stderr);
  assert.equal(result.stdout, "");
  assert.deepEqual(fx.state().writes, ["create:" + version, ...names.map(name => "upload:" + name), "publish:" + version]);
});

const pending = "<!-- duomu-release:pending -->\n<!-- duomu-release:zh -->\n- title\n<!-- duomu-release:end -->";

test("copy finished during the uploads is what the release opens with", t => {
  const fx = fixture(t, { finishedNotes: "real copy" });
  const result = fx.run("--publish", version, ...fx.notes(pending), "--notes-wait", "0");
  assert.equal(result.status, 0, result.stderr);
  assert.equal(fx.state().item.body, "real copy");
});

test("unfinished copy holds the release for the given time only", t => {
  for (const [wait, done, least, most] of [["1", false, 1000, 4000], ["30", true, 0, 4000]]) {
    const fx = fixture(t);
    const args = fx.notes(pending);
    if (done) fs.writeFileSync(`${fx.notesFile}.done`, "");
    const began = Date.now();
    const result = fx.run("--publish", version, ...args, "--notes-wait", wait);
    const took = Date.now() - began;
    assert.equal(result.status, 0, result.stderr);
    assert.ok(took >= least && took < most, `took ${took} ms`);
    assert.equal(fx.state().item.draft, false);
    assert.equal(fx.state().item.body, pending);
  }
});

test("a draft that already has its copy keeps it when the next attempt has titles only", t => {
  const fx = fixture(t, { item: { tag_name: version, draft: true, assets: [], body: "real copy" } });
  assert.equal(fx.run("--publish", version, ...fx.notes(pending), "--notes-wait", "0").status, 0);
  assert.equal(fx.state().item.draft, false);
  assert.equal(fx.state().item.body, "real copy");
});

test("empty notes never reach a release", t => {
  const fx = fixture(t);
  assert.notEqual(fx.run("--publish", version, ...fx.notes("\n")).status, 0);
  assert.equal(fx.state().item, null);
});

test("payloads go up in one call and the manifest alone after them", t => {
  const fx = fixture(t);
  assert.equal(fx.run("--publish", version, ...fx.notes("Install")).status, 0);
  assert.deepEqual(fx.state().uploadCalls, [names.slice(0, -1), ["checksums.txt"]]);
});

test("one failed upload is retried alone, and the release opens only after it", t => {
  const fx = fixture(t, { badUpload: { name: names[2], times: 1 } });
  const result = fx.run("--publish", version, ...fx.notes("Install"));
  assert.equal(result.status, 0, result.stderr);
  assert.deepEqual(fx.state().uploadCalls, [names.slice(0, -1), [names[2]], ["checksums.txt"]]);
  assert.equal(fx.state().writes.at(-1), "publish:" + version);
});

for (const [label, badUpload] of [
  ["keeps failing", { name: names[2], times: 99 }],
  ["is reported done but never arrives whole", { name: names[2], times: 99, silent: true }],
  ["fails for the manifest", { name: "checksums.txt", times: 99 }],
]) {
  test(`a release stays a draft when one upload ${label}`, t => {
    const fx = fixture(t, { badUpload });
    const result = fx.run("--publish", version, ...fx.notes("Install"));
    assert.notEqual(result.status, 0);
    assert.equal(fx.state().item.draft, true);
    assert.ok(!fx.state().writes.includes("publish:" + version));
  });
}

test("publication preserves a complete release from a different signed build of the same tag", t => {
  const uploaded = names.map((name, index) => ({ ...asset(name, index), digest: asset("signed:" + name, index).digest }));
  const fx = fixture(t, { item: { tag_name: version, draft: false, assets: uploaded } });
  assert.equal(fx.selected(), "");
  const result = fx.run("--publish", version, ...fx.notes("Install"));
  assert.equal(result.status, 0, result.stderr);
  assert.deepEqual(fx.state().writes, []);
});

for (const [label, createFailure] of [["tag only", null], ["500 before draft", "before"], ["500 after draft", "after"]]) {
  test(`publication recovers ${label} under the same tag`, t => {
    const fx = fixture(t, { createFailure });
    assert.equal(fx.selected(), version);
    const result = fx.run("--publish", version, ...fx.notes("Install"));
    assert.equal(result.status, 0, result.stderr);
    assert.equal(fx.state().item.draft, false);
    assert.deepEqual(fx.state().item.assets.map(row => row.name), names);
    assert.equal(fx.selected(), "");
    assert.equal(fx.state().writes.filter(row => row === "create:" + version).length, createFailure === "before" ? 2 : 1);
    assert.equal(git(["tag", "-l"], fx.checkout).trim(), version);
  });
}

for (const draft of [true, false]) {
  test(`publication repairs ${draft ? "draft" : "public"} assets and preserves matching bytes`, t => {
    const fx = fixture(t, { item: { tag_name: version, draft, assets: [
      asset(names[0], 0), { ...asset(names[1], 1), state: "starter" }, asset(names.at(-1), names.length - 1),
    ] } });
    assert.equal(fx.selected(), version);
    const result = fx.run("--publish", version, ...fx.notes("Install"));
    assert.equal(result.status, 0, result.stderr);
    assert.equal(fx.selected(), "");
    assert.deepEqual(fx.state().writes, [
      "delete:" + names.length, "delete:2", ...names.slice(1).map(name => "upload:" + name),
      ...(draft ? ["publish:" + version] : []),
    ]);
  });
}

test("publication rechecks same-commit tags after building", t => {
  const fx = fixture(t, { tagged: false });
  const planned = fx.selected();
  git(["tag", "-a", version, "-m", version], fx.checkout);
  git(["push", "origin", "refs/tags/" + version], fx.checkout);
  const result = fx.run("--publish", planned, ...fx.notes("Install"));
  assert.notEqual(result.status, 0);
  assert.match(result.stderr, /remote selected/);
  assert.deepEqual(fx.state().writes, []);
  assert.equal(fx.selected(), version);
});

test("new version cannot sort before an existing release day", t => {
  const fx = fixture(t, { tagged: false });
  makeCommit(fx.checkout, "fix: one more change");
  git(["tag", "v2099.0101.12"], fx.checkout);
  git(["push", "origin", "refs/tags/v2099.0101.12"], fx.checkout);
  assert.equal(fx.selected(), "v2099.0101.13");
});

test("publication repairs a complete release with a mismatched digest", t => {
  const uploaded = names.map(asset);
  uploaded[1].digest = uploaded[0].digest;
  const fx = fixture(t, { item: { tag_name: version, draft: false, assets: uploaded } });
  assert.equal(fx.selected(), "");

  const result = fx.run("--publish", version, ...fx.notes("Install"));
  assert.equal(result.status, 0, result.stderr);
  const repaired = fx.state();
  assert.deepEqual(repaired.writes, ["delete:" + names.length, "delete:2", "upload:" + names[1], "upload:checksums.txt"]);
  for (const [index, name] of names.entries()) {
    assert.equal(repaired.item.assets.find(row => row.name === name).digest, asset(name, index).digest);
  }

  assert.equal(fx.run("--publish", version, ...fx.notes("Install")).status, 0);
  assert.deepEqual(fx.state().writes, repaired.writes);
});
