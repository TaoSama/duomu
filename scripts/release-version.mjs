#!/usr/bin/env node
// Date-based release versions always use Beijing time, regardless of the
// runner's timezone. The sequence belongs to that Beijing date.
import { parseArgs } from "node:util";

import { isDateReleaseTag, isMainEntry, listDateTags } from "./release-notes.mjs";

const dayFormatter = new Intl.DateTimeFormat("sv-SE", { timeZone: "Asia/Shanghai" });

export function releaseDay(now = new Date()) {
  return dayFormatter.format(now).replace(/^(\d{4})-(\d{2})-(\d{2})$/, "$1.$2$3");
}

export function nextReleaseTag(tags, now = new Date()) {
  const valid = [...tags].filter(isDateReleaseTag);
  const latestDay = valid.map(tag => tag.slice(1, 10)).sort().at(-1);
  // Never move the version date backwards when a later tag already exists.
  const day = [releaseDay(now), latestDay].filter(Boolean).sort().at(-1);
  const prefix = `v${day}.`;
  let sequence = 0;
  for (const tag of valid) {
    if (!tag.startsWith(prefix)) continue;
    sequence = Math.max(sequence, Number(tag.slice(prefix.length)));
  }
  return `${prefix}${sequence + 1}`;
}

function cliNow(value) {
  if (value === undefined) return new Date();
  const now = new Date(value);
  if (Number.isNaN(now.getTime())) throw new Error(`invalid --now: ${value}`);
  return now;
}

async function main() {
  const { values } = parseArgs({ options: {
    day: { type: "boolean" },
    next: { type: "boolean" },
    now: { type: "string" },
    help: { type: "boolean", short: "h" },
  } });
  if (values.help) {
    console.log([
      "usage:",
      "  node scripts/release-version.mjs --day [--now <ISO-8601>]",
      "  node scripts/release-version.mjs --next [--now <ISO-8601>]",
    ].join("\n"));
    return 0;
  }
  if (values.day === values.next) {
    console.error("release-version: choose exactly one of --day or --next");
    return 2;
  }
  const now = cliNow(values.now);
  if (values.day) {
    process.stdout.write(`${releaseDay(now)}\n`);
    return 0;
  }
  const tags = await listDateTags();
  process.stdout.write(`${nextReleaseTag(tags, now)}\n`);
  return 0;
}

if (isMainEntry(process.argv[1], import.meta.url)) {
  main().then(code => {
    process.exitCode = code;
  }).catch(error => {
    console.error(`release-version: ${error.message}`);
    process.exitCode = 1;
  });
}
