"""Runs lark-cli on this computer. It keeps the sign-ins; nothing here sees a token.

There are two, and neither ever opens the other's files: a newer lark-cli moves the sign-ins
it finds to a format the older one cannot read, which would sign everything else out.
"""
import json
import os
import re
import shlex
import shutil
import subprocess
import sys

OLDEST = (1, 0, 102)  # the first that signs in to apps without an App Secret
# Refusals of lark-cli itself, made before or instead of asking Feishu. "policy" is none:
# its content check withholds the answer to a call that was carried out.
LOCAL_REFUSALS = ("validation", "config", "authentication", "authorization")
SERVER_FAULTS = (230049, 1500, 2200, 5000, 55001)  # still sending, or Feishu's own failures


def apart():
    """Whether two can be kept apart here: elsewhere lark-cli ignores where its data should go."""
    return sys.platform == "linux"


class CliError(Exception):
    """refused: Feishu surely did not carry the call out. code is Feishu's own."""

    def __init__(self, message, refused=False, code=None):
        super().__init__(message)
        self.refused, self.code = refused, code


class Cli:
    """The computer's own lark-cli, or with a home the one kept there, program and sign-ins."""

    def __init__(self, home=""):
        self.home = os.path.abspath(home) if home else ""
        self._own = {"LARKSUITE_CLI_CONFIG_DIR": self.home, "LARKSUITE_CLI_DATA_DIR": self.home} if home else {}
        self.program = os.path.join(self.home, "bin", "lark-cli") if home else "lark-cli"

    def installed(self):
        return bool(shutil.which(self.program))

    def _launch(self, args, data, timeout):
        path = shutil.which(self.program)
        if not path:
            raise CliError("这台电脑没有 lark-cli", refused=True)
        try:
            return subprocess.run([path, *args], input=data, capture_output=True, env={**os.environ, **self._own}, timeout=timeout)
        except subprocess.TimeoutExpired as e:
            raise CliError("lark-cli 超时没有答复") from e
        except OSError as e:
            raise CliError("lark-cli 启动不了：%s" % e, refused=True) from e

    def command(self, *args):
        """What to type to run it by hand on the same files."""
        own = ["env", *("%s=%s" % one for one in self._own.items())] if self._own else []
        return shlex.join([*own, self.program, *args])

    def run(self, args, *, data=None, timeout):
        """One command's JSON; data goes to its stdin, so no message shows in the process list."""
        done = self._launch(args, b"" if data is None else data, timeout)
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
                    kind == "api" and isinstance(code, int) and code not in SERVER_FAULTS and error.get("subtype") != "server_error")
                raise CliError(str(error.get("message") or "lark-cli 出错")[:200], refused, code)
            return answer
        raise CliError("lark-cli 的答复读不懂")

    def api(self, profile, method, path, *, params=None, body=None, upload=None, identity="user", timeout):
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
        answer = self.run(args, data=data, timeout=timeout)
        if not isinstance(answer, dict) or answer.get("ok") is not True or not isinstance(answer.get("data"), dict):
            raise CliError("lark-cli 的答复读不懂")
        return answer["data"]

    def version(self, timeout):
        """(1, 0, 102), or None without a lark-cli that says."""
        try:
            out = self._launch(["--version"], b"", timeout).stdout
        except CliError:
            return None
        found = re.search(rb"(\d+)\.(\d+)\.(\d+)", out)
        return tuple(map(int, found.groups())) if found else None
