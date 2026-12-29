"""Contract tests common to both versions of drop-the-node.

They only run the command `dtn --json ...` and look at what it prints and at
its exit code (docs/contract.md § 6). They import nothing from either version:
the last test of the session checks it. Which version they run against is
chosen with --target; see README.md.
"""

from __future__ import annotations

import json
import os
import random
import shlex
import subprocess
import sys
import tempfile
import uuid
from pathlib import Path

import pytest

from cli import OK, REPO, TARGETS, Dtn, make_audio


def pytest_addoption(parser):
    group = parser.getgroup("contract")
    group.addoption("--target", choices=TARGETS, help="version to run the battery against (required)")
    group.addoption(
        "--dtn",
        default=None,
        help="command that runs dtn. Default: 'python -m dtn' from prototype/ for the prototype, "
        "'dtn' on PATH for the native version",
    )


def pytest_configure(config):
    config.addinivalue_line(
        "markers",
        "native_only(reason): an expected difference: the prototype does not have it (README.md)",
    )
    config.addinivalue_line(
        "markers",
        "prototype_only(reason): checks that an expected difference is still there (README.md)",
    )
    config.addinivalue_line(
        "markers",
        "known_defect(reason, target=None, strict=True): a defect the battery found and another PR fixes",
    )
    config.addinivalue_line("markers", "faults: freezes stores; needs the admin tool of the version")
    if config.getoption("--target") is None and not config.getoption("--collect-only"):
        raise pytest.UsageError("choose the version: --target prototype or --target native")


def pytest_collection_modifyitems(config, items):
    target = config.getoption("--target")
    for item in items:
        for name, only in (("native_only", "native"), ("prototype_only", "prototype")):
            mark = item.get_closest_marker(name)
            if mark and target != only:
                reason = mark.args[0] if mark.args else mark.kwargs.get("reason", "")
                item.add_marker(pytest.mark.skip(reason=f"expected difference, only the {only} version: {reason}"))
        defect = item.get_closest_marker("known_defect")
        if defect and defect.kwargs.get("target") in (None, target):
            reason = defect.args[0] if defect.args else defect.kwargs.get("reason", "")
            item.add_marker(pytest.mark.xfail(reason=f"known defect: {reason}", strict=defect.kwargs.get("strict", True)))


def _native_env(role: str) -> dict[str, str]:
    """What `cluster.sh env ROLE` says dtn needs to be ROLE."""
    out = subprocess.run(
        [str(REPO / "native/deploy/cluster.sh"), "env", role], capture_output=True, text=True, check=True
    ).stdout
    env = {}
    for line in out.splitlines():
        key, _, value = line.removeprefix("export ").partition("=")
        env[key] = shlex.split(value)[0] if value else ""
    return env


@pytest.fixture(scope="session")
def target(pytestconfig) -> str:
    return pytestconfig.getoption("--target")


@pytest.fixture(scope="session")
def workdir():
    with tempfile.TemporaryDirectory(prefix="dtn-contract-") as d:
        yield Path(d)


@pytest.fixture(scope="session")
def dtn(pytestconfig, target, workdir) -> Dtn:
    given = pytestconfig.getoption("--dtn")
    if target == "prototype":
        command = shlex.split(given) if given else [sys.executable, "-m", "dtn"]
        roles: dict[str, dict[str, str]] = {}
        cwd = REPO / "prototype"
    else:
        command = shlex.split(given) if given else ["dtn"]
        roles = {r: _native_env(r) for r in ("listener", "uploader", "curator", "admin")}
        cwd = workdir
    d = Dtn(target, command, cwd, roles, str(workdir / "dtn.log"))
    probe = d.list()
    if probe.code != OK or probe.json()["complete"] is not True:
        pytest.exit(f"the {target} version is not running with every store answering:\n{probe}", returncode=3)
    return d


# ---------------------------------------------------------------------------
# Audio. Each test gets audio of its own: withdrawing a recording withdraws
# every track with the same original file, also in later runs (§ 3.4).


@pytest.fixture
def audio(workdir):
    """A function that makes a new audio file, different from any other."""

    def new(seconds: float = 6) -> Path:
        name = uuid.uuid4().hex
        return make_audio(workdir / f"{name}.wav", round(random.uniform(150, 1500), 4), seconds)

    return new


@pytest.fixture
def tag():
    """A word that only this test uses, to find its own tracks among the rest."""
    return "t" + uuid.uuid4().hex[:12]


@pytest.fixture
def uploaded(dtn, audio, tag):
    """A track of this test, already confirmed: (track_id, title, artist)."""
    title, artist = f"Canción {tag}", "Contrato"
    r = dtn.upload(audio(), title, artist)
    assert r.code == OK, r
    return r.json()["track_id"], title, artist


# ---------------------------------------------------------------------------
# Faults. A frozen store is alive but answers nothing (SIGSTOP): both versions
# can do it, and it counts as down in the contract (§ 4).

class Faults:
    def __init__(self, target: str, dtn: Dtn):
        self.target, self.dtn, self.frozen = target, dtn, []

    def _run(self, action: str, store: str):
        if self.target == "prototype":
            cmd = [*self.dtn.command[:-1], "dtn.admin", action, store]  # same python, other module
            cwd = REPO / "prototype"
        else:
            cmd = [str(REPO / "native/deploy/cluster.sh"), action, store]
            cwd = self.dtn.cwd
        env = {**os.environ, "DTN_FAULT_LOG": str(Path(self.dtn.log).with_name("faults.jsonl"))}
        subprocess.run(cmd, cwd=cwd, env=env, check=True, capture_output=True, text=True, timeout=60)

    def freeze(self, *stores: str):
        for s in stores:
            self._run("freeze", s)
            self.frozen.append(s)

    def resume_all(self):
        while self.frozen:
            self._run("resume", self.frozen.pop())


@pytest.fixture
def faults(target, dtn):
    if target == "prototype" and dtn.command[-2:] != ["-m", "dtn"]:
        pytest.skip("--dtn given: the admin tool of the prototype is not known")
    f = Faults(target, dtn)
    yield f
    f.resume_all()


@pytest.fixture
def no_stores(target, workdir) -> dict[str, str]:
    """Variables that make dtn look for stores where none run.

    The prototype looks in an empty Ray namespace; the native version, at
    addresses where nothing listens. Both are "no stores running" (§ 6).
    """
    if target == "prototype":
        return {"DTN_RAY_NAMESPACE": f"empty-{uuid.uuid4().hex[:8]}"}
    members = workdir / "no-stores.json"
    members.write_text(json.dumps({"stores": [
        {"name": f"store-{i}", "address": f"127.0.0.1:{7490 + i}"} for i in range(1, 6)
    ]}))
    return {"DTN_MEMBERS_FILE": str(members)}


def pytest_sessionfinish(session):
    leaked = sorted(m for m in sys.modules if m == "dtn" or m.startswith("dtn."))
    if leaked:
        session.config.pluginmanager.get_plugin("terminalreporter").write_line(
            f"ERROR: the contract tests imported code of a version: {leaked}", red=True
        )
        session.exitstatus = 1
