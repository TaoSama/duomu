import test from 'node:test';
import assert from 'node:assert/strict';
import crypto from 'node:crypto';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { execFileSync, spawn, spawnSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';

const repoRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..');
const releaseScriptSrc = path.join(repoRoot, 'scripts/release.sh');
const deploySkillSrc = path.join(repoRoot, '.claude/skills/duomu-deploy/SKILL.md');
const DEFAULT_LEAF_SHA1 = '32e2de5b44691296a57169e4e94f319cc616c9cc';

function writeExec(filePath, content) {
  fs.writeFileSync(filePath, content, { mode: 0o755 });
}

function sha256File(filePath) {
  return crypto.createHash('sha256').update(fs.readFileSync(filePath)).digest('hex');
}

function cleanBaseEnv(extra) {
  const env = {};
  for (const [k, v] of Object.entries(process.env)) {
    if (k.startsWith('COLLIE_DARWIN_CODESIGN_') || k.startsWith('DUOMU_DARWIN_CODESIGN_')) continue;
    env[k] = v;
  }
  return { ...env, ...extra };
}

function listAllFilesRecursive(dir) {
  const out = [];
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    const p = path.join(dir, entry.name);
    if (entry.isDirectory()) out.push(...listAllFilesRecursive(p));
    else out.push(p);
  }
  return out;
}

function setupFixture(t, opts = {}) {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'collie-release-test-'));
  t.after(() => fs.rmSync(root, { recursive: true, force: true }));

  const repo = path.join(root, 'repo');
  const binDir = path.join(root, 'bin');
  const logFile = path.join(root, 'calls.log');
  const secStdinLog = path.join(root, 'security-stdin.log');
  const secCountsLog = path.join(root, 'security-cmd-counts.log');
  const tmpDir = path.join(root, 'tmp');
  const realHome = path.join(root, 'real-home');
  const blockReady = path.join(root, 'blocked.ready');
  const blockChildPid = path.join(root, 'blocked.pid');
  fs.mkdirSync(path.join(repo, 'scripts'), { recursive: true });
  fs.mkdirSync(binDir, { recursive: true });
  fs.mkdirSync(tmpDir, { recursive: true });
  fs.mkdirSync(realHome, { recursive: true });
  fs.copyFileSync(releaseScriptSrc, path.join(repo, 'scripts/release.sh'));
  fs.copyFileSync(path.join(repoRoot, "scripts/release-verify.sh"), path.join(repo, "scripts/release-verify.sh"));
  fs.chmodSync(path.join(repo, 'scripts/release.sh'), 0o755);
  fs.writeFileSync(path.join(repo, '.gitignore'), 'dist/\n');

  execFileSync('git', ['init', '-q'], { cwd: repo });
  execFileSync('git', ['config', 'user.email', 'test@example.com'], { cwd: repo });
  execFileSync('git', ['config', 'user.name', 'Test'], { cwd: repo });
  execFileSync('git', ['add', '.gitignore', 'scripts/release.sh', 'scripts/release-verify.sh'], { cwd: repo });
  execFileSync('git', ['commit', '-q', '-m', 'init'], { cwd: repo });
  const rev = execFileSync('git', ['rev-parse', 'HEAD'], { cwd: repo, encoding: 'utf8' }).trim();

  const unameOS = opts.unameOS ?? 'Darwin';
  writeExec(path.join(binDir, 'uname'), `#!/bin/sh
if [ "\${1:-}" = "-s" ]; then
  printf '%s\\n' ${JSON.stringify(unameOS)}
  exit 0
fi
exec /usr/bin/uname "$@"
`);

  // Support macOS `ls -ldLeq` on Linux test hosts and model Apple ls.c's acl_get_link_np:
  // when invoked on a symlink path directly, ACL lines are only shown for non-symlink paths.
  const lsAclMode = opts.lsAclMode ?? '';
  const lsAclTarget = opts.lsAclTarget ?? '';
  writeExec(path.join(binDir, 'ls'), `#!/bin/sh
if [ "\${1:-}" = "-ldLeq" ]; then
  shift
  [ "\${1:-}" = "--" ] && shift
  target=$1
  if [ -n ${JSON.stringify(lsAclMode)} ] && [ ! -L "$target" ] && { [ -z ${JSON.stringify(lsAclTarget)} ] || [ "$(basename "$target")" = ${JSON.stringify(lsAclTarget)} ]; }; then
    case ${JSON.stringify(lsAclMode)} in
      plus-acl)
        printf '%s\\n' "-rw-------+ 1 owner group 12 Dec  7 17:00 $target"
        printf '%s\\n' " 0: group:everyone allow read"
        exit 0
        ;;
      xattr-and-acl)
        printf '%s\\n' "-rw-------@ 1 owner group 12 Dec  7 17:00 $target"
        printf '%s\\n' " 0: group:everyone allow read"
        exit 0
        ;;
      xattr-only)
        printf '%s\\n' "-rw-------@ 1 owner group 12 Dec  7 17:00 $target"
        exit 0
        ;;
    esac
  fi
  if [ ${JSON.stringify(process.platform)} = "darwin" ]; then
    exec /bin/ls -ldLeq -- "$target"
  fi
  exec /bin/ls -ldLq -- "$target"
fi
exec /bin/ls "$@"
`);

  if (opts.mkfifoMode) {
    const failOn = opts.mkfifoFailOn ?? '';
    writeExec(path.join(binDir, 'mkfifo'), `#!/bin/sh
printf 'mkfifo %s\\n' "$*" >> ${JSON.stringify(logFile)}
target=""
for arg do target=$arg; done
base=$(basename "$target")
if [ -z ${JSON.stringify(failOn)} ] || [ "$base" = ${JSON.stringify(failOn)} ]; then
  if [ ${JSON.stringify(opts.mkfifoMode)} = "fail" ]; then
    echo "simulated mkfifo failure for $base" >&2
    exit 1
  fi
  if [ ${JSON.stringify(opts.mkfifoMode)} = "regular-file" ]; then
    : > "$target"
    exit 0
  fi
fi
exec /usr/bin/mkfifo "$@"
`);
  }

  writeExec(path.join(binDir, 'openssl'), `#!/bin/sh
if [ "\${1:-}" = "rand" ]; then
  printf '0123456789abcdef0123456789abcdef\\n'
  exit 0
fi
exit 1
`);

  writeExec(path.join(binDir, 'shasum'), `#!/bin/sh
shift 2
node -e '
  const fs = require("fs"), crypto = require("crypto");
  for (const f of process.argv.slice(1)) {
    const h = crypto.createHash("sha256").update(fs.readFileSync(f)).digest("hex");
    process.stdout.write(h + "  " + f + "\\n");
  }
' "$@"
`);

  writeExec(path.join(binDir, 'go'), `#!/bin/sh
printf 'go %s\\n' "$*" >> ${JSON.stringify(logFile)}
if [ "\${1:-}" = "build" ]; then
  out=""
  while [ "$#" -gt 0 ]; do
    if [ "$1" = "-o" ]; then out=$2; shift 2; continue; fi
    shift
  done
  printf 'unsigned:%s:%s\\n' "$GOOS" "$GOARCH" > "$out"
  exit 0
fi
if [ "\${1:-}" = "version" ] && [ "\${2:-}" = "-m" ]; then
  bin=$3
  base=$(basename "$bin")
  target=\${base#collie-}
  os=\${target%-*}
  arch=\${target##*-}
  printf '\\tbuild\\tvcs.revision=%s\\n' ${JSON.stringify(rev)}
  printf '\\tbuild\\tvcs.modified=false\\n'
  printf '\\tbuild\\tGOOS=%s\\n' "$os"
  printf '\\tbuild\\tGOARCH=%s\\n' "$arch"
  exit 0
fi
exit 1
`);

  const opPassword = opts.opPassword ?? 'SENTINEL_P12_SECRET_XYZ';
  writeExec(path.join(binDir, 'op'), `#!/bin/sh
printf 'op %s\\n' "$*" >> ${JSON.stringify(logFile)}
if [ "\${1:-}" = "read" ]; then
  shift
  out=""
  ref=""
  while [ "$#" -gt 0 ]; do
    case "$1" in
      --out-file) out=$2; shift 2 ;;
      --force|-n) shift ;;
      *) ref=$1; shift ;;
    esac
  done
  if [ -n "$out" ]; then
    printf 'dummy-p12-bytes' > "$out"
    chmod 600 "$out"
    printf '%s\\n' "$out"
  else
    printf '%s' ${JSON.stringify(opPassword)}
  fi
  exit 0
fi
exit 1
`);

  const deleteMode = opts.deleteKeychainMode ?? (opts.deleteKeychainFail ? 'fail' : 'ok');
  const failPartitionList = opts.failPartitionList === true;
  writeExec(path.join(binDir, 'security'), `#!/bin/sh
printf 'security HOME=%s ARGV=%s\\n' "$HOME" "$*" >> ${JSON.stringify(logFile)}
if [ "\${1:-}" = "-i" ]; then
  # Emulate Apple security.c: each command overwrites rc, returning the last command's status.
  rc=0
  count=0
  while IFS= read -r line; do
    [ -z "$line" ] && continue
    count=$((count + 1))
    printf '%s\\n' "$line" >> ${JSON.stringify(secStdinLog)}
    rc=0
    case "$line" in
      create-keychain*)
        kc=$(printf '%s' "$line" | sed 's/.* "\\([^"]*\\)"$/\\1/')
        mkdir -p "$(dirname "$kc")"
        : > "$kc"
        ;;
      set-key-partition-list*)
        if [ ${JSON.stringify(failPartitionList ? '1' : '0')} = "1" ]; then
          echo "simulated set-key-partition-list failure" >&2
          rc=1
        fi
        ;;
    esac
  done
  printf '%s\\n' "$count" >> ${JSON.stringify(secCountsLog)}
  exit "$rc"
fi
if [ "\${1:-}" = "set-keychain-settings" ] || [ "\${1:-}" = "list-keychains" ]; then
  exit 0
fi
if [ "\${1:-}" = "delete-keychain" ]; then
  if [ ${JSON.stringify(deleteMode)} = "fail" ]; then
    echo "simulated delete-keychain failure" >&2
    exit 1
  fi
  if [ ${JSON.stringify(deleteMode)} = "block" ]; then
    printf '%s\\n' "$$" > ${JSON.stringify(blockChildPid)}
    : > ${JSON.stringify(blockReady)}
    exec sleep 30
  fi
  rm -f -- "$2"
  exit 0
fi
exit 1
`);

  const signMode = opts.signMode ?? 'ok';
  const verifyMode = opts.verifyMode ?? 'ok';
  const idOut = opts.verifyId ?? 'io.github.taosama.collie';
  const certOut = opts.verifyCert ?? 'Collie Code Signing';
  const leafOut = opts.verifyLeaf ?? DEFAULT_LEAF_SHA1;

  writeExec(path.join(binDir, 'codesign'), `#!/bin/sh
printf 'codesign HOME=%s ARGV=%s\\n' "$HOME" "$*" >> ${JSON.stringify(logFile)}
case " $* " in
  *" --sign "*)
    if [ ${JSON.stringify(signMode)} = "fail" ]; then
      echo "simulated codesign failure" >&2
      exit 1
    fi
    if [ ${JSON.stringify(signMode)} = "block" ]; then
      printf '%s\\n' "$$" > ${JSON.stringify(blockChildPid)}
      : > ${JSON.stringify(blockReady)}
      exec sleep 30
    fi
    id=""
    cert=""
    bin=""
    while [ "$#" -gt 0 ]; do
      case "$1" in
        --identifier) id=$2; shift 2 ;;
        --sign) cert=$2; shift 2 ;;
        --keychain) shift 2 ;;
        --force|--timestamp=*) shift ;;
        *) bin=$1; shift ;;
      esac
    done
    printf 'signed:%s:%s\\n' "$id" "$cert" >> "$bin"
    exit 0
    ;;
  *" --verify "*)
    if [ ${JSON.stringify(verifyMode)} = "wrong-leaf-req" ]; then
      echo "test-requirement: code failed to satisfy specified code requirement(s)" >&2
      exit 3
    fi
    req=""
    for arg do
      case "$arg" in
        -R=*) req=\${arg#-R=} ;;
      esac
    done
    want='identifier "'"${idOut}"'" and certificate leaf = H"'"${leafOut}"'"'
    if [ -n "$req" ] && [ "$req" != "$want" ]; then
      echo "test-requirement: code failed to satisfy specified code requirement(s)" >&2
      exit 3
    fi
    exit 0
    ;;
  *" -dvv "*)
    case ${JSON.stringify(verifyMode)} in
      adhoc)
        printf 'Identifier=%s\\nAuthority=%s\\nSignature=adhoc\\n' ${JSON.stringify(idOut)} ${JSON.stringify(certOut)} >&2
        ;;
      wrong-id)
        printf 'Identifier=a.out\\nAuthority=%s\\nSignature size=2113\\n' ${JSON.stringify(certOut)} >&2
        ;;
      wrong-cert)
        printf 'Identifier=%s\\nAuthority=Other Cert\\nSignature size=2113\\n' ${JSON.stringify(idOut)} >&2
        ;;
      *)
        printf 'Identifier=%s\\nAuthority=%s\\nSignature size=2113\\n' ${JSON.stringify(idOut)} ${JSON.stringify(certOut)} >&2
        ;;
    esac
    exit 0
    ;;
  *" -dr "*)
    case ${JSON.stringify(verifyMode)} in
      cdhash-dr)
        printf '# designated => cdhash H"deadbeef"\\n'
        ;;
      wrong-leaf-dr)
        printf 'designated => identifier "%s" and certificate leaf = H"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"\\n' ${JSON.stringify(idOut)}
        ;;
      trailing-dr)
        printf 'designated => identifier "%s" and certificate leaf = H"%s" or always\\n' ${JSON.stringify(idOut)} ${JSON.stringify(leafOut)}
        ;;
      *)
        printf 'designated => identifier "%s" and certificate leaf = H"%s"\\n' ${JSON.stringify(idOut)} ${JSON.stringify(leafOut)}
        ;;
    esac
    exit 0
    ;;
esac
exit 1
`);

  const buildEnv = (extraEnv = {}) =>
    cleanBaseEnv({
      PATH: `${binDir}:${process.env.PATH}`,
      HOME: realHome,
      TMPDIR: tmpDir,
      ...extraEnv,
    });

  const runRelease = (args, extraEnv = {}, shBin = 'sh', shFlags = []) =>
    spawnSync(shBin, [...shFlags, 'scripts/release.sh', ...args], {
      cwd: repo,
      encoding: 'utf8',
      env: buildEnv(extraEnv),
    });

  return {
    root,
    repo,
    binDir,
    logFile,
    secStdinLog,
    secCountsLog,
    tmpDir,
    realHome,
    blockReady,
    blockChildPid,
    rev,
    buildEnv,
    runRelease,
  };
}

test('release.sh --dry signs darwin assets in isolated HOME with single-command security -i and cleans up', (t) => {
  const fx = setupFixture(t);
  const res = fx.runRelease(['v2026.1207.1', '--dry'], {
    COLLIE_DARWIN_CODESIGN_OP_VAULT: 'TEST-VAULT',
    COLLIE_DARWIN_CODESIGN_OP_ITEM: 'Collie macOS Code Signing',
  });
  assert.equal(res.status, 0, res.stderr);

  const calls = fs.readFileSync(fx.logFile, 'utf8').trim().split('\n');
  const secCalls = calls.filter((l) => l.startsWith('security '));
  // 4 single-command `security -i` + set-keychain-settings + list-keychains + delete-keychain = 7.
  assert.equal(secCalls.length, 7);
  for (const line of secCalls) {
    assert.equal(line.includes(`HOME=${fx.realHome} `), false, `security touched real HOME: ${line}`);
    assert.equal(line.includes('SENTINEL_P12_SECRET_XYZ'), false, 'password leaked into security argv');
    assert.equal(line.includes('0123456789abcdef'), false, 'kc password leaked into security argv');
  }
  // Every `security -i` invocation must execute exactly 1 command (never batching commands).
  const counts = fs.readFileSync(fx.secCountsLog, 'utf8').trim().split('\n');
  assert.deepEqual(counts, ['1', '1', '1', '1']);

  const signCalls = calls.filter((l) => l.startsWith('codesign ') && l.includes('--force '));
  assert.equal(signCalls.length, 2);
  assert.match(signCalls[0], new RegExp(`--sign ${DEFAULT_LEAF_SHA1} --identifier io\\.github\\.taosama\\.collie dist/duomu-darwin-amd64$`));
  assert.match(signCalls[1], new RegExp(`--sign ${DEFAULT_LEAF_SHA1} --identifier io\\.github\\.taosama\\.collie dist/duomu-darwin-arm64$`));
  assert.equal(calls.some((l) => l.includes('codesign') && l.includes('-linux-')), false);

  const secStdin = fs.readFileSync(fx.secStdinLog, 'utf8');
  assert.match(secStdin, /^create-keychain -p "0123456789abcdef0123456789abcdef" /m);
  assert.match(secStdin, /^import ".*cert\.p12" -k ".*" -P "SENTINEL_P12_SECRET_XYZ"/m);

  assert.deepEqual(fs.readdirSync(fx.tmpDir), []);

  const darwinArm = path.join(fx.repo, 'dist/duomu-darwin-arm64');
  const legacyDarwinArm = path.join(fx.repo, 'dist/collie-darwin-arm64');
  assert.match(fs.readFileSync(darwinArm, 'utf8'), new RegExp(`signed:io\\.github\\.taosama\\.collie:${DEFAULT_LEAF_SHA1}`));
  assert.deepEqual(fs.readFileSync(legacyDarwinArm), fs.readFileSync(darwinArm));
  const checksums = fs.readFileSync(path.join(fx.repo, 'dist/checksums.txt'), 'utf8');
  assert.match(checksums, new RegExp(`${sha256File(darwinArm)}  duomu-darwin-arm64`));
  assert.match(checksums, new RegExp(`${sha256File(legacyDarwinArm)}  collie-darwin-arm64`));
});

test('sh -x and bash --posix -x never leak passwords (1Password or legacy env var)', (t) => {
  const sentinel = 'ULTRA_SECRET_P12_TRACE_CHECK_99';
  const fx = setupFixture(t, { opPassword: sentinel });
  const res = fx.runRelease(
    ['v2026.1207.1', '--dry'],
    {
      COLLIE_DARWIN_CODESIGN_OP_VAULT: 'TEST-VAULT',
      COLLIE_DARWIN_CODESIGN_OP_ITEM: 'Collie macOS Code Signing',
    },
    'sh',
    ['-x'],
  );
  assert.equal(res.status, 0, res.stderr);
  assert.equal(res.stdout.includes(sentinel), false, 'secret leaked to stdout');
  assert.equal(res.stderr.includes(sentinel), false, 'secret leaked to stderr under sh -x');
  assert.equal(fs.readFileSync(fx.logFile, 'utf8').includes(sentinel), false, 'secret leaked to argv');

  // Legacy plaintext env var alone (without .p12) must be rejected without tracing its value.
  for (const [shell, flags] of [
    ['sh', ['-x']],
    ['bash', ['--posix', '-x']],
  ]) {
    const legacySecret = 'LEGACY_ENV_PASSWORD_SENTINEL_77';
    const fx2 = setupFixture(t);
    const r = fx2.runRelease(
      ['v2026.1207.1', '--dry'],
      { COLLIE_DARWIN_CODESIGN_P12_PASSWORD: legacySecret },
      shell,
      flags,
    );
    assert.notEqual(r.status, 0);
    assert.match(r.stderr, /COLLIE_DARWIN_CODESIGN_P12_PASSWORD_FILE/);
    assert.equal(r.stdout.includes(legacySecret), false, `legacy secret leaked to stdout under ${shell}`);
    assert.equal(r.stderr.includes(legacySecret), false, `legacy secret leaked to stderr under ${shell}`);
    assert.equal(fs.existsSync(fx2.logFile), false);
  }
});

test('release.sh rejects group/world-readable local .p12 or password files (0644/0640)', (t) => {
  for (const [badTarget, mode] of [
    ['pass', 0o644],
    ['pass', 0o640],
    ['p12', 0o644],
  ]) {
    const fx = setupFixture(t);
    const p12File = path.join(fx.root, 'local.p12');
    const passFile = path.join(fx.root, 'local.pass');
    fs.writeFileSync(p12File, 'p12');
    fs.writeFileSync(passFile, 'secret');
    fs.chmodSync(p12File, badTarget === 'p12' ? mode : 0o600);
    fs.chmodSync(passFile, badTarget === 'pass' ? mode : 0o600);

    const res = fx.runRelease(['v2026.1207.1', '--dry'], {
      COLLIE_DARWIN_CODESIGN_P12: p12File,
      COLLIE_DARWIN_CODESIGN_P12_PASSWORD_FILE: passFile,
    });
    assert.notEqual(res.status, 0, `expected ${badTarget} mode ${mode.toString(8)} to fail`);
    assert.match(res.stderr, /chmod 600/);
    assert.equal(fs.existsSync(fx.logFile), false);
  }
});

test('release.sh rejects macOS extended ACLs (including when @ hides +) and allows xattr-only 0600 files', (t) => {
  for (const [aclMode, targetFile] of [
    ['plus-acl', 'local.pass'],
    ['plus-acl', 'local.p12'],
    ['xattr-and-acl', 'local.pass'],
    ['xattr-and-acl', 'local.p12'],
  ]) {
    const fx = setupFixture(t, { lsAclMode: aclMode, lsAclTarget: targetFile });
    const p12File = path.join(fx.root, 'local.p12');
    const passFile = path.join(fx.root, 'local.pass');
    fs.writeFileSync(p12File, 'p12');
    fs.writeFileSync(passFile, 'secret');
    fs.chmodSync(p12File, 0o600);
    fs.chmodSync(passFile, 0o600);

    const res = fx.runRelease(['v2026.1207.1', '--dry'], {
      COLLIE_DARWIN_CODESIGN_P12: p12File,
      COLLIE_DARWIN_CODESIGN_P12_PASSWORD_FILE: passFile,
    });
    assert.notEqual(res.status, 0, `expected ${aclMode} on ${targetFile} to fail`);
    assert.match(res.stderr, /extended ACL/);
    assert.equal(fs.existsSync(fx.logFile), false);
  }

  // Extended attributes alone (no ACL lines) must still be accepted.
  const fxOk = setupFixture(t, { lsAclMode: 'xattr-only' });
  const p12Ok = path.join(fxOk.root, 'local.p12');
  const passOk = path.join(fxOk.root, 'local.pass');
  fs.writeFileSync(p12Ok, 'p12');
  fs.writeFileSync(passOk, 'secret');
  fs.chmodSync(p12Ok, 0o600);
  fs.chmodSync(passOk, 0o600);
  const okRes = fxOk.runRelease(['v2026.1207.1', '--dry'], {
    COLLIE_DARWIN_CODESIGN_P12: p12Ok,
    COLLIE_DARWIN_CODESIGN_P12_PASSWORD_FILE: passOk,
  });
  assert.equal(okRes.status, 0, okRes.stderr);
});

test('release.sh resolves symlinks before checking macOS ACLs while preserving clean symlink inputs', (t) => {
  for (const [aclMode, targetFile] of [
    ['plus-acl', 'real.pass'],
    ['plus-acl', 'real.p12'],
    ['xattr-and-acl', 'real.pass'],
    ['xattr-and-acl', 'real.p12'],
  ]) {
    const fx = setupFixture(t, { lsAclMode: aclMode, lsAclTarget: targetFile });
    const subDir = path.join(fx.root, 'targets');
    fs.mkdirSync(subDir, { recursive: true });
    const realP12 = path.join(subDir, 'real.p12');
    const realPass = path.join(subDir, 'real.pass');
    fs.writeFileSync(realP12, 'p12');
    fs.writeFileSync(realPass, 'secret');
    fs.chmodSync(realP12, 0o600);
    fs.chmodSync(realPass, 0o600);

    // Relative chained symlinks to verify full target resolution before ACL inspection.
    const hopP12 = path.join(fx.root, 'hop.p12');
    const linkP12 = path.join(fx.root, 'link.p12');
    const hopPass = path.join(fx.root, 'hop.pass');
    const linkPass = path.join(fx.root, 'link.pass');
    fs.symlinkSync('targets/real.p12', hopP12);
    fs.symlinkSync('hop.p12', linkP12);
    fs.symlinkSync('targets/real.pass', hopPass);
    fs.symlinkSync('hop.pass', linkPass);

    const res = fx.runRelease(['v2026.1207.1', '--dry'], {
      COLLIE_DARWIN_CODESIGN_P12: linkP12,
      COLLIE_DARWIN_CODESIGN_P12_PASSWORD_FILE: linkPass,
    });
    assert.notEqual(res.status, 0, `expected symlink to ${aclMode} ${targetFile} to fail`);
    assert.match(res.stderr, /extended ACL/);
    assert.equal(fs.existsSync(fx.logFile), false);
  }

  // Symlinks to clean 0600 (and xattr-only) targets must remain accepted.
  const fxClean = setupFixture(t, { lsAclMode: 'xattr-only' });
  const realP12 = path.join(fxClean.root, 'clean.p12');
  const realPass = path.join(fxClean.root, 'clean.pass');
  fs.writeFileSync(realP12, 'p12');
  fs.writeFileSync(realPass, 'secret');
  fs.chmodSync(realP12, 0o600);
  fs.chmodSync(realPass, 0o600);
  const linkP12 = path.join(fxClean.root, 'clean-link.p12');
  const linkPass = path.join(fxClean.root, 'clean-link.pass');
  fs.symlinkSync('clean.p12', linkP12);
  fs.symlinkSync('clean.pass', linkPass);

  const okRes = fxClean.runRelease(['v2026.1207.1', '--dry'], {
    COLLIE_DARWIN_CODESIGN_P12: linkP12,
    COLLIE_DARWIN_CODESIGN_P12_PASSWORD_FILE: linkPass,
  });
  assert.equal(okRes.status, 0, okRes.stderr);
});

test('mkfifo failure or non-FIFO path aborts before any secret redirection under sh and bash --posix', (t) => {
  for (const [shell, flags] of [
    ['sh', []],
    ['bash', ['--posix']],
  ]) {
    for (const [fifoName, mode] of [
      ['op.fifo', 'fail'],
      ['sec.fifo', 'fail'],
      ['op.fifo', 'regular-file'],
      ['sec.fifo', 'regular-file'],
    ]) {
      const fx = setupFixture(t, { mkfifoMode: mode, mkfifoFailOn: fifoName });
      const res = fx.runRelease(
        ['v2026.1207.1', '--dry'],
        {
          COLLIE_DARWIN_CODESIGN_OP_VAULT: 'TEST-VAULT',
          COLLIE_DARWIN_CODESIGN_OP_ITEM: 'Collie macOS Code Signing',
        },
        shell,
        flags,
      );
      assert.notEqual(res.status, 0, `${shell} ${fifoName} (${mode}) must fail`);
      const calls = fs.readFileSync(fx.logFile, 'utf8');
      if (fifoName === 'op.fifo') {
        assert.equal(calls.includes('op read -n '), false, 'op read -n must not run when op.fifo creation fails');
        assert.equal(calls.includes('security '), false, 'security must not run after op.fifo failure');
      } else {
        assert.equal(calls.includes('security '), false, 'security -i must not run when sec.fifo creation fails');
      }
      assert.equal(fs.existsSync(fx.secStdinLog), false, 'no security stdin should be written');
      assert.equal(fs.existsSync(path.join(fx.repo, 'dist/checksums.txt')), false);
      assert.deepEqual(fs.readdirSync(fx.tmpDir), []);
    }
  }
});

test('release.sh fails immediately when set-key-partition-list fails (cannot be masked by later commands)', (t) => {
  const fx = setupFixture(t, { failPartitionList: true });
  const res = fx.runRelease(['v2026.1207.1', '--dry'], {
    COLLIE_DARWIN_CODESIGN_OP_VAULT: 'TEST-VAULT',
    COLLIE_DARWIN_CODESIGN_OP_ITEM: 'Collie macOS Code Signing',
  });
  assert.notEqual(res.status, 0);
  assert.match(res.stderr, /partition list/);
  const calls = fs.readFileSync(fx.logFile, 'utf8');
  assert.equal(calls.includes('codesign '), false, 'codesign should not run after partition-list failure');
  assert.equal(fs.existsSync(path.join(fx.repo, 'dist/checksums.txt')), false);
  assert.deepEqual(fs.readdirSync(fx.tmpDir), []);
});

test('release.sh propagates temporary keychain cleanup failure', (t) => {
  const fx = setupFixture(t, { deleteKeychainFail: true });
  const res = fx.runRelease(['v2026.1207.1', '--dry'], {
    COLLIE_DARWIN_CODESIGN_OP_VAULT: 'TEST-VAULT',
    COLLIE_DARWIN_CODESIGN_OP_ITEM: 'Collie macOS Code Signing',
  });
  assert.notEqual(res.status, 0);
  assert.match(res.stderr, /clean up temporary signing keychain/);
  assert.equal(fs.existsSync(path.join(fx.repo, 'dist/checksums.txt')), false);
});

for (const badMode of ['adhoc', 'wrong-id', 'wrong-cert', 'cdhash-dr', 'wrong-leaf-req', 'wrong-leaf-dr', 'trailing-dr']) {
  test(`release.sh --dry rejects invalid darwin signature (${badMode})`, (t) => {
    const fx = setupFixture(t, { verifyMode: badMode });
    const res = fx.runRelease(['v2026.1207.1', '--dry'], {
      COLLIE_DARWIN_CODESIGN_OP_VAULT: 'TEST-VAULT',
      COLLIE_DARWIN_CODESIGN_OP_ITEM: 'Collie macOS Code Signing',
    });
    assert.notEqual(res.status, 0);
    assert.equal(fs.existsSync(path.join(fx.repo, 'dist/checksums.txt')), false);
  });
}

test('release.sh --dry supports unsigned local cross-build on Linux and macOS without credentials, but --publish blocks it', (t) => {
  for (const osName of ['Linux', 'Darwin']) {
    const fx = setupFixture(t, { unameOS: osName, verifyMode: 'adhoc' });
    const dryRes = fx.runRelease(['v2026.1207.1', '--dry']);
    assert.equal(dryRes.status, 0, `${osName} unsigned --dry failed: ${dryRes.stderr}`);
    assert.match(dryRes.stderr, /not signed/);
    assert.equal(fs.existsSync(path.join(fx.repo, 'dist/checksums.txt')), true);

    const pubRes = fx.runRelease(['v2026.1207.1', '--publish']);
    assert.notEqual(pubRes.status, 0, `${osName} --publish must reject unsigned/adhoc darwin assets`);
  }
});

test('release.sh fails fast when signing is required or configured on Linux or with incomplete credentials', (t) => {
  const fxLinux = setupFixture(t, { unameOS: 'Linux' });
  const r1 = fxLinux.runRelease(['v2026.1207.1', '--dry'], { COLLIE_DARWIN_CODESIGN_REQUIRED: '1' });
  assert.notEqual(r1.status, 0);
  assert.match(r1.stderr, /requires macOS/);
  assert.equal(fs.existsSync(fxLinux.logFile), false);

  const fxPartial = setupFixture(t);
  const r2 = fxPartial.runRelease(['v2026.1207.1', '--dry'], { COLLIE_DARWIN_CODESIGN_OP_VAULT: 'ONLY-VAULT' });
  assert.notEqual(r2.status, 0);
  assert.match(r2.stderr, /credentials not configured/);
  assert.equal(fs.existsSync(fxPartial.logFile), false);

  const fxDefault = setupFixture(t);
  const r3 = fxDefault.runRelease(['v2026.1207.1']);
  assert.notEqual(r3.status, 0);
  assert.match(r3.stderr, /credentials not configured/);
  assert.equal(fs.existsSync(fxDefault.logFile), false);
});

test('release.sh respects explicit COLLIE_DARWIN_CODESIGN_* overrides and SKILL.md snippet works with local files', (t) => {
  const customLeaf = '1111111111111111111111111111111111111111';
  const fx = setupFixture(t, {
    verifyId: 'io.example.custom',
    verifyCert: 'Custom Signer',
    verifyLeaf: customLeaf,
  });
  const p12File = path.join(fx.root, 'custom.p12');
  const passFile = path.join(fx.root, 'custom.pass');
  fs.writeFileSync(p12File, 'p12');
  fs.writeFileSync(passFile, 'custom-secret');
  fs.chmodSync(p12File, 0o600);
  fs.chmodSync(passFile, 0o600);

  const skillText = fs.readFileSync(deploySkillSrc, 'utf8');
  const m = skillText.match(/^((?:DUOMU|COLLIE)_DARWIN_CODESIGN_REQUIRED=1\s+sh scripts\/release\.sh "\$V" --dry)$/m);
  assert.ok(m, 'SKILL.md must contain credential-agnostic DUOMU_DARWIN_CODESIGN_REQUIRED=1 release.sh --dry example');

  const res = spawnSync('bash', ['-eu', '-c', `V=v2026.1207.1; ${m[1]}`], {
    cwd: fx.repo,
    encoding: 'utf8',
    env: fx.buildEnv({
      COLLIE_DARWIN_CODESIGN_P12: p12File,
      COLLIE_DARWIN_CODESIGN_P12_PASSWORD_FILE: passFile,
      COLLIE_DARWIN_CODESIGN_ID: 'io.example.custom',
      COLLIE_DARWIN_CODESIGN_CERT: 'Custom Signer',
      COLLIE_DARWIN_CODESIGN_CERT_SHA1: customLeaf.toUpperCase(),
    }),
  });
  assert.equal(res.status, 0, res.stderr);
  assert.deepEqual(fs.readdirSync(fx.tmpDir), []);
});

for (const phase of ['codesign', 'delete-keychain']) {
  for (const signalTarget of ['pid', 'pgid']) {
    test(`SIGTERM to ${signalTarget} during ${phase} writes no password files, kills child, and cleans temp dir before exit`, async (t) => {
      const fx = setupFixture(
        t,
        phase === 'codesign' ? { signMode: 'block' } : { deleteKeychainMode: 'block' },
      );
      const child = spawn('sh', ['scripts/release.sh', 'v2026.1207.1', '--dry'], {
        cwd: fx.repo,
        detached: signalTarget === 'pgid',
        stdio: ['ignore', 'pipe', 'pipe'],
        env: fx.buildEnv({
          COLLIE_DARWIN_CODESIGN_OP_VAULT: 'TEST-VAULT',
          COLLIE_DARWIN_CODESIGN_OP_ITEM: 'Collie macOS Code Signing',
        }),
      });

      const deadline = Date.now() + 5000;
      while (!fs.existsSync(fx.blockReady)) {
        if (Date.now() > deadline) {
          child.kill('SIGKILL');
          assert.fail(`timed out waiting for ${phase} stub to block`);
        }
        await new Promise((r) => setTimeout(r, 25));
      }

      const blockedPid = Number(fs.readFileSync(fx.blockChildPid, 'utf8').trim());
      assert.ok(blockedPid > 0);
      // Confirm temp dir exists while active, and contains ZERO plaintext password files.
      assert.equal(fs.readdirSync(fx.tmpDir).length, 1);
      const activeFiles = listAllFilesRecursive(fx.tmpDir);
      assert.equal(
        activeFiles.some((f) => f.endsWith('.pass')),
        false,
        `unexpected plaintext password file on disk: ${activeFiles.join(', ')}`,
      );

      const exitPromise = new Promise((resolve) => child.once('exit', (code, signal) => resolve({ code, signal })));
      process.kill(signalTarget === 'pgid' ? -child.pid : child.pid, 'SIGTERM');

      const outcome = await Promise.race([
        exitPromise,
        new Promise((_, reject) => setTimeout(() => reject(new Error('release.sh did not exit after SIGTERM')), 5000)),
      ]);

      assert.notEqual(outcome.code, 0);
      assert.deepEqual(fs.readdirSync(fx.tmpDir), []);
      assert.throws(() => process.kill(blockedPid, 0));
    });
  }
}
