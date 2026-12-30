#!/usr/bin/env node
import { spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import { createReadStream, existsSync, readFileSync } from "node:fs";
import { parseArgs } from "node:util";
import { setTimeout as delay } from "node:timers/promises";

import { PENDING_MARKER } from "./release-copy.mjs";
import { isDateReleaseTag } from "./release-notes.mjs";
import { nextReleaseTag } from "./release-version.mjs";

const assets = [
  "duomu-darwin-amd64", "duomu-darwin-arm64", "duomu-linux-amd64",
  "duomu-linux-arm64",
  "collie-darwin-amd64", "collie-darwin-arm64", "collie-linux-amd64",
  "collie-linux-arm64",
  "LICENSE", "checksums.txt",
];
const manifest = assets.at(-1);
const repo = process.env.DUOMU_RELEASE_REPO || process.env.COLLIE_RELEASE_REPO || process.env.GITHUB_REPOSITORY;
const releaseFields = `{tag_name,draft,prerelease,unfinished:(.body // "" | startswith("<!-- duomu-release:ci-install-only -->") or startswith(${JSON.stringify(PENDING_MARKER)})),` +
  'assets:[.assets[] | ' +
  `select(.name as $name | ${JSON.stringify(assets)} | index($name) != null) | {id,name,state,size,digest}]}`;

function command(program, args, { absent404 = false, write = false, timeout = 180_000 } = {}) {
  const result = spawnSync(program, args, {
    encoding: "utf8", timeout,
    stdio: write ? ["ignore", "ignore", "inherit"] : "pipe",
  });
  if (result.error) throw result.error;
  if (result.status === 0) return result.stdout;
  if (absent404 && /^HTTP\/\S+ 404\b/.test(result.stdout)) return null;
  throw new Error(`${program} ${args.slice(0, 2).join(" ")}: ${result.stderr?.trim() || result.signal || result.status}`);
}

function release(tag) {
  const output = command("gh", ["api", "--include", `repos/${repo}/releases/tags/${tag}`, "--jq", releaseFields],
    { absent404: true });
  if (output === null) {
    // The tag endpoint can omit drafts. List including drafts with the write token.
    // Filter each page in gh so neither gh nor Node accumulates release history.
    const filter = `.[] | select(.tag_name == ${JSON.stringify(tag)}) | ${releaseFields}`;
    const match = command("gh", ["api", "--paginate", `repos/${repo}/releases?per_page=100`, "--jq", filter]).trim();
    return match ? JSON.parse(match) : null;
  }
  return JSON.parse(output.slice(output.match(/\r?\n\r?\n/).index).trim());
}

function assetReady(asset, digest) {
  return !!asset && asset.state === "uploaded" && asset.size > 0 && (!digest || asset.digest === digest);
}

function uploaded(item, hashes) {
  return !!item && assets.every(name => item.assets.some(a => a.name === name && assetReady(a, hashes?.get(name))));
}

function complete(item, hashes) {
  return uploaded(item, hashes) && !item.draft && !item.prerelease;
}

function select(revision) {
  const refs = new Map();
  const remote = command("git", ["ls-remote", "--tags", "origin", "refs/tags/v????.????.*"]);
  for (const line of remote.trim().split("\n").filter(Boolean)) {
    const [sha, ref] = line.split("\t");
    const [tag, peeled] = ref.slice("refs/tags/".length).split("^{}");
    if (isDateReleaseTag(tag) && (peeled !== undefined || !refs.has(tag))) refs.set(tag, sha);
  }
  const matching = [...refs].filter(([, sha]) => sha === revision).map(([tag]) => tag);
  const candidates = matching.map(tag => ({ tag, item: release(tag) }));
  const done = candidates.find(({ item }) => complete(item));
  if (done) return { ...done, done: true };
  if (candidates.length > 1) throw new Error(`multiple unfinished tags for this commit: ${matching.join(", ")}`);
  if (candidates.length === 1) return candidates[0];

  return { tag: nextReleaseTag(refs.keys()) };
}

async function digest(name) {
  const hash = createHash("sha256");
  for await (const chunk of createReadStream(`dist/${name}`)) hash.update(chunk);
  return "sha256:" + hash.digest("hex");
}

// gh uploads the files of one call concurrently and fails if any of them fails.
function upload(tag, names) {
  command("gh", ["release", "upload", tag, ...names.map(name => `dist/${name}`), "--repo", repo],
    { write: true, timeout: 600_000 });
}

function remove(asset) {
  command("gh", ["api", "--method", "DELETE", `repos/${repo}/releases/assets/${asset.id}`], { write: true });
}

function readNotes(file) {
  const notes = readFileSync(file, "utf8").trim();
  if (!notes) throw new Error("release notes are empty");
  return notes;
}

// The copy is written while the release is built and uploaded, and FILE.done
// tells that its writer has ended. Commit titles stand in until then. Notes take
// 12 to 31 seconds and start well before the uploads, so only a stalled request
// (40 seconds at most) needs the extra wait.
async function finalNotes(file, waitSeconds) {
  const deadline = Date.now() + waitSeconds * 1000;
  while (readNotes(file).startsWith(PENDING_MARKER) && !existsSync(`${file}.done`) && Date.now() < deadline) await delay(500);
  return readNotes(file);
}

async function publish(tag, revision, notesFile, notesWait) {
  const current = select(revision);
  if (current.done && current.tag !== tag) return;
  if (current.tag !== tag) throw new Error(`remote selected ${current.tag}; rerun to build that version`);

  // Push without force. The remote rejects a conflicting tag even after selection.
  const ref = `refs/tags/${tag}`;
  const refs = command("git", ["ls-remote", "--tags", "origin", ref, ref + "^{}"]).trim().split("\n").filter(Boolean);
  if (refs.length) {
    const peeled = refs.find(line => line.endsWith("^{}")) ?? refs[0];
    if (peeled.split("\t")[0] !== revision) throw new Error(`${tag} now points to another commit`);
  } else {
    command("git", ["tag", "-a", tag, revision, "-m", `Duomu ${tag}`]);
    command("git", ["push", "origin", ref]);
  }

  const hashes = new Map();
  for (const name of assets) hashes.set(name, await digest(name));

  // Re-read after an ambiguous create, upload, or publish response. A rerun
  // uses the same tag and keeps the assets already uploaded by this build.
  for (let attempt = 1; attempt <= 3; attempt++) {
    try {
      let item = release(tag);
      if (complete(item, hashes)) return;
      // A complete manual release can have different signed bytes. Only repair
      // a complete release when its manifest identifies this candidate.
      if (complete(item) && item.assets.find(asset => asset.name === manifest).digest !== hashes.get(manifest)) return;
      if (!item) {
        command("gh", ["release", "create", tag, "--draft", "--verify-tag", "--repo", repo,
          "--title", `Duomu ${tag}`, "--notes", readNotes(notesFile)], { write: true });
        item = release(tag);
        if (!item) throw new Error("draft is not visible yet");
      }
      if (item.prerelease) throw new Error(`refusing to replace prerelease ${tag}`);
      const present = new Map(item.assets.map(asset => [asset.name, asset]));
      const needsUpload = name => !assetReady(present.get(name), hashes.get(name));
      // Remove the manifest before repair so an interrupted published repair
      // cannot look complete. Restore it after all payloads match this build.
      if (assets.some(needsUpload)) {
        if (present.has(manifest)) remove(present.get(manifest));
        const payloads = assets.slice(0, -1).filter(needsUpload);
        for (const name of payloads) if (present.has(name)) remove(present.get(name));
        if (payloads.length) upload(tag, payloads);
        upload(tag, [manifest]);
      }
      if (item.draft) {
        if (!uploaded(release(tag), hashes)) throw new Error(`draft ${tag} assets do not match the candidate`);
        const args = ["release", "edit", tag, "--draft=false", "--verify-tag", "--repo", repo];
        // A draft from an earlier attempt may hold better notes than this one has.
        if (item.unfinished) args.push("--notes", await finalNotes(notesFile, notesWait));
        command("gh", args, { write: true });
      }
      if (!complete(release(tag), hashes)) throw new Error(`release ${tag} assets do not match the candidate`);
      return;
    } catch (error) {
      if (attempt === 3) throw error;
      console.error(`retrying ${tag}: ${error.message}`);
      await delay(1000);
    }
  }
}

async function main() {
  const { values } = parseArgs({ options: {
    revision: { type: "string" },
    publish: { type: "string" },
    "notes-file": { type: "string" },
    "notes-wait": { type: "string", default: "30" },
    help: { type: "boolean", short: "h" },
  } });
  if (values.help) {
    console.log("usage: node scripts/release-ci.mjs --revision SHA [--publish VERSION --notes-file FILE [--notes-wait SECONDS]]");
    return;
  }
  if (!repo || !/^[0-9a-f]{40}$/.test(values.revision || "")) throw new Error("repository and full commit SHA required");
  if (values.publish) {
    if (!isDateReleaseTag(values.publish) || !values["notes-file"] || !/^\d+$/.test(values["notes-wait"])) {
      throw new Error("valid version, notes file and wait required");
    }
    await publish(values.publish, values.revision, values["notes-file"], Number(values["notes-wait"]));
  } else {
    const result = select(values.revision);
    if (!result.done) console.log(result.tag);
  }
}

main().catch(error => {
  console.error(`release-ci: ${error.message}`);
  process.exitCode = 1;
});
