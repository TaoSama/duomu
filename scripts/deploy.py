"""Deploy a published Duomu desktop release through the hub."""
import argparse
import hashlib
import os
import re
import shlex
import subprocess
import sys
import tarfile
import tempfile
from pathlib import Path
from urllib.parse import urlsplit

ROOT = Path(__file__).resolve().parents[1]
REPO = "TaoSama/duomu"
ASSETS = ("duomu-linux-amd64", "duomu-linux-arm64")
STATIC = ("app.js", "app.css", "skins.css")
VERSION = re.compile(r"v\d{4}\.\d{4}\.[1-9]\d*")


def run(*args, **kwargs):
    return subprocess.run(args, cwd=ROOT, check=True, **kwargs)


def output(*args):
    return run(*args, stdout=subprocess.PIPE).stdout


def stage(version, directory):
    run("git", "fetch", "--no-tags", "origin", "refs/heads/main:refs/remotes/origin/main")
    tag = f"refs/tags/{version}"
    refs = dict(
        reversed(line.split("\t")) for line in
        output("git", "ls-remote", "--exit-code", "--tags", "origin", tag, tag + "^{}").decode().splitlines()
    )
    revision = refs.get(tag + "^{}", refs[tag])
    ancestry = subprocess.run(
        ["git", "merge-base", "--is-ancestor", revision, "origin/main"], cwd=ROOT,
    )
    if ancestry.returncode == 1:
        raise ValueError(f"tag {version} is outside origin/main")
    ancestry.check_returncode()
    release = output("gh", "release", "view", version, "--repo", REPO,
                     "--json", "isDraft,isPrerelease", "--jq", ".isDraft or .isPrerelease")
    if release.strip() != b"false":
        raise ValueError(f"{version} is not a production release")
    run("gh", "release", "download", version, "--repo", REPO, "--dir", str(directory),
        "--pattern", "duomu-linux-*", "--pattern", "checksums.txt")
    expected = {}
    for line in (directory / "checksums.txt").read_text().splitlines():
        digest, asset = line.split()
        if asset in expected or not re.fullmatch(r"[a-f0-9]{64}", digest):
            raise ValueError("invalid checksums.txt")
        expected[asset] = digest
    for asset in ASSETS:
        with (directory / asset).open("rb") as binary:
            digest = hashlib.file_digest(binary, "sha256").hexdigest()
        if digest != expected.get(asset):
            raise ValueError(f"{asset} checksum mismatch")
        metadata = output("go", "version", "-m", str(directory / asset)).decode().splitlines()
        settings = {line.strip()[6:] for line in metadata if line.strip().startswith("build\t")}
        if not {f"vcs.revision={revision}", "vcs.modified=false",
                "GOOS=linux", f"GOARCH={asset.rsplit('-', 1)[1]}"} <= settings:
            raise ValueError(f"{asset} build metadata mismatch at {revision}")
    (directory / "install.sh").write_bytes(output("git", "show", f"{revision}:docs/install.sh"))
    (directory / "static.sha256").write_text("".join(
        f"{hashlib.sha256(output('git', 'show', f'{revision}:web/{name}')).hexdigest()}  {name}\n"
        for name in STATIC
    ))
    print(f"verified {version} at {revision}", flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("version")
    parser.add_argument("--ssh", default=os.getenv("DUOMU_DEPLOY_SSH") or os.getenv("COLLIE_DEPLOY_SSH"),
                        help="OpenSSH host or alias (defaults to DUOMU_DEPLOY_SSH)")
    parser.add_argument("--hub-addr", default=os.getenv("DUOMU_DEPLOY_HUB_ADDR") or os.getenv("COLLIE_DEPLOY_HUB_ADDR"),
                        help="hub loopback listener (defaults to DUOMU_DEPLOY_HUB_ADDR)")
    parser.add_argument("--url", default=os.getenv("DUOMU_DEPLOY_URL") or os.getenv("COLLIE_DEPLOY_URL"),
                        help="public HTTPS origin (defaults to DUOMU_DEPLOY_URL)")
    parser.add_argument("--dry-run", action="store_true", help="check readiness without restarting or updating")
    args = parser.parse_args()
    if not (args.ssh and args.hub_addr and args.url):
        parser.error("configure the hub SSH alias, loopback address and public origin")
    if not VERSION.fullmatch(args.version):
        parser.error("expected a version like v2026.1212.1")
    if not re.fullmatch(r"(127\.0\.0\.1|localhost|\[::1\]):[0-9]{1,5}", args.hub_addr):
        parser.error("--hub-addr must name the hub loopback listener")
    url = urlsplit(args.url)
    if url.scheme != "https" or not url.hostname or url.username or url.path not in ("", "/") or url.query or url.fragment:
        parser.error("--url must be the public HTTPS origin")

    with tempfile.TemporaryDirectory(prefix="duomu-deploy-") as scratch:
        directory = Path(scratch)
        try:
            stage(args.version, directory)
        except subprocess.CalledProcessError as err:
            print(f"release or Git preflight failed ({err.returncode})", file=sys.stderr)
            return 20
        except (OSError, ValueError) as err:
            print(err, file=sys.stderr)
            return 30
        bootstrap = (
            'set -eu; stage=$(mktemp -d); trap \'rm -rf "$stage"\' EXIT; '
            'tar -xf - -C "$stage"; cd "$stage"; bash deploy-hub.sh "$@"'
        )
        remote = shlex.join(["bash", "-c", bootstrap, "deploy", args.version, args.hub_addr,
                             args.url.rstrip("/"), str(int(args.dry_run))])
        with tempfile.TemporaryFile() as bundle:
            with tarfile.open(fileobj=bundle, mode="w") as archive:
                for name in (*ASSETS, "install.sh", "static.sha256"):
                    archive.add(directory / name, arcname=name)
                archive.add(ROOT / "scripts/deploy-hub.sh", arcname="deploy-hub.sh")
            bundle.seek(0)
            result = subprocess.run(
                ["ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=20",
                 "-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=3",
                 "--", args.ssh, remote], stdin=bundle,
            )
        return {10: 10, 20: 20, 255: 20, 0: 0}.get(result.returncode, 30)


if __name__ == "__main__":
    sys.exit(main())
