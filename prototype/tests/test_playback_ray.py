"""Playback on real stores: the acceptance criteria of issue #11 that need Ray.

Each test starts five stores in a namespace of its own, uploads 40 s of audio
and plays it headless with the clock 4× faster than real time, so a test takes
about ten seconds while reads, kills and restarts happen for real.
"""

import hashlib
import os
import shutil
import signal
import subprocess
import time
import uuid

import pytest
import ray

from dtn import admin
from dtn.client import Client
from dtn.config import ClientConfig, StorageConfig
from dtn.objects import decode_object
from dtn.placement import placement_order
from dtn.playback import HeadlessOutput
from dtn.ray_cluster import RayCluster

pytestmark = pytest.mark.skipif(shutil.which("ffmpeg") is None, reason="ffmpeg is not installed")

SPEED = 4


@pytest.fixture(scope="module")
def tone(tmp_path_factory):
    path = tmp_path_factory.mktemp("audio") / "tone.flac"
    subprocess.run(["ffmpeg", "-loglevel", "error", "-y", "-f", "lavfi", "-i", "sine=frequency=330:duration=40",
                    str(path)], check=True)
    return path


class Stores:
    def __init__(self, data_dir, **storage):
        self.namespace = f"play-{uuid.uuid4().hex[:8]}"
        self.config = StorageConfig(data_dir=data_dir, **storage)
        self.handles = admin.start_stores(self.config, namespace=self.namespace)
        self.cluster = RayCluster(self.handles, self.config)
        self.client = Client(self.cluster, ClientConfig())

    def kill9(self, name):
        """SIGKILL the store's process, like a crash; Ray restarts it."""
        os.kill(ray.get(self.handles[name].process_id.remote()), signal.SIGKILL)

    def remove(self, name):
        """Take a store away for good and wait until it stops answering."""
        ray.kill(self.handles[name], no_restart=True)
        limit = time.monotonic() + 10
        while time.monotonic() < limit:
            try:
                ray.get(self.handles[name].ping.remote(), timeout=2)
            except ray.exceptions.RayActorError:
                return
            time.sleep(0.05)
        raise AssertionError(f"{name} still answers")

    def file(self, store, obj_id):
        return self.config.data_dir / store / "objects" / obj_id

    def close(self):
        self.cluster.close()
        admin.stop_stores(self.config, namespace=self.namespace)


@pytest.fixture
def stores(ray_runtime, tmp_path):
    s = Stores(tmp_path)
    yield s
    s.close()


@pytest.fixture
def track(stores, tone):
    return stores.client.upload(tone, {"title": "Tono", "artist": "Prueba", "license": "CC0-1.0"})


def manifest_of(stores, track_id):
    return decode_object(stores.cluster.get(track_id, deadline=time.monotonic() + 10, op_id="t"))


def uploaded_digest(tone_track_parts):
    h = hashlib.sha256()
    for part in tone_track_parts:
        h.update(part)
    return h.hexdigest()


def stored_digest(stores, track_id):
    m = manifest_of(stores, track_id)
    get = lambda i: stores.cluster.get(i, deadline=time.monotonic() + 10, op_id="t")  # noqa: E731
    return uploaded_digest([get(m.init), *(get(s.id) for s in m.segments)])


def play(stores, track_id):
    session = stores.client.open_playback(track_id, output=HeadlessOutput(speed=SPEED))
    seen = []
    session.subscribe(seen.append)
    session.start()
    return session, seen


def busiest_preferred(stores, segments):
    return max(stores.cluster.stores,
               key=lambda s: sum(placement_order(x.id, stores.cluster.stores)[0] == s for x in segments))


def test_plays_to_the_end_byte_identical(stores, track):
    expected = stored_digest(stores, track)
    session, seen = play(stores, track)
    summary = session.wait(120)
    assert summary.outcome == "finished" and summary.stalls == 0
    assert session.delivered_digest == expected


def test_kill_9_of_the_preferred_store_while_playing_switches_without_stalls(stores, track):
    """Ray restarts a store killed with SIGKILL in well under a second, and a
    read sent after that is served by the new process: the crash goes
    unnoticed. So the kill is timed a few milliseconds before playback asks
    that store for a segment, and the read lands while it is dead."""
    m = manifest_of(stores, track)
    session, seen = play(stores, track)
    while not any(e.kind == "started" for e in seen):
        time.sleep(0.01)
    target = session.status()["requested_segments"] + 2
    victim = placement_order(m.segments[target].id, stores.cluster.stores)[0]
    kill_at = session.request_time(target) - 0.05  # 50 ms of audio before the request
    while session.status()["position_seconds"] < kill_at:
        time.sleep(0.001)
    stores.kill9(victim)
    summary = session.wait(120)
    assert summary.outcome == "finished" and summary.stalls == 0
    assert any(e.kind == "source_switch" and e.data["preferred"] == victim for e in seen)


def test_preferred_store_lost_for_good_while_playing(stores, track):
    m = manifest_of(stores, track)
    victim = busiest_preferred(stores, m.segments[10:])
    session, seen = play(stores, track)
    while not any(e.kind == "started" for e in seen):
        time.sleep(0.01)
    stores.remove(victim)
    summary = session.wait(120)
    assert summary.outcome == "finished" and summary.stalls == 0
    assert any(e.kind == "source_switch" and e.data["preferred"] == victim for e in seen)


def test_two_stores_down_from_the_start_play_without_stalls(stores, track):
    expected = stored_digest(stores, track)
    stores.remove("store-2")
    stores.remove("store-5")
    session, _ = play(stores, track)
    summary = session.wait(120)
    assert summary.outcome == "finished" and summary.stalls == 0
    assert session.delivered_digest == expected


def test_damaged_copy_switches_with_reason_corrupt(ray_runtime, tmp_path, tone):
    # A long hedge delay, so the preferred store answers (with its damaged copy)
    # before the duplicate request does; otherwise the reason can be "hedged".
    stores = Stores(tmp_path, hedge_delay_ms=1000)
    try:
        _damaged_copy(stores, tone)
    finally:
        stores.close()


def _damaged_copy(stores, tone):
    track = stores.client.upload(tone, {"title": "Tono", "artist": "Prueba", "license": "CC0-1.0"})
    expected = stored_digest(stores, track)
    seg = manifest_of(stores, track).segments[4]
    path = stores.file(placement_order(seg.id, stores.cluster.stores)[0], seg.id)
    data = path.read_bytes()
    path.write_bytes(bytes([data[0] ^ 0xFF]) + data[1:])
    session, seen = play(stores, track)
    summary = session.wait(120)
    assert summary.outcome == "finished"
    assert any(e.kind == "source_switch" and e.segment == 4 and e.data["reason"] == "corrupt" for e in seen)
    assert session.delivered_digest == expected


def test_lost_segment_fails_at_once(stores, track):
    seg = manifest_of(stores, track).segments[3]
    for store in stores.cluster.stores:
        stores.file(store, seg.id).unlink(missing_ok=True)
    started = time.monotonic()
    session, seen = play(stores, track)
    summary = session.wait(120)
    assert summary.outcome == "failed" and summary.error == "NotFound"
    assert time.monotonic() - started < 10  # far below give_up_seconds (30)


def test_a_hung_store_does_not_delay_the_start(stores, track):
    """SIGSTOP freezes a store without killing it, like a network partition:
    Ray cannot tell, and calls to it never answer. Before the fix the
    tombstone lookup waited for it until the give-up deadline, and playback
    started after 30 s."""
    pid = ray.get(stores.handles["store-1"].process_id.remote())
    os.kill(pid, signal.SIGSTOP)
    try:
        session, _ = play(stores, track)
        summary = session.wait(120)
    finally:
        os.kill(pid, signal.SIGCONT)
    assert summary.outcome == "finished" and summary.withdrawal_checked
    assert summary.time_to_start < 10
