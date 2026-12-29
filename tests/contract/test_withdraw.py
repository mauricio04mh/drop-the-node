"""withdraw (contract § 3.4), and permissions (§ 2.7), which only the native
version has."""

import pytest

from cli import FORBIDDEN, INVALID, NOT_FOUND, OK


def test_withdraw_answers_ok(dtn, uploaded):
    r = dtn.withdraw(uploaded[0])
    assert r.code == OK, r
    assert r.json()  # both print one object; what it holds is not in the contract


def test_withdrawing_twice_is_ok_and_changes_nothing(dtn, uploaded, tag):
    assert dtn.withdraw(uploaded[0]).code == OK
    again = dtn.withdraw(uploaded[0], "otra vez")
    assert again.code == OK, again
    assert dtn.search(tag).json()["tracks"] == []


def test_withdrawing_the_recording_withdraws_every_track_of_it(dtn, audio, tag):
    f = audio()
    a = dtn.upload(f, f"Una {tag}", "Ana").json()["track_id"]
    b = dtn.upload(f, f"Otra {tag}", "Ana").json()["track_id"]
    assert dtn.withdraw(a).code == OK
    assert dtn.search(tag).json()["tracks"] == []
    assert dtn.play(b).code == NOT_FOUND
    # b is already covered: withdrawing it too writes nothing and is ok.
    assert dtn.withdraw(b).code == OK


@pytest.mark.parametrize(
    "track_id, reason, why",
    [
        ("abc", "motivo", "id with another shape"),
        ("A" * 64, "motivo", "id in capitals"),
        (None, "", "empty reason"),
        (None, "   ", "reason of spaces only"),
        (None, "r" * 201, "reason over 200 characters"),
    ],
)
def test_invalid_withdrawals(dtn, uploaded, tag, track_id, reason, why):
    r = dtn.withdraw(track_id or uploaded[0], reason)
    assert r.code == INVALID, f"{why}: {r}"
    assert r.error()["error"] == "Invalid"
    assert len(dtn.search(tag).json()["tracks"]) == 1, "nothing was withdrawn"


def test_a_reason_of_exactly_200_characters_is_valid(dtn, uploaded):
    assert dtn.withdraw(uploaded[0], "r" * 200).code == OK


def test_withdrawing_a_track_nobody_has_is_not_found(dtn):
    r = dtn.withdraw("e" * 64)
    assert r.code == NOT_FOUND, r
    assert r.error()["op_id"]


def test_withdrawing_during_playback_does_not_interrupt_it(dtn, audio, tag):
    """§ 2.6 and § 3.3, Semántica: the session ends normally."""
    tid = dtn.upload(audio(seconds=12), f"Sonando {tag}", "Ana").json()["track_id"]
    session = dtn.start_play(tid)
    session.wait_for("started")
    assert dtn.withdraw(tid, "durante la reproducción").code == OK
    r = session.result()
    assert r.code == OK, r
    s = r.lines()[-1]["summary"]
    assert s["outcome"] == "finished" and s["segments_delivered"] == s["segments_total"]
    assert dtn.play(tid).code == NOT_FOUND, "a new session does not start"


# ---------------------------------------------------------------------------
# Expected differences: only the native version has them.

ONLY_TRACK = "withdrawing only one track (§ 3.4, --only-track)"
ROLES = "permissions and the Forbidden error (§ 2.1, § 2.7)"


@pytest.mark.native_only(ONLY_TRACK)
def test_only_track_leaves_the_rest_of_the_recording(dtn, audio, tag):
    f = audio()
    bad = dtn.upload(f, f"Título mal escrito {tag}", "Ana").json()["track_id"]
    other = dtn.upload(f, f"Otra edición {tag}", "Ana").json()["track_id"]
    r = dtn.withdraw(bad, "metadatos mal escritos", "--only-track")
    assert r.code == OK, r
    assert [t["track_id"] for t in dtn.search(tag).json()["tracks"]] == [other]
    assert dtn.play(bad).code == NOT_FOUND
    # The same recording can be uploaded again with other metadata...
    fixed = dtn.upload(f, f"Título bien escrito {tag}", "Ana")
    assert fixed.code == OK, fixed
    # ...but that track itself cannot come back.
    assert dtn.upload(f, f"Título mal escrito {tag}", "Ana").code == 5


@pytest.mark.native_only(ONLY_TRACK)
def test_only_track_after_the_recording_is_ok(dtn, uploaded):
    """Withdrawing the recording covers withdrawing only the track (§ 3.4, step 2)."""
    assert dtn.withdraw(uploaded[0]).code == OK
    assert dtn.withdraw(uploaded[0], "x", "--only-track").code == OK


@pytest.mark.native_only(ONLY_TRACK)
def test_the_recording_after_only_track_still_withdraws_it(dtn, audio, tag):
    f = audio()
    a = dtn.upload(f, f"Una {tag}", "Ana").json()["track_id"]
    dtn.upload(f, f"Otra {tag}", "Ana")
    assert dtn.withdraw(a, "x", "--only-track").code == OK
    assert len(dtn.search(tag).json()["tracks"]) == 1
    assert dtn.withdraw(a, "sin licencia").code == OK
    assert dtn.search(tag).json()["tracks"] == []


@pytest.mark.prototype_only(ONLY_TRACK)
def test_the_prototype_does_not_know_only_track(dtn, uploaded, tag):
    """If this fails, the prototype learnt --only-track: update README.md."""
    r = dtn.withdraw(uploaded[0], "x", "--only-track")
    assert r.code == INVALID, r
    assert len(dtn.search(tag).json()["tracks"]) == 1


@pytest.mark.native_only(ROLES)
@pytest.mark.parametrize("role", ["listener", "uploader", "admin"])
def test_only_a_curator_may_withdraw(dtn, uploaded, tag, role):
    r = dtn("withdraw", uploaded[0], "--reason", "x", role=role)
    assert r.code == FORBIDDEN, r
    assert r.error()["error"] == "Forbidden"
    assert len(dtn.search(tag).json()["tracks"]) == 1, "nothing was withdrawn"


@pytest.mark.native_only(ROLES)
@pytest.mark.parametrize("role", ["listener", "curator", "admin"])
def test_only_an_uploader_may_upload(dtn, audio, tag, role):
    f = audio()
    r = dtn("upload", str(f), "--title", f"Prohibida {tag}", "--artist", "Ana", "--license", "CC0-1.0", role=role)
    assert r.code == FORBIDDEN, r
    assert dtn.search(tag).json()["tracks"] == []


@pytest.mark.native_only(ROLES)
@pytest.mark.parametrize("role", ["listener", "uploader", "curator", "admin"])
def test_every_role_may_search_list_and_play(dtn, uploaded, tag, role):
    assert dtn("search", tag, role=role).code == OK
    assert dtn("list", role=role).code == OK
    assert dtn("play", uploaded[0], "--headless", role=role).code == OK
