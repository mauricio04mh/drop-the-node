"""Playback against the in-memory cluster (issue #11, contract § 3.3).

The output clock runs faster than real time (``HeadlessOutput(speed=...)``)
so the tests take seconds; every timing in the engine is relative to it except
``give_up_seconds``, which stays in real seconds.
"""

import hashlib
import itertools
import shutil
import subprocess
import threading
import time

import pytest

from dtn.client import Client
from dtn.config import ClientConfig
from dtn.errors import Invalid, NotFound, Unavailable
from dtn.fake_cluster import FakeCluster
from dtn.objects import decode_object
from dtn.placement import placement_order
from dtn.playback import HeadlessOutput

pytestmark = pytest.mark.skipif(shutil.which("ffmpeg") is None, reason="ffmpeg is not installed")

FAR = 1e18


@pytest.fixture(scope="module")
def tone(tmp_path_factory):
    """40 s of audio: longer than the 16 s window, so reads keep happening while it plays."""
    path = tmp_path_factory.mktemp("audio") / "tone.flac"
    subprocess.run(["ffmpeg", "-loglevel", "error", "-y", "-f", "lavfi", "-i", "sine=frequency=440:duration=40",
                    str(path)], check=True)
    return path


@pytest.fixture
def cluster():
    return FakeCluster()


def client_for(cluster, **config):
    return Client(cluster, ClientConfig(**config))


@pytest.fixture
def track(cluster, tone):
    return client_for(cluster).upload(tone, {"title": "Tono", "artist": "Prueba", "license": "CC0-1.0"})


def manifest_of(cluster, track_id):
    return decode_object(cluster.get(track_id, deadline=FAR, op_id="t"))


def stored_digest(cluster, track_id):
    m = manifest_of(cluster, track_id)
    h = hashlib.sha256(cluster.get(m.init, deadline=FAR, op_id="t"))
    for s in m.segments:
        h.update(cluster.get(s.id, deadline=FAR, op_id="t"))
    return h.hexdigest()


def play(cluster, track_id, *, speed=8, **config):
    session = client_for(cluster, **config).open_playback(track_id, output=HeadlessOutput(speed=speed))
    seen = []
    session.subscribe(seen.append)
    session.start()
    return session, seen


def kinds(events):
    """Event kinds without segment_received, which comes once per segment."""
    return [e.kind for e in events if e.kind != "segment_received"]


# --- normal playback -----------------------------------------------------------


def test_plays_to_the_end_byte_identical(cluster, track):
    session, seen = play(cluster, track)
    summary = session.wait(60)
    assert summary.outcome == "finished"
    assert kinds(seen) == ["started", "finished"]
    assert summary.stalls == 0 and summary.source_switches == 0
    total = len(manifest_of(cluster, track).segments)
    assert summary.segments_delivered == summary.segments_total == total
    assert session.delivered_digest == stored_digest(cluster, track)
    assert sum(summary.segments_by_store.values()) == total


def test_events_carry_time_segment_and_op_id(cluster, track):
    session, seen = play(cluster, track)
    session.wait(60)
    started = next(e for e in seen if e.kind == "started")
    assert started.kind == "started" and started.segment == 0 and started.op_id == session.op_id
    assert started.data["withdrawal_checked"] is True and started.data["time_to_start"] >= 0
    assert [e.t for e in seen] == sorted(e.t for e in seen)
    assert seen == session.events  # subscribers see exactly the session's events, in order


def test_starts_after_the_preroll(cluster, track):
    session, _ = play(cluster, track)
    summary = session.wait(60)
    assert summary.time_to_start is not None and summary.time_to_start < 5


# --- failures -------------------------------------------------------------------


def test_preferred_store_down_from_the_start_switches_without_stalls(cluster, track):
    m = manifest_of(cluster, track)
    busiest = max(cluster.stores, key=lambda s: sum(placement_order(x.id, cluster.stores)[0] == s for x in m.segments))
    cluster.down(busiest)
    session, seen = play(cluster, track)
    summary = session.wait(60)
    switches = [e for e in seen if e.kind == "source_switch"]
    assert summary.outcome == "finished" and summary.stalls == 0
    assert switches and all(e.data["preferred"] == busiest and e.data["reason"] == "error" for e in switches)
    assert busiest not in summary.segments_by_store
    assert session.delivered_digest == stored_digest(cluster, track)


def test_preferred_store_lost_while_playing_switches_without_stalls(cluster, track):
    m = manifest_of(cluster, track)
    late = m.segments[15:]  # requested well after playback starts
    busiest = max(cluster.stores, key=lambda s: sum(placement_order(x.id, cluster.stores)[0] == s for x in late))
    session, seen = play(cluster, track, speed=4)
    while "started" not in kinds(session.events):
        time.sleep(0.01)
    cluster.down(busiest)  # the store dies a moment after playback starts
    summary = session.wait(60)
    assert summary.outcome == "finished" and summary.stalls == 0
    assert any(e.kind == "source_switch" and e.data["preferred"] == busiest for e in seen)


def test_two_stores_down_from_the_start_play_without_stalls(cluster, track):
    cluster.down("store-1", "store-4")
    session, _ = play(cluster, track)
    summary = session.wait(60)
    assert summary.outcome == "finished" and summary.stalls == 0
    assert session.delivered_digest == stored_digest(cluster, track)


def test_damaged_copy_is_skipped_and_audio_stays_correct(cluster, track):
    m = manifest_of(cluster, track)
    seg = m.segments[3]
    preferred = placement_order(seg.id, cluster.stores)[0]
    cluster.corrupt(preferred, seg.id)
    session, seen = play(cluster, track)
    summary = session.wait(60)
    assert summary.outcome == "finished"
    assert any(e.kind == "source_switch" and e.segment == 3 and e.data["reason"] == "corrupt" for e in seen)
    assert session.delivered_digest == stored_digest(cluster, track)


def outage(cluster, after, seconds):
    """Every store down from ``after`` to ``after + seconds`` (wall clock)."""

    def run():
        time.sleep(after)
        cluster.down(*cluster.stores)
        time.sleep(seconds)
        cluster.up(*cluster.stores)

    threading.Thread(target=run, daemon=True).start()


def test_outage_shorter_than_the_buffer_does_not_stall(cluster, track):
    # At speed 2, the 16 s window is 8 s of wall clock; a 1 s outage fits easily.
    session, _ = play(cluster, track, speed=2)
    while "started" not in kinds(session.events):
        time.sleep(0.01)
    outage(cluster, after=0.5, seconds=1.0)
    summary = session.wait(60)
    assert summary.outcome == "finished" and summary.stalls == 0
    assert session.delivered_digest == stored_digest(cluster, track)


def test_outage_longer_than_the_buffer_stalls_and_resumes_without_skipping(cluster, track):
    # At speed 8 the window is 2 s of wall clock; a 4 s outage empties it.
    session, seen = play(cluster, track, speed=8)
    while "started" not in kinds(session.events):
        time.sleep(0.01)
    outage(cluster, after=0.2, seconds=4.0)
    summary = session.wait(60)
    ks = kinds(seen)
    assert summary.outcome == "finished"
    assert "stall_start" in ks and "stall_end" in ks and ks.index("stall_start") < ks.index("stall_end")
    assert summary.stalls >= 1 and summary.stall_seconds > 0.5
    assert session.delivered_digest == stored_digest(cluster, track)  # nothing skipped


def test_outage_longer_than_give_up_fails(cluster, track):
    session, seen = play(cluster, track, speed=8, give_up_seconds=1.5)
    while "started" not in kinds(session.events):
        time.sleep(0.01)
    cluster.down(*cluster.stores)
    summary = session.wait(60)
    assert summary.outcome == "failed" and summary.error == "Unavailable"
    assert seen[-1].kind == "failed" and seen[-1].data["error"] == "Unavailable"


def test_lost_segment_fails_at_once(cluster, track):
    m = manifest_of(cluster, track)
    cluster.remove(m.segments[2].id)
    started = time.monotonic()
    session, seen = play(cluster, track)  # give_up_seconds stays 30
    summary = session.wait(60)
    assert summary.outcome == "failed" and summary.error == "NotFound"
    assert time.monotonic() - started < 5
    assert "segment 2" in summary.message


# --- start ----------------------------------------------------------------------


def test_withdrawn_track_is_not_found_without_playing(cluster, track):
    client = client_for(cluster)
    client.withdraw(track, "sin licencia")
    with pytest.raises(NotFound) as info:
        client.open_playback(track, output=HeadlessOutput())
    assert info.value.withdrawn is True


def test_with_n_stores_down_it_plays_without_checking_the_withdrawal(cluster, track):
    m = manifest_of(cluster, track)
    needed = [track, m.init, *(s.id for s in m.segments)]
    # Three stores down, chosen so that every object of the track keeps a replica.
    for down in itertools.combinations(cluster.stores, 3):
        if all(set(cluster.holders(x)) - set(down) for x in needed):
            break
    else:
        pytest.skip("every choice of three stores loses some object of this track")
    cluster.down(*down)
    session, seen = play(cluster, track)
    summary = session.wait(60)
    assert summary.outcome == "finished" and summary.withdrawal_checked is False
    [started] = [e for e in seen if e.kind == "started"]  # reads may switch source before it
    assert started.data["withdrawal_checked"] is False


def test_start_errors(cluster, track):
    client = client_for(cluster)
    with pytest.raises(Invalid):
        client.open_playback("not-an-id", output=HeadlessOutput())
    with pytest.raises(NotFound):
        client.open_playback("f" * 64, output=HeadlessOutput())
    cluster.down("store-1", "store-2", "store-3")
    with pytest.raises(Unavailable):
        client.open_playback("f" * 64, output=HeadlessOutput())


# --- stop -----------------------------------------------------------------------


def test_stop_ends_the_session_and_releases_the_decoder(cluster, track):
    session, seen = play(cluster, track, speed=1)
    while "started" not in kinds(session.events):
        time.sleep(0.01)
    time.sleep(0.3)
    session.stop()
    summary = session.wait(10)
    assert summary.outcome == "stopped" and seen[-1].kind == "stopped"
    assert session._decoder.poll() is not None  # ffmpeg is gone
    assert summary.segments_delivered < summary.segments_total


def test_status_reports_position_and_buffer(cluster, track):
    session, _ = play(cluster, track, speed=2)
    while session.status()["state"] != "playing":
        time.sleep(0.01)
    time.sleep(1.0)
    first = session.status()
    time.sleep(0.5)
    second = session.status()
    assert second["position_seconds"] > first["position_seconds"] > 0
    # The window keeps at most 16 s of audio (plus the segment that crosses it) ahead.
    assert 0 < first["buffered_seconds"] <= 16 + 2
    assert first["duration_seconds"] == pytest.approx(40, abs=0.1)
    session.stop()
    assert session.wait(10).outcome == "stopped"
    assert session.status()["state"] == "stopped"


def test_stop_before_start(cluster, track):
    session = client_for(cluster).open_playback(track, output=HeadlessOutput())
    session.stop()
    assert session.wait(5).outcome == "stopped"


class BrokenOutput:
    """An output that cannot open, like a machine without a sound card."""

    def start(self, pull):
        raise OSError("no default output device")

    def close(self):
        pass


def test_an_output_that_does_not_start_fails_the_session(cluster, track):
    session = client_for(cluster).open_playback(track, output=BrokenOutput())
    seen = []
    session.subscribe(seen.append)
    session.start()
    summary = session.wait(10)  # before the fix it stayed "playing" forever
    assert summary.outcome == "failed" and summary.error == "Unavailable"
    assert "audio output" in summary.message
    assert kinds(seen)[-1] == "failed"


def test_every_segment_received_says_which_store_served_it(cluster, track):
    session, seen = play(cluster, track)
    summary = session.wait(60)
    received = [e for e in seen if e.kind == "segment_received"]
    assert sorted(e.segment for e in received) == list(range(summary.segments_total))
    by_store = {}
    for e in received:
        assert e.data["wait_ms"] >= 0
        by_store[e.data["store"]] = by_store.get(e.data["store"], 0) + 1
    assert by_store == summary.segments_by_store


def test_a_source_switch_comes_before_its_segment_received(cluster, track):
    segment = manifest_of(cluster, track).segments[3].id
    preferred = placement_order(segment, cluster.stores)[0]
    cluster.down(preferred)
    session, seen = play(cluster, track)
    session.wait(60)
    order = [e.kind for e in seen if e.segment == 3 and e.kind in ("source_switch", "segment_received")]
    assert order == ["source_switch", "segment_received"]
    assert next(e for e in seen if e.kind == "segment_received" and e.segment == 3).data["store"] != preferred


def test_pause_freezes_the_position_and_resume_continues(cluster, track):
    session, seen = play(cluster, track)
    while session.status()["position_seconds"] < 4:
        time.sleep(0.01)
    assert session.pause() and not session.pause()
    frozen = session.status()
    assert frozen["state"] == "paused"
    time.sleep(1.0)  # 8 s of audio at speed 8
    later = session.status()
    assert later["position_seconds"] == frozen["position_seconds"]
    assert later["buffered_seconds"] > 0  # the buffer stays: resuming needs no wait
    assert session.resume() and not session.resume()
    summary = session.wait(60)
    assert summary.outcome == "finished" and summary.stalls == 0
    assert session.delivered_digest == stored_digest(cluster, track)
    paused = [e for e in seen if e.kind in ("paused", "resumed")]
    assert [e.kind for e in paused] == ["paused", "resumed"]
    assert paused[0].data["position"] == paused[1].data["position"]


def test_paused_time_is_not_stall_time(cluster, track):
    """Pausing in the middle of a stall suspends it; resuming continues the same stall."""
    session, seen = play(cluster, track)
    while "started" not in kinds(session.events):
        time.sleep(0.01)
    for store in cluster.stores:
        cluster.down(store)
    while session.status()["state"] != "stalled":
        time.sleep(0.01)
    session.pause()
    time.sleep(1.5)
    for store in cluster.stores:
        cluster.up(store)
    session.resume()
    summary = session.wait(60)
    # After the stores come back, a segment still waiting out its backoff can
    # cause a second, short stall: legitimate. The first one held the pause.
    assert summary.outcome == "finished" and summary.stalls >= 1
    starts = [e for e in seen if e.kind == "stall_start"]
    ends = [e for e in seen if e.kind == "stall_end"]
    assert len(starts) == len(ends) == summary.stalls
    assert sum(e.data["duration"] for e in ends) == pytest.approx(summary.stall_seconds, abs=0.01)
    # The first stall, on the clock, lasted its duration plus the 1.5 s paused.
    assert ends[0].t - starts[0].t - ends[0].data["duration"] == pytest.approx(1.5, abs=0.25)


def test_pause_and_resume_after_the_end_do_nothing(cluster, track):
    session, _ = play(cluster, track)
    session.stop()
    session.wait(10)
    assert not session.pause() and not session.resume()
