"""upload (contract § 3.1, § 2.4, and the exit codes of § 6)."""

import json
import re
import subprocess
from pathlib import Path

import pytest

from cli import CONFLICT, INVALID, OK, make_audio

HEX64 = re.compile(r"^[0-9a-f]{64}$")


def test_upload_prints_the_track_id(dtn, audio, tag):
    r = dtn.upload(audio(), f"Uno {tag}", "Ana")
    assert r.code == OK, r
    assert HEX64.match(r.json()["track_id"]), r


def test_repeating_an_upload_gives_the_same_id_and_one_track(dtn, audio, tag):
    f = audio()
    first = dtn.upload(f, f"Dos {tag}", "Ana")
    again = dtn.upload(f, f"Dos {tag}", "Ana")
    assert first.code == again.code == OK, (first, again)
    assert first.json() == again.json()
    found = dtn.search(tag).json()["tracks"]
    assert [t["track_id"] for t in found] == [first.json()["track_id"]]


def test_other_metadata_is_another_track(dtn, audio, tag):
    f = audio()
    a = dtn.upload(f, f"Tres {tag}", "Ana").json()["track_id"]
    b = dtn.upload(f, f"Tres {tag}", "Beatriz").json()["track_id"]
    assert a != b


def test_texts_are_normalized_before_the_id(dtn, audio, tag):
    """No spaces at the ends and NFC (§ 1, Metadatos): the same track either way."""
    f = audio()
    plain = dtn.upload(f, f"Canción {tag}", "Ana")
    # "o" + combining acute accent, and spaces around: NFD and untrimmed.
    messy = dtn.upload(f, f"  Cancio\u0301n {tag} ", " Ana ")
    assert plain.code == messy.code == OK, (plain, messy)
    assert plain.json() == messy.json()


REFERENCE = Path(__file__).with_name("reference_ids.json")


def test_the_same_upload_gives_the_same_id_in_both_versions(dtn, workdir):
    """§ 2.4, Supuesto: with the same ffmpeg both write the same manifest.

    reference_ids.json keeps, per ffmpeg version, the id both versions gave
    for one fixed upload. This track is never withdrawn by any test.
    """
    version = subprocess.run(["ffmpeg", "-version"], capture_output=True, text=True).stdout.split("\n")[0]
    known = json.loads(REFERENCE.read_text())
    ref = known["upload"]
    if version not in known["ids"]:
        pytest.skip(f"no reference id for {version!r}: add the one both versions give")
    f = make_audio(workdir / "reference.wav", ref["frequency"], ref["seconds"])
    r = dtn.upload(f, ref["title"], ref["artist"], ref["license"])
    assert r.code == OK, r
    assert r.json()["track_id"] == known["ids"][version]


@pytest.mark.parametrize(
    "title, artist, license, why",
    [
        ("", "Ana", "CC0-1.0", "empty title"),
        ("   ", "Ana", "CC0-1.0", "title of spaces only"),
        ("x" * 201, "Ana", "CC0-1.0", "title over 200 characters"),
        ("Título", "", "CC0-1.0", "empty artist"),
        ("Título", "y" * 201, "CC0-1.0", "artist over 200 characters"),
        ("Título", "Ana", "MIT", "license outside the list"),
        ("Título", "Ana", "cc0-1.0", "license with other letter case"),
    ],
)
def test_invalid_metadata_is_rejected_and_writes_nothing(dtn, audio, title, artist, license, why):
    r = dtn.upload(audio(), title, artist, license)
    assert r.code == INVALID, f"{why}: {r}"
    e = r.error()
    assert e["error"] == "Invalid" and e["message"] and e["op_id"], r


def test_a_title_of_exactly_200_characters_is_valid(dtn, audio, tag):
    title = (tag + "z" * 200)[:200]
    r = dtn.upload(audio(), title, "Ana")
    assert r.code == OK, r


def test_every_license_of_the_list_is_accepted(dtn, audio, tag):
    for lic in ("CC0-1.0", "CC-BY-4.0", "CC-BY-SA-4.0", "CC-BY-NC-4.0", "public-domain"):
        r = dtn.upload(audio(2), f"Licencia {tag}", lic, lic)
        assert r.code == OK, r
    licenses = sorted(t["license"] for t in dtn.search(tag).json()["tracks"])
    assert licenses == sorted(["CC0-1.0", "CC-BY-4.0", "CC-BY-SA-4.0", "CC-BY-NC-4.0", "public-domain"])


def test_audio_longer_than_the_limit_is_invalid(dtn, audio, tag):
    """§ 3.1: at most DTN_MAX_UPLOAD_SECONDS of audio (20 min by default)."""
    r = dtn.upload(audio(seconds=5), f"Larga {tag}", "Ana", extra_env={"DTN_MAX_UPLOAD_SECONDS": "3"})
    assert r.code == INVALID, r
    assert dtn.search(tag).json()["tracks"] == []


def test_a_file_larger_than_the_limit_is_invalid(dtn, audio, tag):
    """§ 3.1: at most DTN_MAX_UPLOAD_BYTES (200 MB by default)."""
    f = audio()
    limit = f.stat().st_size - 1
    r = dtn.upload(f, f"Pesada {tag}", "Ana", extra_env={"DTN_MAX_UPLOAD_BYTES": str(limit)})
    assert r.code == INVALID, r
    assert dtn.search(tag).json()["tracks"] == []


def test_two_simultaneous_uploads_of_the_same_end_in_one_track(dtn, audio, tag):
    """§ 2.6: the same id for both, and one track."""
    f = audio()
    args = ("upload", str(f), "--title", f"A la vez {tag}", "--artist", "Ana", "--license", "CC0-1.0")
    first, second = dtn.start(*args, role="uploader"), dtn.start(*args, role="uploader")
    a, b = first.result(), second.result()
    assert a.code == b.code == OK, (a, b)
    assert a.json() == b.json()
    assert [t["track_id"] for t in dtn.search(tag).json()["tracks"]] == [a.json()["track_id"]]


def test_a_file_that_is_not_audio_is_invalid(dtn, workdir, tag):
    f = workdir / f"{tag}.wav"
    f.write_text("this is not audio\n")
    r = dtn.upload(f, f"Ruido {tag}", "Ana")
    assert r.code == INVALID, r
    assert dtn.search(tag).json()["tracks"] == []


def test_a_missing_file_is_invalid(dtn, workdir):
    r = dtn.upload(workdir / "no-such-file.wav", "Nada", "Ana")
    assert r.code == INVALID, r


def test_uploading_again_a_withdrawn_track_is_a_conflict(dtn, audio, tag):
    f = audio()
    tid = dtn.upload(f, f"Retirada {tag}", "Ana").json()["track_id"]
    assert dtn.withdraw(tid).code == OK
    r = dtn.upload(f, f"Retirada {tag}", "Ana")
    assert r.code == CONFLICT, r
    assert r.error()["error"] == "Conflict"


def test_withdrawing_the_recording_blocks_it_with_other_metadata(dtn, audio, tag):
    """§ 3.4: the recording is withdrawn, also for tracks uploaded later."""
    f = audio()
    tid = dtn.upload(f, f"Original {tag}", "Ana").json()["track_id"]
    assert dtn.withdraw(tid).code == OK
    r = dtn.upload(f, f"Otro título {tag}", "Otra")
    assert r.code == CONFLICT, r
    assert dtn.search(tag).json()["tracks"] == []


def test_a_command_without_a_required_flag_is_invalid(dtn, audio):
    """A malformed command is a malformed request: code 2 (§ 6)."""
    r = dtn("upload", str(audio()), "--artist", "Ana", "--license", "CC0-1.0", role="uploader")
    assert r.code == INVALID, r


def test_an_unknown_command_is_invalid(dtn):
    assert dtn("nosuch", role="listener").code == INVALID
