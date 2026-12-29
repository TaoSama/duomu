"""Compare unscoped main-chat keyword recall on a read-only memory directory.

Each JSONL row requires id and text (Entry.Text). Supply raw (Trigger.Text,
including any reply wrapper), answer (Entry.Answer), and optionally expected
(an array of acceptable relative paths, [] for negatives, omit if unlabeled).
Omit answer for unknown buttons. Main results assume typed text and
button_paths reports the alternative. Set group to split summaries and
quoted to override the default raw-versus-text quote detection.
Results go to stdout as JSONL. The last line is a summary. Only memory/*.md
and descendants are indexed, so shared-index BM25 scores can differ online.
"""
import argparse
import json
import os
from pathlib import Path
import subprocess
import tempfile
import sys

ROOT = Path(__file__).resolve().parents[1]
PACKAGE = Path("internal/duomu")


def evaluate(revision, args, temp):
    sha = subprocess.check_output(
        ["git", "rev-parse", "--verify", "--end-of-options", revision + "^{commit}"],
        cwd=ROOT, text=True
    ).strip()
    with tempfile.TemporaryDirectory(dir=temp) as directory:
        tree = Path(directory)
        with tempfile.TemporaryFile(dir=temp) as archive:
            subprocess.run(["git", "archive", sha], cwd=ROOT, stdout=archive, check=True)
            archive.seek(0)
            subprocess.run(["tar", "-xf", "-"], cwd=tree, stdin=archive, check=True)
        harness = "recall_eval_test.go"
        (tree / PACKAGE / harness).write_bytes((ROOT / PACKAGE / "testdata" / harness).read_bytes())
        output = tree / "result.jsonl"
        env = {key: value for key, value in os.environ.items()
               if not key.startswith(("DUOMU_", "COLLIE_", "HERDR_"))
               and key not in {"ZDOTDIR", "CODEX_HOME"}}
        env.update(EVAL_MEMORY=str(args.memory), EVAL_SAMPLES=str(args.samples),
                   EVAL_RESULTS=str(output), GOWORK="off", TMPDIR=temp)
        subprocess.run(["go", "test", "./internal/duomu", "-run", "^TestOfflineMemoryRecall$",
                        "-count=1"], cwd=tree, env=env, stdout=sys.stderr, check=True)
        return sha, [json.loads(line) for line in output.read_text().splitlines()]


def summarize(sha, rows):
    hits = fp = noise = missed = positives = labeled = unknown = 0
    for row in rows:
        if row["answer_unknown"]:
            unknown += 1
        if "expected" not in row:
            continue
        labeled += 1
        expected, paths = set(row["expected"]), row["paths"]
        relevant = expected.intersection(paths)
        hits += len(paths)
        positives += bool(expected)
        fp += len(paths) - len(relevant)
        noise += bool(paths and not relevant)
        missed += bool(expected and not relevant)
    return dict(sha=sha, documents=rows[0]["documents"], samples=len(rows), unknown=unknown,
                mean_us=sum(r["us"] for r in rows) / len(rows), labeled=labeled,
                positives=positives, labeled_hits=hits, false_hits=fp,
                false_rate=fp / hits if hits else None, noise_rounds=noise, misses=missed)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ("memory", "samples"):
        parser.add_argument("--" + name, type=Path, required=True)
    parser.add_argument("--base", default="origin/main")
    parser.add_argument("--head", default="HEAD")
    args = parser.parse_args()
    args.memory = args.memory.resolve(strict=True)
    args.samples = args.samples.resolve(strict=True)
    if not args.memory.is_dir():
        parser.error("memory must be a directory")
    samples = [json.loads(line) for line in args.samples.read_text().splitlines()]
    if not samples or len({r["id"] for r in samples}) != len(samples):
        parser.error("samples must have unique IDs and be nonempty")
    for r in samples:
        if not isinstance(r.get("text"), str) or not isinstance(r.get("answer", False), bool):
            parser.error("expected text string and optional answer boolean")
        if "expected" in r and not isinstance(r["expected"], list):
            parser.error("expected must be an array")
    with tempfile.TemporaryDirectory() as temp:
        # Re-run unknown answers through each revision's actual delivery code.
        alternatives = [dict(r, answer=True) for r in samples if "answer" not in r]
        args.samples = Path(temp) / "expanded.jsonl"
        args.samples.write_text("".join(json.dumps(r) + "\n" for r in samples + alternatives))
        base, old = evaluate(args.base, args, temp)
        head, new = evaluate(args.head, args, temp)
    for results in (old, new):
        buttons = results[len(samples):]
        del results[len(samples):]
        by_id = {}
        for sample, button in zip(alternatives, buttons, strict=True):
            if sample["id"] != button["id"]:
                raise ValueError("mismatched button IDs")
            by_id[sample["id"]] = button["paths"]
        for result in results:
            if result["id"] in by_id:
                result["button_paths"] = by_id[result["id"]]
    for sample, before, after in zip(samples, old, new, strict=True):
        if sample["id"] != before["id"] or before["id"] != after["id"]:
            raise ValueError("mismatched sample IDs")
        row = dict(id=sample["id"], group=sample.get("group", "all"), old=before, new=after)
        before["answer_unknown"] = after["answer_unknown"] = "answer" not in sample
        if "expected" in sample:
            for result in (before, after):
                result["expected"] = sample["expected"]
        print(json.dumps(row, ensure_ascii=False))
    groups = {}
    for i, sample in enumerate(samples):
        groups.setdefault(sample.get("group", "all"), []).append(i)
    def comparison(indexes):
        return dict(old=summarize(base, [old[i] for i in indexes]),
                    new=summarize(head, [new[i] for i in indexes]))

    summaries = {}
    for name, indexes in groups.items():
        plain = [i for i in indexes if not samples[i].get(
            "quoted", samples[i].get("raw", samples[i]["text"]) != samples[i]["text"]
        )]
        summaries[name] = comparison(indexes)
        summaries[name]["unquoted"] = comparison(plain) if plain else None
        unknown = [i for i in indexes if "answer" not in samples[i]]
        summaries[name]["button_hits"] = {
            key: sum(len(rows[i]["button_paths"]) for i in unknown)
            for key, rows in (("old", old), ("new", new))
        }
    print(json.dumps(dict(summary=dict(old=summarize(base, old), new=summarize(head, new)),
                          groups=summaries)))


if __name__ == "__main__":
    main()
