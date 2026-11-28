"""The dtn command: output and exit codes (contract § 6)."""

import io
import json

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
    assert "started" in lines[0] and "finished" in lines[-2]
    assert lines[-1].startswith("finished: 2/2 segments, 0 stalls")


def test_play_json_is_one_event_per_line(run, real_track):
    code, out, _ = run("--json", "play", real_track, "--headless")
    docs = [json.loads(line) for line in out.strip().splitlines()]
    assert code == 0
    assert [d.get("event") for d in docs[:-1]] == ["started", "finished"]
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
