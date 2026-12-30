#!/usr/bin/env python3
"""Run a command for a limited time and leave none of its processes behind.

A browser leads its own process group, so stopping the command's group misses it.
Only processes the command started, directly or not, are stopped: others on the
same computer may well run the same program."""
import argparse
import ctypes
import os
import signal
import subprocess
import sys
import time

TIMED_OUT = 124
REAP_SECONDS = 10
PR_SET_CHILD_SUBREAPER = 36


def adopt_orphans():
    """On Linux a process whose parent ends moves up to this one, so none gets away.
    Elsewhere only those whose parents still run when the time is up are found."""
    if sys.platform == "linux":
        libc = ctypes.CDLL(None, use_errno=True)
        if libc.prctl(PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0):
            raise OSError(ctypes.get_errno(), "prctl(PR_SET_CHILD_SUBREAPER)")


def descendants():
    lister = subprocess.Popen(["ps", "-axo", "pid=,ppid=,stat="], stdout=subprocess.PIPE, text=True)
    children = {}
    for line in lister.communicate()[0].splitlines():
        pid, parent, state = line.split()[:3]
        if int(pid) != lister.pid:
            children.setdefault(int(parent), []).append((int(pid), state))
    if lister.returncode:
        raise subprocess.CalledProcessError(lister.returncode, lister.args)
    found, parents = [], [os.getpid()]
    while parents:
        for pid, state in children.get(parents.pop(), []):
            parents.append(pid)
            if not state.startswith("Z"):
                found.append(pid)
    return found


def reap(seconds=REAP_SECONDS):
    """Stops every descendant, also those started meanwhile. Returns the ones that stay."""
    end = time.monotonic() + seconds
    while left := descendants():
        if time.monotonic() > end:
            return left
        for pid in left:
            try:
                os.kill(pid, signal.SIGKILL)
            except ProcessLookupError:
                pass  # it ended by itself since the list was made
        time.sleep(0.05)
    return []


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--limit", type=float, required=True, help=f"seconds until the command is stopped, with exit code {TIMED_OUT}")
    parser.add_argument("command", nargs="+", help="the command, after --")
    args = parser.parse_args(argv)
    adopt_orphans()
    process = subprocess.Popen(args.command)
    try:
        code = process.wait(args.limit)
    except subprocess.TimeoutExpired:
        code = TIMED_OUT
    finally:  # also when this process is interrupted
        if left := reap():
            print(f"still there after SIGKILL: {', '.join(map(str, left))}", file=sys.stderr)
    return code if code >= 0 else 128 - code


if __name__ == "__main__":
    sys.exit(main())
