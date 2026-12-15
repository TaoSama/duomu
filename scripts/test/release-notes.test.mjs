import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { spawnSync } from "node:child_process";
import { fileURLToPath, pathToFileURL } from "node:url";

import {
  collectReleaseEntries,
  dedupeTopics,
  isDateReleaseTag,
  isMainEntry,
  main,
  parseConventionalSubject,
  parseDateTag,
  renderReleaseNotes,
  resolvePreviousTag,
} from "../release-notes.mjs";
import {
  git,
  initRepo,
  makeCommit,
  makeTempRoot,
  setupReleasePublish,
  tag,
} from "./release-publish-harness.mjs";

const repoRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../..");
const notesCli = path.join(repoRoot, "scripts/release-notes.mjs");
const releaseSh = path.join(repoRoot, "scripts/release.sh");

function runCli(args, cwd) {
  return spawnSync(process.execPath, [notesCli, ...args], {
    cwd,
    encoding: "utf8",
  });
}

test("parseDateTag accepts only vYYYY.MMDD.N and rejects other tag families", () => {
  assert.deepEqual(parseDateTag("v2026.1210.9"), {
    year: 2026, month: 12, day: 10, sequence: 9,
  });
  assert.equal(isDateReleaseTag("v2026.1210.10"), true);
  assert.equal(parseDateTag("v0.1.0"), null);
  assert.equal(parseDateTag("v0.2.12"), null);
  assert.equal(parseDateTag("android-v0.1.13"), null);
  assert.equal(parseDateTag("v2026.1210"), null);
  assert.equal(parseDateTag("v2026.1210.9-rc1"), null);
  assert.equal(parseDateTag("v2026.1301.1"), null); // bad month
  assert.equal(parseDateTag("v2026.0230.1"), null); // bad day
  assert.equal(parseDateTag("v2026.0229.1"), null); // 2026 is not a leap year
});

test("parseConventionalSubject strips type, scope and breaking marker", () => {
  assert.deepEqual(parseConventionalSubject("feat(collie): tune workers"), {
    type: "feat", description: "tune workers",
  });
  assert.deepEqual(parseConventionalSubject("fix: crash on startup"), {
    type: "fix", description: "crash on startup",
  });
  assert.deepEqual(parseConventionalSubject("feat!: redesign config"), {
    type: "feat", description: "redesign config",
  });
  assert.deepEqual(
    parseConventionalSubject("fix(api)!: bang after scope"),
    { type: "fix", description: "bang after scope" },
  );
  assert.equal(parseConventionalSubject("FEAT(Web): case-insensitive type").type, "feat");
  assert.equal(parseConventionalSubject("chore: tidy"), null);
  assert.equal(parseConventionalSubject("merge: send drafts"), null);
  assert.equal(parseConventionalSubject("not a conventional commit"), null);
  assert.equal(parseConventionalSubject("feat:   "), null);
});

test("dedupeTopics keeps the first case-insensitive topic across scopes", () => {
  const entries = [
    { type: "feat", description: "Add widget" },
    { type: "feat", description: "add widget" },
    { type: "feat", description: "Add widget" },
    { type: "fix", description: "other fix" },
  ];
  const deduped = dedupeTopics(entries);
  assert.equal(deduped.length, 2);
  assert.equal(deduped[0].description, "Add widget");
});

test("renderReleaseNotes groups sections and returns empty string without matches", () => {
  assert.equal(renderReleaseNotes([]), "");
  const md = renderReleaseNotes([
    { type: "fix", description: "second fix" },
    { type: "feat", description: "first feature" },
    { type: "feat", description: "big change" },
  ]);
  assert.match(md, /^## 新功能\n\n- first feature\n- big change\n\n## 修复\n\n- second fix\n$/);
  // No empty headings are ever emitted.
  assert.doesNotMatch(md, /^## .+$\n\n## /m);
});

test("temp git repo: tags, merges, scope, duplicates and categorization", async (t) => {
  const root = makeTempRoot(t, "collie-rn-git-");
  const repo = path.join(root, "repo");
  const base = initRepo(repo);
  let n = 0;
  const next = () => ++n;

  makeCommit(repo, "chore: initial import", next);
  tag(repo, "v2026.1201.1");
  makeCommit(repo, "feat: base feature", next);
  tag(repo, "v2026.1210.9");

  makeCommit(repo, "feat(web): add widget", next);
  makeCommit(repo, "fix(server): correct retry", next);
  makeCommit(repo, "feat!: redesign config", next);
  makeCommit(repo, "feat(app): add widget", next); // duplicate after stripping scope
  makeCommit(repo, "chore: tidy logs", next);

  // A real merge commit plus a branch-only conventional commit.
  git(["checkout", "-q", "-b", "topic"], repo);
  makeCommit(repo, "feat: branch-only feature", next);
  git(["checkout", "-q", base], repo);
  makeCommit(repo, "fix(ui): mainline tweak", next);
  git(["merge", "--no-ff", "-q", "-m", "feat: merge commit subject should be excluded", "topic"], repo);
  tag(repo, "v2026.1210.10");

  makeCommit(repo, "fix: duplicate fix topic", next);
  makeCommit(repo, "fix(ui): duplicate fix topic", next);
  makeCommit(repo, "docs: update readme", next);
  tag(repo, "v2026.1210.11");
  tag(repo, "android-v1.0.0");
  tag(repo, "v0.9.0");

  // Previous tag selection excludes the current version even when it exists.
  assert.equal(await resolvePreviousTag({ repo, current: "v2026.1210.11" }), "v2026.1210.10");
  assert.equal(await resolvePreviousTag({ repo, current: "v2026.1210.12" }), "v2026.1210.11");
  assert.equal(await resolvePreviousTag({ repo, current: "v2026.1210.10" }), "v2026.1210.9");
  await assert.rejects(resolvePreviousTag({ repo, current: "v0.9.0" }), /正式日期 tag/);

  const firstEntries = await collectReleaseEntries({ repo, from: "v2026.1210.9", to: "v2026.1210.10" });
  const md = renderReleaseNotes(firstEntries);

  assert.ok(md.indexOf("## 新功能") < md.indexOf("## 修复"));
  assert.equal((md.match(/- add widget/g) || []).length, 1, "cross-scope duplicate collapsed");
  assert.match(md, /- redesign config/);
  assert.match(md, /- branch-only feature/);
  assert.match(md, /- correct retry/);
  assert.match(md, /- mainline tweak/);
  assert.doesNotMatch(md, /merge commit subject should be excluded/);
  assert.doesNotMatch(md, /tidy logs/);
  assert.doesNotMatch(md, /\(web\)/);
  assert.doesNotMatch(md, /\(server\)/);

  // Second range: only duplicate fixes + a docs commit -> one fix bullet, no feature heading.
  const secondEntries = await collectReleaseEntries({ repo, from: "v2026.1210.10", to: "v2026.1210.11" });
  const secondMd = renderReleaseNotes(secondEntries);
  assert.equal((secondMd.match(/- duplicate fix topic/g) || []).length, 1);
  assert.match(secondMd, /## 修复/);
  assert.doesNotMatch(secondMd, /## 新功能/);
  assert.doesNotMatch(secondMd, /update readme/);
});

test("temp git repo: range with no conventional commits renders empty", async (t) => {
  const root = makeTempRoot(t, "collie-rn-empty-");
  const repo = path.join(root, "repo");
  initRepo(repo);
  let n = 0;
  const next = () => ++n;
  makeCommit(repo, "chore: first", next);
  tag(repo, "v2026.1210.1");
  makeCommit(repo, "chore: second", next);
  makeCommit(repo, "docs: readme", next);

  const entries = await collectReleaseEntries({ repo, from: "v2026.1210.1", to: "HEAD" });
  assert.deepEqual(entries, []);
  assert.equal(renderReleaseNotes(entries), "");
  assert.equal(
    await resolvePreviousTag({ repo, current: "v2026.1210.2" }),
    "v2026.1210.1",
  );
});

test("CLI: help, missing params, bad range and missing previous tag fail correctly", async (t) => {
  const root = makeTempRoot(t, "collie-rn-cli-");
  const repo = path.join(root, "repo");
  initRepo(repo);
  let n = 0;
  makeCommit(repo, "chore: init", () => ++n);

  const help = runCli(["--help"]);
  assert.equal(help.status, 0, help.stderr);
  assert.match(help.stdout, /--from/);
  assert.match(help.stdout, /--to/);
  assert.match(help.stdout, /--resolve-previous/);

  const shortHelp = runCli(["-h"]);
  assert.equal(shortHelp.status, 0);

  assert.notEqual(runCli([]).status, 0);
  assert.notEqual(runCli(["--from", "v2026.1210.1"]).status, 0);
  assert.notEqual(runCli(["--to", "HEAD"]).status, 0);

  const badRange = runCli(["--repo", repo, "--from", "does-not-exist", "--to", "HEAD"]);
  assert.notEqual(badRange.status, 0);
  assert.match(badRange.stderr, /失败/);

  const noPrev = runCli(["--repo", repo, "--resolve-previous", "--current", "v2026.1210.99"]);
  assert.notEqual(noPrev.status, 0);
  assert.match(noPrev.stderr, /previous|之前/);

  const missingCurrent = runCli(["--repo", repo, "--resolve-previous"]);
  assert.notEqual(missingCurrent.status, 0);
});

test("main() returns usage code 2 for unknown flags and 0 for help", async () => {
  let out = "";
  let err = "";
  const code = await main(["--bogus"], {
    stdout: { write: (s) => { out += s; } },
    stderr: { write: (s) => { err += s; } },
  });
  assert.equal(code, 2);
  assert.match(err, /参数错误/);

  out = "";
  const helpCode = await main(["-h"], {
    stdout: { write: (s) => { out += s; } },
    stderr: { write: () => {} },
  });
  assert.equal(helpCode, 0);
  assert.match(out, /新功能/);
});

test("isMainEntry matches the real file and paths reached through symlinks", (t) => {
  const root = makeTempRoot(t, "collie-rn-entry-");
  const target = path.join(root, "release-notes.mjs");
  fs.copyFileSync(notesCli, target);
  const moduleUrl = pathToFileURL(target).href;

  assert.equal(isMainEntry(target, moduleUrl), true);

  // macOS /tmp is a symlink to /private/tmp: a literal URL comparison misses
  // it, so the entry guard must compare real paths.
  const link = path.join(root, "linked-entry.mjs");
  fs.symlinkSync(target, link);
  assert.equal(isMainEntry(link, moduleUrl), true);

  assert.equal(isMainEntry(undefined, moduleUrl), false);
  assert.equal(isMainEntry("", moduleUrl), false);
  assert.equal(isMainEntry(path.join(root, "missing.mjs"), moduleUrl), false);

  const other = path.join(root, "other.mjs");
  fs.writeFileSync(other, "// different file\n");
  assert.equal(isMainEntry(other, moduleUrl), false);
});

test("release.sh statically resolves previous tag before tagging and feeds gh notes", () => {
  const script = fs.readFileSync(releaseSh, "utf8");
  const src = fs.readFileSync(path.join(path.dirname(releaseSh), "release-notes.sh"), "utf8");
  assert.match(src, /release-notes\.mjs/);
  assert.match(src, /release-copy\.mjs/);
  assert.match(src, /--resolve-previous --current "\$version"/);
  assert.match(src, /git fetch origin --tags --quiet \|\| fail/);
  assert.ok(src.indexOf("git fetch origin --tags") < src.indexOf("previous_tag=$(node"));
  // A shallow clone truncates the commit range and would silently produce
  // install-only notes: complete the history, then verify the range boundary.
  assert.match(src, /git rev-parse --is-shallow-repository/);
  assert.match(src, /git fetch origin --unshallow --tags --quiet \|\| fail/);
  assert.match(src, /git merge-base --is-ancestor "\$previous_tag" "\$revision" \|\| fail/);
  assert.ok(src.indexOf("--unshallow") < src.indexOf("previous_tag=$(node"));
  assert.ok(src.indexOf("merge-base --is-ancestor") < src.indexOf('summary=$(node'));
  // An empty range (previous tag already on HEAD) passes the ancestor check,
  // so a peeled-tag equality gate must abort before any gh call.
  assert.match(src, /empty release range/);
  assert.match(src, /rev-parse "\$previous_tag\^\{commit\}"\)"/);
  assert.ok(src.indexOf("empty release range") < src.indexOf('summary=$(node'));
  // The bilingual copy generator receives the same real git range.
  assert.match(src, /copy_generator=\$notes_dir\/release-copy\.mjs/);
  assert.match(src, /node "\$copy_generator" --from "\$previous_tag" --to "\$revision"/);
  const notesAt = script.indexOf('release_notes=$(sh scripts/release-notes.sh');
  const finalCleanAt = script.indexOf("\nrequire_clean_tree\n", notesAt);
  const verifyAt = script.indexOf('\nverify_assets yes "$@"', notesAt);
  assert.ok(notesAt > script.indexOf('[ "$mode" = dry ] && exit 0'));
  assert.ok(finalCleanAt > notesAt, "clean/HEAD checks must follow slow copy generation");
  assert.ok(verifyAt > finalCleanAt, "asset verification must follow slow copy generation");
  assert.ok(verifyAt < script.indexOf("git tag -a"), "the exact upload set is verified before tagging");
  assert.match(script, /--notes "\$release_notes"/);
  assert.match(src, /https:\/\/duomu\.taoai\.site\/install\.sh/);
  // Generator failures must abort the release, not degrade into an empty summary.
  assert.match(src, /\|\| fail "failed to resolve the previous date release tag/);
  assert.match(src, /\|\| fail "failed to generate bilingual release copy/);
  assert.match(src, /fail "release copy generator is missing/);

  const syntax = spawnSync("sh", ["-n", releaseSh], { encoding: "utf8" });
  assert.equal(syntax.status, 0, syntax.stderr);
});

test("release.sh --publish composes summary before install notes via the real generator", (t) => {
  const fx = setupReleasePublish(t);
  const result = spawnSync("sh", ["scripts/release.sh", fx.version, "--publish"], {
    cwd: fx.repo,
    env: fx.env,
    encoding: "utf8",
  });
  assert.equal(result.status, 0, result.stderr);
  assert.ok(fs.existsSync(fx.ghLog), "gh release create must run");
  const args = fs.readFileSync(fx.ghLog, "utf8").split("\0").filter(Boolean);
  assert.equal(args[0], "release");
  assert.equal(args[1], "create");
  assert.equal(args[2], fx.version);
  const notesIndex = args.indexOf("--notes");
  assert.notEqual(notesIndex, -1);
  const notes = args[notesIndex + 1];

  assert.ok(notes.indexOf("## 新功能") < notes.indexOf("## 修复"));
  assert.ok(notes.indexOf("## 修复") < notes.indexOf("https://duomu.taoai.site/install.sh"));
  assert.match(notes, /shell feature two/);
  assert.match(notes, /shell fix two/);
  assert.doesNotMatch(notes, /shell feature one/);
  assert.doesNotMatch(notes, /shell fix one/);
  assert.match(notes, /安装：/);
  // The current tag must have been created and pushed.
  assert.equal(git(["rev-parse", "--verify", `${fx.version}^{commit}`], fx.repo).trim(), fx.revision);
});

test("release.sh --publish resolves a previous tag that only exists on origin", (t) => {
  const fx = setupReleasePublish(t);
  git(["push", "-q", "origin", "HEAD~1:refs/tags/v2026.1210.10"], fx.repo);
  git(["tag", "-d", "v2026.1210.10"], fx.repo);
  const result = spawnSync("sh", ["scripts/release.sh", fx.version, "--publish"], {
    cwd: fx.repo,
    env: fx.env,
    encoding: "utf8",
  });
  assert.equal(result.status, 0, result.stderr);
  const args = fs.readFileSync(fx.ghLog, "utf8").split("\0").filter(Boolean);
  const notes = args[args.indexOf("--notes") + 1];
  assert.match(notes, /shell fix two/);
  assert.doesNotMatch(notes, /shell feature two/);
  assert.equal(git(["rev-parse", "v2026.1210.10^{commit}"], fx.repo).trim(), git(["rev-parse", "HEAD~1"], fx.repo).trim());
});

test("release.sh --publish fails instead of publishing when no previous tag exists", (t) => {
  const fx = setupReleasePublish(t, { withDateTags: false });
  const result = spawnSync("sh", ["scripts/release.sh", fx.version, "--publish"], {
    cwd: fx.repo,
    env: fx.env,
    encoding: "utf8",
  });
  assert.notEqual(result.status, 0);
  assert.match(result.stderr, /previous date release tag|resolve the previous/);
  assert.equal(fs.existsSync(fx.ghLog), false, "gh must not run when notes resolution fails");
});

test("release.sh --publish fails instead of publishing when the generator is missing", (t) => {
  const fx = setupReleasePublish(t, { withGenerator: false });
  const result = spawnSync("sh", ["scripts/release.sh", fx.version, "--publish"], {
    cwd: fx.repo,
    env: fx.env,
    encoding: "utf8",
  });
  assert.notEqual(result.status, 0);
  assert.match(result.stderr, /release notes generator is missing/);
  assert.equal(fs.existsSync(fx.ghLog), false, "gh must not run without the notes generator");
});

test("release.sh --publish completes a shallow clone before generating notes", (t) => {
  const fx = setupReleasePublish(t);
  const branch = git(["symbolic-ref", "--short", "HEAD"], fx.repo).trim();
  git(["push", "-q", fx.origin, `HEAD:refs/heads/${branch}`], fx.repo);
  git(["push", "-q", fx.origin, "--tags"], fx.repo);

  const shallow = path.join(fx.root, "shallow-clone");
  git(["clone", "--depth=1", "-q", `file://${fx.origin}`, shallow]);
  git(["config", "user.email", "test@example.com"], shallow);
  git(["config", "user.name", "Test"], shallow);
  assert.equal(git(["rev-parse", "--is-shallow-repository"], shallow).trim(), "true");
  // dist/ is gitignored, so a fresh clone never carries the verified assets.
  fs.cpSync(path.join(fx.repo, "dist"), path.join(shallow, "dist"), { recursive: true });

  const result = spawnSync("sh", ["scripts/release.sh", fx.version, "--publish"], {
    cwd: shallow,
    env: fx.env,
    encoding: "utf8",
  });
  assert.equal(result.status, 0, result.stderr);
  assert.equal(
    git(["rev-parse", "--is-shallow-repository"], shallow).trim(),
    "false",
    "the release clone must hold full history when notes are generated",
  );

  const args = fs.readFileSync(fx.ghLog, "utf8").split("\0").filter(Boolean);
  const notes = args[args.indexOf("--notes") + 1];
  // These entries live behind the shallow boundary and only appear after unshallow.
  assert.match(notes, /shell feature two/);
  assert.match(notes, /shell fix two/);
  assert.match(notes, /安装：/);
});

test("release.sh --publish aborts when a shallow clone cannot be completed", (t) => {
  const fx = setupReleasePublish(t);
  const branch = git(["symbolic-ref", "--short", "HEAD"], fx.repo).trim();
  git(["push", "-q", fx.origin, `HEAD:refs/heads/${branch}`], fx.repo);
  git(["push", "-q", fx.origin, "--tags"], fx.repo);

  const shallow = path.join(fx.root, "shallow-broken");
  git(["clone", "--depth=1", "-q", `file://${fx.origin}`, shallow]);
  fs.cpSync(path.join(fx.repo, "dist"), path.join(shallow, "dist"), { recursive: true });

  // A git wrapper passes every call through but rejects --unshallow, modeling
  // a network/permission failure while history completion is the only blocker.
  const realGit = spawnSync("sh", ["-c", "command -v git"], { encoding: "utf8" }).stdout.trim();
  assert.ok(realGit);
  const wrapperDir = path.join(fx.root, "git-bin");
  fs.mkdirSync(wrapperDir, { recursive: true });
  const wrapper = path.join(wrapperDir, "git");
  fs.writeFileSync(
    wrapper,
    `#!/bin/sh
for arg in "$@"; do
  if [ "$arg" = "--unshallow" ]; then
    echo "fatal: simulated unshallow failure" >&2
    exit 1
  fi
done
exec "${realGit}" "$@"
`,
  );
  fs.chmodSync(wrapper, 0o755);

  const result = spawnSync("sh", ["scripts/release.sh", fx.version, "--publish"], {
    cwd: shallow,
    env: { ...fx.env, PATH: `${wrapperDir}:${fx.env.PATH}` },
    encoding: "utf8",
  });
  assert.notEqual(result.status, 0);
  assert.match(result.stderr, /shallow clone could not be completed/);
  assert.equal(git(["rev-parse", "--is-shallow-repository"], shallow).trim(), "true");
  assert.equal(fs.existsSync(fx.ghLog), false, "gh must not run while the range is truncated");
});

test("release.sh --publish aborts an empty range where the previous tag sits on HEAD", (t) => {
  const fx = setupReleasePublish(t);
  // Force the previous date tag onto the release revision: the ancestor gate
  // passes (A==B), but the peeled-tag equality gate must catch the empty range.
  git(["tag", "-f", "v2026.1210.10", fx.revision], fx.repo);
  assert.equal(
    git(["rev-parse", "v2026.1210.10^{commit}"], fx.repo).trim(),
    fx.revision,
  );

  const result = spawnSync("sh", ["scripts/release.sh", fx.version, "--publish"], {
    cwd: fx.repo,
    env: fx.env,
    encoding: "utf8",
  });
  assert.notEqual(result.status, 0);
  assert.match(result.stderr, /empty release range/);
  assert.equal(fs.existsSync(fx.ghLog), false, "gh must not run for an empty range");
  assert.throws(
    () => git(["rev-parse", "--verify", `${fx.version}^{commit}`], fx.repo),
    "the release tag must not be created for an empty range",
  );
});
