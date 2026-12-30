"""play --headless (contract § 3.3, and its exit codes in § 6)."""

import signal

import pytest

from cli import INVALID, NOT_FOUND, OK

EVENTS = {"started", "segment_received", "source_switch", "stall_start", "stall_end", "finished", "failed",
          "paused", "resumed", "stopped"}


@pytest.fixture
def played(dtn, uploaded):
    r = dtn.play(uploaded[0])
    assert r.code == OK, r
    lines = r.lines()
    return uploaded[0], [x for x in lines if "event" in x], [x["summary"] for x in lines if "summary" in x]


def test_play_ends_with_finished_and_one_summary(played):
    tid, events, summaries = played
    assert events[-1]["event"] == "finished"
    [s] = summaries
    assert s["track_id"] == tid and s["outcome"] == "finished"
    assert s["segments_delivered"] == s["segments_total"] > 0
    # A finished session has no error. The native version leaves the key out.
    assert s.get("error") is None and s.get("message") is None


def test_every_event_has_its_name_time_segment_and_op_id(played):
    _, events, summaries = played
    op = summaries[0]["op_id"]
    assert op
    for e in events:
        assert e["event"] in EVENTS, e
        assert {"t", "segment", "op_id"} <= set(e), e
        assert e["op_id"] == op, e
    times = [e["t"] for e in events]
    assert times == sorted(times), "events come in order of their time"


def test_started_comes_once_with_the_withdrawal_checked(played):
    _, events, summaries = played
    starts = [e for e in events if e["event"] == "started"]
    assert len(starts) == 1
    assert starts[0]["withdrawal_checked"] is True and starts[0]["time_to_start"] >= 0
    assert summaries[0]["withdrawal_checked"] is True


def test_every_segment_arrives_once_and_names_its_store(played):
    _, events, summaries = played
    s = summaries[0]
    got = [e for e in events if e["event"] == "segment_received"]
    assert sorted(e["segment"] for e in got) == list(range(s["segments_total"]))
    assert all(e["store"].startswith("store-") and e["wait_ms"] >= 0 for e in got)
    assert sum(s["segments_by_store"].values()) == s["segments_total"]


def test_the_summary_has_the_evidence_of_the_experiments(played):
    s = played[2][0]
    for key in ("time_to_start", "stalls", "stall_seconds", "source_switches", "segments_by_store"):
        assert key in s, key
    assert s["stalls"] == sum(1 for e in played[1] if e["event"] == "stall_start")


def test_playing_an_id_with_another_shape_is_invalid(dtn):
    for bad in ("abc", "E" * 64, "0" * 63):
        r = dtn.play(bad)
        assert r.code == INVALID, r


def test_playing_a_track_nobody_has_is_not_found(dtn):
    r = dtn.play("f" * 64)
    assert r.code == NOT_FOUND, r
    e = r.error()
    assert e["error"] == "NotFound" and e["op_id"]


def test_a_withdrawn_track_does_not_start(dtn, uploaded):
    assert dtn.withdraw(uploaded[0]).code == OK
    r = dtn.play(uploaded[0])
    assert r.code == NOT_FOUND, r
    assert not any(x.get("event") == "started" for x in r.lines())


def test_not_found_says_whether_the_track_is_withdrawn(dtn, uploaded):
    """§ 3.3: "El error indica cuál de los dos casos es". Both versions say it
    only in the message."""
    missing = dtn.play("f" * 64).error()["message"]
    assert dtn.withdraw(uploaded[0], "motivo de prueba").code == OK
    withdrawn = dtn.play(uploaded[0]).error()["message"]
    assert "withdrawn" in withdrawn and "motivo de prueba" in withdrawn
    assert "withdrawn" not in missing


def test_ctrl_c_stops_the_session_with_130(dtn, audio, tag):
    """§ 6: 130 if stopped with Ctrl-C; the summary says it was stopped."""
    tid = dtn.upload(audio(seconds=30), f"Larga {tag}", "Ana").json()["track_id"]
    session = dtn.start_play(tid)
    session.wait_for("started")
    session.process.send_signal(signal.SIGINT)
    r = session.result()
    assert r.code == 130, r
    assert r.lines()[-1]["summary"]["outcome"] == "stopped"
