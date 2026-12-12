import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";

import { nextReleaseTag, releaseDay } from "../release-version.mjs";

const entry = fileURLToPath(new URL("../release-version.mjs", import.meta.url));

function tagRepo(tags, branches = []) {
  const repo = mkdtempSync(join(tmpdir(), "collie-release-version-"));
  const git = (...args) =>
    execFileSync("git", ["-C", repo, ...args], { stdio: "ignore" });
  git("init", "-q");
  git("config", "user.name", "Release Version Test");
  git("config", "user.email", "release-version@example.invalid");
  git("commit", "--allow-empty", "-qm", "test");
  for (const tag of tags) git("tag", tag);
  for (const branch of branches) git("branch", branch);
  return repo;
}

test("releaseDay uses the Beijing date throughout the UTC evening", () => {
  const sameDay = ["2026-12-11T15:00:00Z", "2026-12-11T15:59:59Z"];
  const nextDay = [
    "2026-12-11T16:00:00Z",
    "2026-12-11T16:00:01Z",
    "2026-12-11T23:59:59Z",
  ];
  for (const value of sameDay) {
    assert.equal(releaseDay(new Date(value)), "2026.1211", value);
  }
  for (const value of nextDay) {
    assert.equal(releaseDay(new Date(value)), "2026.1212", value);
  }
});

test("nextReleaseTag continues the highest sequence on the Beijing date", () => {
  const tags = ["v2026.1211.15", "v2026.1212.1", "v2026.1212.7", "android-v0.1.15"];
  const now = new Date("2026-12-12T14:00:00Z"); // 22:00 Beijing
  assert.equal(nextReleaseTag(tags, now), "v2026.1212.8");
});

test("nextReleaseTag resumes an existing Beijing date after the timezone switch", () => {
  const now = new Date("2026-12-11T16:30:00Z"); // 00:30 Beijing on 12-12
  assert.equal(nextReleaseTag(["v2026.1211.10"], now), "v2026.1212.1");
  assert.equal(
    nextReleaseTag(["v2026.1211.10", "v2026.1212.2"], now),
    "v2026.1212.3",
  );
});

test("nextReleaseTag starts at .1 on the first Beijing day after UTC midnight", () => {
  const now = new Date("2026-12-12T16:30:00Z"); // 00:30 Beijing on 12-13
  assert.equal(nextReleaseTag(["v2026.1212.7"], now), "v2026.1213.1");
});

test("nextReleaseTag never moves behind the latest existing release day", () => {
  const now = new Date("2026-12-12T14:00:00Z");
  assert.equal(nextReleaseTag(["v2099.0101.12"], now), "v2099.0101.13");
});

test("CLI --day uses the fixed Beijing boundary clock", () => {
  const result = spawnSync(
    process.execPath,
    [entry, "--day", "--now", "2026-12-11T16:00:00Z"],
    { encoding: "utf8" },
  );
  assert.equal(result.status, 0, result.stderr);
  assert.equal(result.stdout, "2026.1212\n");
});

test("CLI --next keeps tags visible when a branch has the same name", () => {
  const repo = tagRepo(
    ["v2026.1212.8", "v2026.1212.8-rc.1"],
    ["v2026.1212.8"],
  );
  try {
    const result = spawnSync(
      process.execPath,
      [
        entry,
        "--next",
        "--now",
        "2026-12-12T14:00:00Z",
      ],
      { cwd: repo, encoding: "utf8" },
    );
    assert.equal(result.status, 0, result.stderr);
    assert.equal(result.stdout, "v2026.1212.9\n");
  } finally {
    rmSync(repo, { recursive: true, force: true });
  }
});
