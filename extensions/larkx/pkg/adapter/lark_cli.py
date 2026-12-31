"""Runs lark-cli on this computer. It keeps the sign-ins; nothing here sees a token."""
import json
import re
import shutil
import subprocess

OLDEST = (1, 0, 102)  # the first that signs in to apps without an App Secret
# Refusals of lark-cli itself, made before or instead of asking Feishu.
LOCAL_REFUSALS = ("validation", "config", "authentication", "authorization", "policy")
SERVER_FAULTS = (230049, 1500, 2200, 5000, 55001)  # still sending, or Feishu's own failures


class CliError(Exception):
    """refused: Feishu surely did not carry the call out."""

    def __init__(self, message, refused=False):
        super().__init__(message)
        self.refused = refused


def run(args, *, data=None, timeout):
    """One command's JSON; data goes to its stdin, so no message shows in the process list."""
    path = shutil.which("lark-cli")
    if not path:
        raise CliError("这台电脑没有 lark-cli", refused=True)
    try:
        done = subprocess.run([path, *args], input=data if data is not None else b"", capture_output=True, timeout=timeout)
    except subprocess.TimeoutExpired as e:
        raise CliError("lark-cli 超时没有答复") from e
    except OSError as e:
        raise CliError("lark-cli 启动不了：%s" % e, refused=True) from e
    for out in (done.stdout, done.stderr):
        try:
            answer = json.loads(out)
        except ValueError:
            continue
        error = answer.get("error") if isinstance(answer, dict) else None
        if error or done.returncode:
            error = error or {}
            kind, code = error.get("type"), error.get("code")
            refused = kind in LOCAL_REFUSALS or (
                kind == "api" and isinstance(code, int) and code not in SERVER_FAULTS)
            raise CliError(str(error.get("message") or "lark-cli 出错")[:200], refused)
        return answer
    raise CliError("lark-cli 的答复读不懂")


def api(profile, method, path, *, params=None, body=None, upload=None, identity="user", timeout):
    """An OpenAPI call's data. upload is (field, bytes); body then goes along as form fields."""
    args = ["api", method, path, "--as", identity, "--profile", profile]
    if params:
        args += ["--params", json.dumps(params)]
    data = None
    if upload:
        args += ["--data", json.dumps(body, ensure_ascii=False), "--file", upload[0] + "=-"]
        data = upload[1]
    elif body is not None:
        args += ["--data", "-"]
        data = json.dumps(body, ensure_ascii=False).encode()
    answer = run(args, data=data, timeout=timeout)
    if not isinstance(answer, dict) or answer.get("ok") is not True or not isinstance(answer.get("data"), dict):
        raise CliError("lark-cli 的答复读不懂")
    return answer["data"]


def version(timeout):
    """(1, 0, 102), or None without a lark-cli that says."""
    path = shutil.which("lark-cli")
    if not path:
        return None
    try:
        out = subprocess.run([path, "--version"], stdin=subprocess.DEVNULL, capture_output=True, timeout=timeout).stdout
    except (OSError, subprocess.TimeoutExpired):
        return None
    found = re.search(rb"(\d+)\.(\d+)\.(\d+)", out)
    return tuple(map(int, found.groups())) if found else None
