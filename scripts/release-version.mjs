#!/usr/bin/env node
// Date-based release versions always use Beijing time, regardless of the
// runner's timezone. The sequence belongs to that Beijing date.
import { parseArgs } from "node:util";

import { isDateReleaseTag, isMainEntry } from "./release-notes.mjs";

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

function main() {
  const { values } = parseArgs({ options: {
    day: { type: "boolean" },
    help: { type: "boolean", short: "h" },
  } });
  if (values.help) {
    console.log("usage: node scripts/release-version.mjs --day");
    return 0;
  }
  if (!values.day) {
    console.error("release-version: --day is required");
    return 2;
  }
  process.stdout.write(`${releaseDay()}\n`);
  return 0;
}

if (isMainEntry(process.argv[1], import.meta.url)) {
  try {
    process.exitCode = main();
  } catch (error) {
    console.error(`release-version: ${error.message}`);
    process.exitCode = 1;
  }
}
