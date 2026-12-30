"""Run the adapter suite with the manifest's verified upstream and no skipped tests."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest

PROXY_KEYS = ("HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy")
EXTENSION = Path(__file__).resolve().parents[1] / "extensions/larkx"


def prepare_upstream(cache, directory):
    source = json.loads((EXTENSION / "duomu-extension.json").read_text())["source"]
    for name, digest in source["files"].items():
        path = cache / name
        cached = path.is_file()
        if cached:
            data = path.read_bytes()
        else:
            data = subprocess.check_output([
                "curl", "--fail", "--silent", "--show-error", "--retry", "3",
                "--max-time", "30", source["base"] + name,
            ])
        if hashlib.sha256(data).hexdigest() != digest:
            raise ValueError(f"SHA-256 mismatch for {name}")
        if not cached:
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(data)
        # Only verified sources belong on the import path, never cached bytecode.
        target = directory / name
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_bytes(data)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.parse_args()
    upstream = os.environ.get("LARKX_UPSTREAM")
    if not upstream:
        parser.error("LARKX_UPSTREAM must point to the upstream cache")
    with tempfile.TemporaryDirectory() as directory:
        prepare_upstream(Path(upstream), Path(directory))
        for key in PROXY_KEYS:
            os.environ.pop(key, None)
        os.environ["LARKX_UPSTREAM"] = directory
        suite = unittest.defaultTestLoader.discover(str(EXTENSION / "test"))
        result = unittest.TextTestRunner().run(suite)
    if result.skipped or not result.testsRun:
        parser.error(f"expected tests with no skips, ran {result.testsRun}, skipped {len(result.skipped)}")
    return int(not result.wasSuccessful())


if __name__ == "__main__":
    raise SystemExit(main())
