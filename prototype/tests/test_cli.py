"""The dtn command: output and exit codes (contract § 6)."""

import io
import json
import subprocess
import sys
from pathlib import Path

import pytest

from dtn.cli import main
from dtn.client import Client
from dtn.fake_cluster import FakeCluster
from tests.test_client import fake_encoder


@pytest.fixture
def cluster():
    return FakeCluster()


@pytest.fixture
def run(cluster):
    client = Client(cluster, encoder=fake_encoder)

    def run(*argv):
        out, err = io.StringIO(), io.StringIO()
        code = main(list(argv), client_factory=lambda: client, out=out, err=err)
        return code, out.getvalue(), err.getvalue()

    return run


@pytest.fixture
def song(tmp_path):
    path = tmp_path / "song.wav"
    path.write_bytes(b"RIFF fake audio content " * 10)
    return str(path)


def upload(run, song, title="Mar"):
    code, out, _ = run("upload", song, "--title", title, "--artist", "Ana", "--license", "CC0-1.0")
    assert code == 0
    return out.strip()


def test_upload_prints_the_track_id(run, song):
    assert len(upload(run, song)) == 64


def test_search_text_and_json(run, song):
    track_id = upload(run, song)
    code, out, _ = run("search", "mar")
    assert code == 0 and track_id in out and "1 track · complete result" in out
    code, out, _ = run("--json", "search", "mar")
    doc = json.loads(out)
    assert doc["complete"] is True and doc["tracks"][0]["track_id"] == track_id
    code, out, _ = run("list", "--json")  # --json is also accepted after the command
    assert json.loads(out)["tracks"][0]["title"] == "Mar"


def test_incomplete_search_still_exits_0_and_says_so(run, cluster, song):
    upload(run, song)
    cluster.down("store-1", "store-2", "store-3")
    code, out, _ = run("list")
    assert code == 0 and "INCOMPLETE" in out and "store-1, store-2, store-3" in out


def test_exit_codes(run, cluster, song):
    assert run("upload", song, "--title", "", "--artist", "Ana", "--license", "CC0-1.0")[0] == 2
    assert run("withdraw", "f" * 64, "--reason", "x")[0] == 3
    track_id = upload(run, song)
    assert run("withdraw", track_id, "--reason", "sin licencia")[0] == 0
    assert run("upload", song, "--title", "Mar", "--artist", "Ana", "--license", "CC0-1.0")[0] == 5
    cluster.down("store-1", "store-2", "store-3")
    code, _, err = run("withdraw", "f" * 64, "--reason", "x")
    assert code == 4 and "uncertain outcome" in err


def test_errors_in_json(run):
    code, _, err = run("--json", "withdraw", "f" * 64, "--reason", "x")
    doc = json.loads(err)
    assert code == 3 and doc["error"] == "NotFound" and doc["op_id"]


@pytest.fixture
def real_track(cluster, tmp_path):
    """3 s of real audio: play needs bytes that ffmpeg can decode."""
    import shutil
    import subprocess

    if shutil.which("ffmpeg") is None:
        pytest.skip("ffmpeg is not installed")
    path = tmp_path / "tone.flac"
    subprocess.run(["ffmpeg", "-loglevel", "error", "-y", "-f", "lavfi", "-i", "sine=duration=3", str(path)],
                   check=True)
    return Client(cluster).upload(path, {"title": "Tono", "artist": "Ana", "license": "CC0-1.0"})


def test_play_headless_prints_events_and_summary(run, real_track):
    code, out, _ = run("play", real_track, "--headless")
    lines = out.strip().splitlines()
    assert code == 0
    assert any("started" in line for line in lines) and "finished" in lines[-2]
    assert lines[-1].startswith("finished: 2/2 segments, 0 stalls")


def test_play_json_is_one_event_per_line(run, real_track):
    code, out, _ = run("--json", "play", real_track, "--headless")
    docs = [json.loads(line) for line in out.strip().splitlines()]
    assert code == 0
    assert [d.get("event") for d in docs[:-1] if d["event"] != "segment_received"] == ["started", "finished"]
    assert sorted(d["segment"] for d in docs if d.get("event") == "segment_received") == [0, 1]
    assert docs[-1]["summary"]["outcome"] == "finished" and docs[-1]["summary"]["stalls"] == 0
    assert {d["op_id"] for d in docs[:-1]} == {docs[-1]["summary"]["op_id"]}


def test_play_exit_codes(run, cluster, real_track):
    assert run("play", "not-an-id", "--headless")[0] == 2
    assert run("play", "f" * 64, "--headless")[0] == 3
    assert run("withdraw", real_track, "--reason", "no license")[0] == 0
    code, _, err = run("play", real_track, "--headless")
    assert code == 3 and "withdrawn" in err


def test_play_of_a_lost_segment_fails_with_its_code(run, cluster, real_track):
    from dtn.objects import decode_object

    manifest = decode_object(cluster.get(real_track, deadline=1e18, op_id="t"))
    cluster.remove(manifest.segments[1].id)
    code, out, err = run("play", real_track, "--headless")
    assert code == 3 and "failed" in out and "is lost" in err


def test_without_a_ray_cluster_the_command_says_what_to_start(monkeypatch):
    import ray

    def no_cluster(*args, **kwargs):
        raise ConnectionError("no cluster")

    monkeypatch.setattr(ray, "is_initialized", lambda: False)
    monkeypatch.setattr(ray, "init", no_cluster)
    err = io.StringIO()
    assert main(["list"], err=err, out=io.StringIO()) == 4
    assert "ray start --head" in err.getvalue()
    assert "uncertain" not in err.getvalue()  # nothing was attempted


def test_without_stores_the_command_says_what_to_start(ray_runtime, monkeypatch):
    monkeypatch.setenv("DTN_RAY_NAMESPACE", "no-stores-here")
    err = io.StringIO()
    assert main(["list"], err=err, out=io.StringIO()) == 4
    assert "dtn.admin start" in err.getvalue()


def test_a_configuration_error_exits_with_1(monkeypatch):
    monkeypatch.setenv("DTN_REPLICAS", "many")
    err = io.StringIO()
    assert main(["list"], err=err, out=io.StringIO()) == 1
    assert "ConfigError" in err.getvalue() and "DTN_REPLICAS" in err.getvalue()


# --- the log (principles P6 and P7) -------------------------------------------------


def log_lines():
    import os
    from pathlib import Path
    path = Path(os.environ["DTN_LOG_FILE"])
    return path.read_text().splitlines() if path.exists() else []


def test_every_command_logs_its_operations_with_their_op_id(run, song):
    track_id = upload(run, song)
    code, out, _ = run("--json", "withdraw", track_id, "--reason", "prueba")
    assert code == 0 and json.loads(out) == {"withdrawn": track_id}  # the output stays clean
    lines = log_lines()
    assert any("command upload start" in l for l in lines) and any("command upload exit=0" in l for l in lines)
    start = next(l for l in lines if "upload start op=" in l)
    op_id = start.split("op=")[1].split()[0]
    assert any(f"upload end op={op_id}" in l for l in lines)
    assert any("withdraw start op=" in l for l in lines)


def test_the_log_is_on_stderr_only_with_verbose(run, song, capsys):
    run("list")
    assert "command list" not in capsys.readouterr().err
    run("-v", "list")
    assert "command list start" in capsys.readouterr().err
    run("list", "-v")
    assert "command list start" in capsys.readouterr().err


def test_a_log_that_cannot_be_written_does_not_stop_the_command(run, song, monkeypatch, tmp_path, capsys):
    blocker = tmp_path / "not-a-dir"
    blocker.write_text("")
    monkeypatch.setenv("DTN_LOG_FILE", str(blocker / "dtn.log"))
    code, out, _ = run("list")
    assert code == 0
    assert "cannot write the log" in capsys.readouterr().err


def test_default_client_logs_the_whole_configuration(monkeypatch):
    """P6: every process writes its configuration at start; dtn does it while connecting."""
    import logging
    import dtn.cli as cli
    records = []

    class Grab(logging.Handler):
        def emit(self, record):
            records.append(record.getMessage())

    handler = Grab()
    logging.getLogger("dtn.cli").addHandler(handler)
    logging.getLogger("dtn.cli").setLevel(logging.INFO)
    import ray
    monkeypatch.setattr(ray, "is_initialized", lambda: False)

    def no_cluster(**kwargs):
        raise ConnectionError("none")

    monkeypatch.setattr(ray, "init", no_cluster)
    try:
        with pytest.raises(Exception):
            cli.default_client()
    finally:
        logging.getLogger("dtn.cli").removeHandler(handler)
    config = next(m for m in records if m.startswith("config "))
    assert "num_stores" in config and "buffer_seconds" in config and "namespace=" in config


def test_the_exit_code_is_the_one_the_command_decided():
    """Something that runs at exit, as Ray does when it shuts down, cannot change it."""
    script = (
        "import atexit, os\n"
        "atexit.register(lambda: os._exit(1))\n"
        "from dtn.cli import exit_with\n"
        "print('done')\n"
        "exit_with(0)\n"
    )
    p = subprocess.run([sys.executable, "-c", script], cwd=Path(__file__).parents[1], capture_output=True, text=True)
    assert (p.returncode, p.stdout) == (0, "done\n"), p.stderr
