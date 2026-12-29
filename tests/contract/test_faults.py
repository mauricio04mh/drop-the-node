"""Stores that do not answer (contract § 4, and the NotFound/Unavailable rule
of § 3.3). Each version freezes a store with its own tool (README.md); the
checks only use dtn --json."""

from itertools import combinations

import pytest

from cli import NOT_FOUND, OK, SHORT, STORES, UNAVAILABLE

pytestmark = [
    pytest.mark.faults,
    # Intermittent, so not strict: some runs pass anyway.
    pytest.mark.known_defect(
        "with frozen stores, Ray can turn the prototype's exit code into 1 when dtn exits with calls still "
        "pending; fixed in fix/contract-findings",
        target="prototype",
        strict=False,
    ),
]


def test_with_two_stores_down_everything_works(dtn, faults, audio, tag):
    before = dtn.upload(audio(), f"Antes {tag}", "Ana").json()["track_id"]
    faults.freeze("store-1", "store-2")
    up = dtn.upload(audio(), f"Durante {tag}", "Ana", extra_env=SHORT)
    assert up.code == OK, up
    body = dtn.search(tag, extra_env=SHORT).json()
    assert body["complete"] is True, body
    assert sorted(body["unreachable"]) == ["store-1", "store-2"]
    assert {t["track_id"] for t in body["tracks"]} == {before, up.json()["track_id"]}
    play = dtn.play(before, extra_env=SHORT)
    assert play.code == OK, play
    assert play.lines()[-1]["summary"]["outcome"] == "finished"
    assert dtn.withdraw(before, extra_env=SHORT).code == OK


def test_with_three_stores_down_search_says_it_is_incomplete(dtn, faults, uploaded, tag):
    faults.freeze("store-1", "store-2", "store-3")
    r = dtn.search(tag, extra_env=SHORT)
    assert r.code == OK, "search never ends with an error for lack of stores"
    body = r.json()
    assert body["complete"] is False
    assert sorted(body["unreachable"]) == ["store-1", "store-2", "store-3"]


def test_with_three_stores_down_writes_are_unavailable(dtn, faults, uploaded, audio, tag):
    faults.freeze("store-1", "store-2", "store-3")
    up = dtn.upload(audio(), f"Incierta {tag}", "Ana", extra_env=SHORT)
    assert up.code == UNAVAILABLE, up
    assert up.error()["error"] == "Unavailable"
    w = dtn.withdraw(uploaded[0], extra_env=SHORT)
    assert w.code == UNAVAILABLE, w


def test_repeating_an_upload_after_unavailable_completes_it(dtn, faults, audio, tag):
    """§ 2.2 and § 3.1, Semántica: after Unavailable, the same upload again is safe and completes it."""
    f = audio()
    faults.freeze("store-1", "store-2", "store-3")
    first = dtn.upload(f, f"Repetida {tag}", "Ana", extra_env=SHORT)
    assert first.code == UNAVAILABLE, first
    faults.resume_all()
    again = dtn.upload(f, f"Repetida {tag}", "Ana")
    assert again.code == OK, again
    assert [t["track_id"] for t in dtn.search(tag).json()["tracks"]] == [again.json()["track_id"]]


def test_repeating_a_withdrawal_after_unavailable_completes_it(dtn, faults, uploaded, tag):
    """§ 2.2 and § 3.4: after Unavailable, the same withdrawal again is safe and completes it."""
    faults.freeze("store-1", "store-2", "store-3")
    assert dtn.withdraw(uploaded[0], extra_env=SHORT).code == UNAVAILABLE
    faults.resume_all()
    assert dtn.withdraw(uploaded[0]).code == OK
    assert dtn.search(tag).json()["tracks"] == []


def test_not_found_needs_enough_answers(dtn, faults):
    """With fewer than N answers, a missing track is Unavailable, not NotFound."""
    assert dtn.play("d" * 64).code == NOT_FOUND
    faults.freeze("store-1", "store-2", "store-3")
    assert dtn.play("d" * 64, extra_env=SHORT).code == UNAVAILABLE
    assert dtn.withdraw("d" * 64, extra_env=SHORT).code == UNAVAILABLE


def test_with_no_store_answering_search_is_empty_and_incomplete(dtn, faults, uploaded, tag):
    """§ 3.2: "Si no responde ningún almacén, devuelve una lista vacía con complete = false"."""
    faults.freeze(*STORES)
    r = dtn.search(tag, extra_env=SHORT)
    assert r.code == OK, r
    body = r.json()
    assert body["tracks"] == [] and body["complete"] is False
    assert sorted(body["unreachable"]) == STORES


def test_play_fails_with_4_when_no_replica_answers(dtn, faults, audio, tag):
    """§ 3.3 and § 6: after DTN_GIVE_UP_SECONDS without a segment, failed and code 4."""
    tid = dtn.upload(audio(seconds=60), f"Se queda sin almacenes {tag}", "Ana").json()["track_id"]
    session = dtn.start_play(tid, extra_env={"DTN_GIVE_UP_SECONDS": "4"})
    session.wait_for("started")
    faults.freeze(*STORES)
    r = session.result()
    assert r.code == UNAVAILABLE, r
    s = r.lines()[-1]["summary"]
    assert s["outcome"] == "failed" and s["error"] == "Unavailable"
    assert any(x.get("event") == "failed" for x in r.lines())


def test_with_three_stores_down_a_track_plays_if_a_copy_of_each_object_answers(dtn, faults, audio, tag):
    """§ 4, row "3 o más": a track with a live copy of its manifest and of each
    segment plays, with withdrawal_checked = false; the others end Unavailable.

    Where the copies are is internal, so the test tries the 10 ways of freezing
    3 of the 5 stores. A 1-second track has 3 objects (manifest, initial
    segment, one segment), and some pair of stores always holds a copy of all
    three: any two sets of 3 stores out of 5 share one. So at least one try
    must play.
    """
    tid = dtn.upload(audio(seconds=1), f"Tres caídos {tag}", "Ana").json()["track_id"]
    played = 0
    for frozen in combinations(STORES, 3):
        faults.freeze(*frozen)
        r = dtn.play(tid, extra_env={**SHORT, "DTN_GIVE_UP_SECONDS": "3"})
        faults.resume_all()
        if r.code == OK:
            [started] = [x for x in r.lines() if x.get("event") == "started"]
            assert started["withdrawal_checked"] is False, (frozen, r)
            assert r.lines()[-1]["summary"]["outcome"] == "finished"
            played += 1
        else:
            assert r.code == UNAVAILABLE, (frozen, r)
    assert played >= 1, "no way of freezing 3 stores left a copy of every object"
