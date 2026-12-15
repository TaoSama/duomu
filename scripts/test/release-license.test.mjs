import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { execFileSync, spawnSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';

const repoRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..');
const releaseScriptSrc = path.join(repoRoot, 'scripts/release.sh');
const releaseNotesSrc = path.join(repoRoot, 'scripts/release-notes.mjs');
const releaseCopySrc = path.join(repoRoot, 'scripts/release-copy.mjs');
const rootLicenseSrc = path.join(repoRoot, 'LICENSE');

const DEFAULT_CODESIGN_ID = 'io.github.taosama.collie';
const DEFAULT_CODESIGN_CERT = 'Collie Code Signing';
const DEFAULT_CODESIGN_SHA1 = '32e2de5b44691296a57169e4e94f319cc616c9cc';

function writeExec(filePath, content) {
  fs.writeFileSync(filePath, content, { mode: 0o755 });
}

test('release.sh stages MIT LICENSE in --dry and verifies/uploads it on --publish', (t) => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'collie-release-license-'));
  t.after(() => fs.rmSync(root, { recursive: true, force: true }));

  const repo = path.join(root, 'repo');
  const originBare = path.join(root, 'origin.git');
  const binDir = path.join(root, 'bin');
  const ghLog = path.join(root, 'gh.log');
  fs.mkdirSync(path.join(repo, 'scripts'), { recursive: true });
  fs.mkdirSync(binDir, { recursive: true });
  fs.copyFileSync(releaseScriptSrc, path.join(repo, 'scripts/release.sh'));
  fs.copyFileSync(path.join(repoRoot, "scripts/release-verify.sh"), path.join(repo, "scripts/release-verify.sh"));
  fs.copyFileSync(path.join(repoRoot, "scripts/release-notes.sh"), path.join(repo, "scripts/release-notes.sh"));
  fs.copyFileSync(releaseNotesSrc, path.join(repo, 'scripts/release-notes.mjs'));
  fs.copyFileSync(releaseCopySrc, path.join(repo, 'scripts/release-copy.mjs'));
  fs.chmodSync(path.join(repo, 'scripts/release.sh'), 0o755);
  fs.copyFileSync(rootLicenseSrc, path.join(repo, 'LICENSE'));
  fs.writeFileSync(path.join(repo, '.gitignore'), 'dist/\n');

  execFileSync('git', ['init', '--bare', '-q', originBare]);
  execFileSync('git', ['init', '-q'], { cwd: repo });
  execFileSync('git', ['config', 'user.email', 'test@example.com'], { cwd: repo });
  execFileSync('git', ['config', 'user.name', 'Test'], { cwd: repo });
  execFileSync('git', ['remote', 'add', 'origin', originBare], { cwd: repo });
  execFileSync('git', ['add', '.gitignore', 'LICENSE', 'scripts/release.sh', 'scripts/release-notes.mjs', 'scripts/release-copy.mjs', 'scripts/release-notes.sh', 'scripts/release-verify.sh'], { cwd: repo });
  execFileSync('git', ['commit', '-q', '-m', 'init'], { cwd: repo });
  execFileSync('git', ['tag', 'v2026.1208.14'], { cwd: repo });
  // A non-feat/fix commit keeps the previous-tag..HEAD range non-empty (the
  // empty-range guard passes) while release-copy collects zero entries and
  // never invokes Claude, preserving this test's LICENSE-only focus.
  fs.writeFileSync(path.join(repo, 'chore.txt'), 'housekeeping\n');
  execFileSync('git', ['add', 'chore.txt'], { cwd: repo });
  execFileSync('git', ['commit', '-q', '-m', 'chore: housekeeping'], { cwd: repo });
  const rev = execFileSync('git', ['rev-parse', 'HEAD'], { cwd: repo, encoding: 'utf8' }).trim();

  // Stub macOS uname + codesign so --publish passes verify_darwin_codesign and
  // reaches the dist/LICENSE check and gh release upload path on any host OS.
  writeExec(path.join(binDir, 'uname'), '#!/bin/sh\necho Darwin\n');
  writeExec(path.join(binDir, 'codesign'), `#!/bin/sh
case "$1" in
  --verify)
    exit 0
    ;;
  -dvv)
    printf 'Identifier=%s\\nAuthority=%s\\n' ${JSON.stringify(DEFAULT_CODESIGN_ID)} ${JSON.stringify(DEFAULT_CODESIGN_CERT)} >&2
    exit 0
    ;;
  -dr)
    printf 'designated => identifier "%s" and certificate leaf = H"%s"\\n' ${JSON.stringify(DEFAULT_CODESIGN_ID)} ${JSON.stringify(DEFAULT_CODESIGN_SHA1)}
    exit 0
    ;;
esac
exit 1
`);
  writeExec(path.join(binDir, 'go'), `#!/bin/sh
if [ "$1" = build ]; then
  while [ $# -gt 0 ]; do
    [ "$1" = -o ] && { out=$2; shift 2; continue; }
    shift
  done
  printf '%s\\n' "bin:$GOOS/$GOARCH" > "$out"
  exit 0
fi
if [ "$1" = version ] && [ "$2" = -m ]; then
  line=$(cat "$3")
  target=\${line#bin:}
  printf '\tbuild\tvcs.revision=%s\\n\tbuild\tvcs.modified=false\\n\tbuild\tGOOS=%s\\n\tbuild\tGOARCH=%s\\n' ${JSON.stringify(rev)} "\${target%/*}" "\${target#*/}"
  exit 0
fi
exec /usr/bin/env go "$@"
`);
  writeExec(path.join(binDir, 'gh'), `#!/bin/sh
: > ${JSON.stringify(ghLog)}
for arg in "$@"; do
  printf '%s\\n' "$arg" >> ${JSON.stringify(ghLog)}
done
`);
  // This fixture has an empty previous-tag..HEAD range, so release-copy must
  // never invoke Claude; a failing stub guards against a real model call.
  const claudeStub = path.join(binDir, 'claude');
  writeExec(claudeStub, `#!/bin/sh
echo 'claude must not be invoked for an empty release range' >&2
exit 9
`);

  const env = {
    ...process.env,
    PATH: `${binDir}:${process.env.PATH}`,
    COLLIE_RELEASE_CLAUDE_BIN: claudeStub,
  };
  delete env.COLLIE_RELEASE_REPO;
  delete env.COLLIE_DARWIN_CODESIGN_REQUIRED;
  delete env.COLLIE_DARWIN_CODESIGN_OP_VAULT;
  delete env.COLLIE_DARWIN_CODESIGN_OP_ITEM;
  delete env.COLLIE_DARWIN_CODESIGN_P12;
  delete env.COLLIE_DARWIN_CODESIGN_P12_PASSWORD_FILE;

  const dry = spawnSync('sh', ['scripts/release.sh', 'v2026.1208.15', '--dry'], { cwd: repo, env, encoding: 'utf8' });
  assert.equal(dry.status, 0, dry.stderr);
  const rootLicense = fs.readFileSync(rootLicenseSrc, 'utf8');
  assert.equal(fs.readFileSync(path.join(repo, 'dist/LICENSE'), 'utf8'), rootLicense);
  assert.match(rootLicense, /Copyright \(c\) 2026 lihuanyu0w0/);
  assert.match(rootLicense, /Copyright \(c\) 2026 TaoSama/);
  const checksums = fs.readFileSync(path.join(repo, 'dist/checksums.txt'), 'utf8');
  assert.doesNotMatch(checksums, /LICENSE/, 'checksums.txt keeps only platform binaries');

  // 1. Tampered dist/LICENSE must pass codesign verification and fail specifically on the LICENSE check.
  fs.writeFileSync(path.join(repo, 'dist/LICENSE'), 'tampered\n');
  const tamperedPub = spawnSync('sh', ['scripts/release.sh', 'v2026.1208.15', '--publish'], { cwd: repo, env, encoding: 'utf8' });
  assert.notEqual(tamperedPub.status, 0);
  assert.match(tamperedPub.stderr, /dist\/LICENSE is missing or does not match LICENSE/);
  assert.equal(fs.existsSync(ghLog), false, 'gh must not run when dist/LICENSE is tampered');

  // 2. Missing dist/LICENSE must fail with the same LICENSE-specific error.
  fs.rmSync(path.join(repo, 'dist/LICENSE'));
  const missingPub = spawnSync('sh', ['scripts/release.sh', 'v2026.1208.15', '--publish'], { cwd: repo, env, encoding: 'utf8' });
  assert.notEqual(missingPub.status, 0);
  assert.match(missingPub.stderr, /dist\/LICENSE is missing or does not match LICENSE/);
  assert.equal(fs.existsSync(ghLog), false, 'gh must not run when dist/LICENSE is missing');

  // 3. Restored dist/LICENSE passes --publish and uploads all 8 binaries (4 duomu-* + 4 collie-*) + LICENSE + checksums.txt.
  fs.copyFileSync(rootLicenseSrc, path.join(repo, 'dist/LICENSE'));
  const okPub = spawnSync('sh', ['scripts/release.sh', 'v2026.1208.15', '--publish'], { cwd: repo, env, encoding: 'utf8' });
  assert.equal(okPub.status, 0, okPub.stderr);
  assert.equal(fs.existsSync(ghLog), true, 'gh release create must be invoked');
  const ghArgs = fs.readFileSync(ghLog, 'utf8').trimEnd().split('\n');
  assert.deepEqual(ghArgs.slice(0, 17), [
    'release',
    'create',
    'v2026.1208.15',
    'duomu-darwin-amd64',
    'duomu-darwin-arm64',
    'duomu-linux-amd64',
    'duomu-linux-arm64',
    'collie-darwin-amd64',
    'collie-darwin-arm64',
    'collie-linux-amd64',
    'collie-linux-arm64',
    'LICENSE',
    'checksums.txt',
    '--repo',
    'TaoSama/duomu',
    '--verify-tag',
    '--title',
  ]);
  assert.equal(ghArgs[17], 'Duomu v2026.1208.15');
  assert.equal(ghArgs[18], '--notes');
  assert.match(ghArgs[19], /https:\/\/duomu\.taoai\.site\/install\.sh/);
});
