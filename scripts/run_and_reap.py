#!/usr/bin/env python3
"""Run a command for a limited time and leave none of its processes behind.

A browser leads its own process group, so stopping the command's group misses it.
Only processes the command started, directly or not, are stopped: others on the
same computer may well run the same program. SIGTERM and SIGINT end the command the
same way. SIGKILL cannot be caught: it leaves the processes running."""
import argparse
import ctypes
import os
import signal
import subprocess
import sys
import time

TIMED_OUT = 124
REAP_SECONDS = 10
POLL_SECONDS = 0.05
PR_SET_CHILD_SUBREAPER = 36


def adopt_orphans():
    """On Linux a process whose parent ends moves up to this one, so none gets away.
    Elsewhere only those whose parents still run when the time is up are found."""
    if sys.platform == "linux":
        libc = ctypes.CDLL(None, use_errno=True)
        if libc.prctl(PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0):
            raise OSError(ctypes.get_errno(), "prctl(PR_SET_CHILD_SUBREAPER)")


def descendants():
    """The processes below this one, each with its name. They include ended ones nobody has waited for."""
    lister = subprocess.Popen(["ps", "-axo", "pid=,ppid=,comm="], stdout=subprocess.PIPE, text=True)
    children = {}
    for line in lister.communicate()[0].splitlines():
        pid, parent, *name = line.split(None, 2)
        if int(pid) != lister.pid:
            children.setdefault(int(parent), []).append((int(pid), " ".join(name)))
    if lister.returncode:
        raise subprocess.CalledProcessError(lister.returncode, lister.args)
    found, parents = {}, [os.getpid()]
    while parents:
        for pid, name in children.get(parents.pop(), []):
            parents.append(pid)
            found[pid] = name
    return found


def collect_ended():
    """Waits for the children that ended, or they would be left to the parent of this process."""
    try:
        while os.waitpid(-1, os.WNOHANG)[0]:
            pass
    except ChildProcessError:
        pass  # none is left


def reap():
    """Stops every descendant, also those started meanwhile. Returns the ones that stay."""
    end = time.monotonic() + REAP_SECONDS
    while True:
        collect_ended()
        left = descendants()
        if not left or time.monotonic() > end:
            return left
        for pid in left:
            try:
                os.kill(pid, signal.SIGKILL)
            except ProcessLookupError:
                pass  # it ended by itself since the list was made
        time.sleep(POLL_SECONDS)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--limit", type=float, required=True, help=f"seconds until the command is stopped, with exit code {TIMED_OUT}")
    parser.add_argument("command", nargs="+", help="the command, after --")
    args = parser.parse_args(argv)
    # A handler only takes note, so that a signal can neither skip the cleanup nor cut it short.
    signals = []
    for number in (signal.SIGTERM, signal.SIGINT):
        signal.signal(number, lambda received, _: signals.append(received))
    adopt_orphans()
    end = time.monotonic() + args.limit
    process = subprocess.Popen(args.command)
    while (code := process.poll()) is None and not signals and time.monotonic() < end:
        time.sleep(POLL_SECONDS)
    if code is None:
        code = TIMED_OUT
    left = reap()
    if left:
        names = ", ".join(f"{pid} {name}" for pid, name in left.items())
        print(f"still there after SIGKILL: {names}", file=sys.stderr)
    if signals:
        return 128 + signals[0]
    if code < 0:
        return 128 - code
    return code or int(bool(left))


if __name__ == "__main__":
    sys.exit(main())
