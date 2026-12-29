"""What the contract tests share: running dtn and reading what it says."""

from __future__ import annotations

import json
import os
import shlex
import subprocess
import time
from dataclasses import dataclass
from pathlib import Path

REPO = Path(__file__).resolve().parents[2]
TARGETS = ("prototype", "native")
STORES = [f"store-{i}" for i in range(1, 6)]  # S = 5 in both (contract, notation)

# Exit codes of contract § 6.
OK, INVALID, NOT_FOUND, UNAVAILABLE, CONFLICT, FORBIDDEN = 0, 2, 3, 4, 5, 6


@dataclass
class Result:
    code: int
    out: str
    err: str
    argv: list[str]

    def json(self):
        return json.loads(self.out)

    def lines(self):
        return [json.loads(line) for line in self.out.splitlines() if line.strip()]

    def error(self):
        """The error object, which both versions print to the error output."""
        return json.loads(self.err.strip().splitlines()[-1])

    def __str__(self):
        return f"dtn {shlex.join(self.argv)} → {self.code}\nstdout: {self.out}\nstderr: {self.err}"


class Running:
    """A dtn that is still running: read its events as they come, then wait for it."""

    def __init__(self, process: subprocess.Popen, argv: list[str]):
        self.process, self.argv, self.seen = process, argv, []

    def wait_for(self, event: str, timeout: float = 60) -> dict:
        """Reads lines until one is the event ``event``, and returns it."""
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            line = self.process.stdout.readline()
            if not line:
                break
            self.seen.append(line)
            obj = json.loads(line)
            if obj.get("event") == event:
                return obj
        raise AssertionError(f"no {event!r} event from dtn {shlex.join(self.argv)}: {''.join(self.seen)}")

    def result(self, timeout: float = 180) -> Result:
        out, err = self.process.communicate(timeout=timeout)
        return Result(self.process.returncode, "".join(self.seen) + out, err, self.argv)


class Dtn:
    """Runs dtn as a given role. The prototype has no roles: it ignores them."""

    def __init__(self, target: str, command: list[str], cwd: Path, env_of_role: dict[str, dict[str, str]], log: str):
        self.target = target
        self.command = command
        self.cwd = cwd
        self.env_of_role = env_of_role
        self.log = log

    def _env(self, role: str, extra_env: dict[str, str] | None) -> dict[str, str]:
        env = dict(os.environ)
        env.update(self.env_of_role.get(role, {}))
        env["DTN_LOG_FILE"] = self.log
        env.update(extra_env or {})
        return env

    def __call__(self, *args: str, role: str = "admin", extra_env: dict[str, str] | None = None, timeout: float = 180) -> Result:
        argv = ["--json", *args]
        p = subprocess.run(
            [*self.command, *argv], cwd=self.cwd, env=self._env(role, extra_env), capture_output=True, text=True,
            timeout=timeout,
        )
        return Result(p.returncode, p.stdout, p.stderr, argv)

    def start(self, *args: str, role: str = "admin", extra_env: dict[str, str] | None = None) -> "Running":
        """Starts dtn without waiting for it, to act while it runs."""
        argv = ["--json", *args]
        p = subprocess.Popen(
            [*self.command, *argv], cwd=self.cwd, env=self._env(role, extra_env), stdout=subprocess.PIPE,
            stderr=subprocess.PIPE, text=True,
        )
        return Running(p, argv)

    def start_play(self, track_id, **kw) -> "Running":
        return self.start("play", track_id, "--headless", role="listener", **kw)

    # The four roles of contract § 2.7, each with the operation it is for.
    def upload(self, path, title, artist, license="CC0-1.0", **kw):
        return self(
            "upload", str(path), "--title", title, "--artist", artist, "--license", license, role="uploader", **kw
        )

    def search(self, *words, **kw):
        return self("search", *words, role="listener", **kw)

    def list(self, **kw):
        return self("list", role="listener", **kw)

    def play(self, track_id, **kw):
        return self("play", track_id, "--headless", role="listener", **kw)

    def withdraw(self, track_id, reason="contract test", *flags, **kw):
        return self("withdraw", track_id, "--reason", reason, *flags, role="curator", **kw)


def make_audio(path: Path, frequency: float, seconds: float = 6) -> Path:
    subprocess.run(
        ["ffmpeg", "-loglevel", "error", "-y", "-f", "lavfi", "-i", f"sine=frequency={frequency}:duration={seconds}",
         "-ac", "2", "-ar", "48000", str(path)],
        check=True,
    )
    return path


SHORT = {"DTN_SEARCH_TIMEOUT_MS": "1500", "DTN_UPLOAD_TIMEOUT_SECONDS": "20", "DTN_WITHDRAW_TIMEOUT_SECONDS": "8"}
