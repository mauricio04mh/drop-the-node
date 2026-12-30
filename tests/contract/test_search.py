"""search and list (contract § 3.2)."""

from cli import INVALID, OK


def test_the_result_has_tracks_complete_and_unreachable(dtn, uploaded, tag):
    tid, title, artist = uploaded
    r = dtn.search(tag)
    assert r.code == OK, r
    body = r.json()
    assert set(body) == {"tracks", "complete", "unreachable"}
    assert body["complete"] is True and body["unreachable"] == []
    [t] = body["tracks"]
    assert set(t) == {"track_id", "title", "artist", "duration", "license"}
    assert (t["track_id"], t["title"], t["artist"], t["license"]) == (tid, title, artist, "CC0-1.0")


def test_duration_is_computed_by_the_system(dtn, audio, tag):
    dtn.upload(audio(seconds=4), f"Corta {tag}", "Ana")
    [t] = dtn.search(tag).json()["tracks"]
    assert abs(t["duration"] - 4) < 0.1, t


def test_every_word_must_appear_in_title_or_artist(dtn, audio, tag):
    dtn.upload(audio(), f"Mar {tag}", "Lucía Gómez")
    dtn.upload(audio(), f"Montaña {tag}", "Lucía Pérez")
    titles = lambda *q: sorted(t["title"] for t in dtn.search(*q).json()["tracks"])  # noqa: E731
    assert titles(tag) == [f"Mar {tag}", f"Montaña {tag}"]
    assert titles(tag, "gómez") == [f"Mar {tag}"]
    assert titles(f"{tag} gómez") == [f"Mar {tag}"]  # one argument with two words
    assert titles(tag, "mar", "pérez") == []  # each word, not any word
    assert titles(tag, "luc") == [f"Mar {tag}", f"Montaña {tag}"]  # a word inside


def test_case_and_accents_do_not_matter(dtn, audio, tag):
    dtn.upload(audio(), f"Canción {tag}", "Ana")
    for q in ("CANCION", "cancíon", "canción", "CanCIÓN"):
        assert len(dtn.search(tag, q).json()["tracks"]) == 1, q


def test_list_is_search_without_text(dtn, uploaded):
    listed, searched = dtn.list(), dtn.search("")
    assert listed.code == searched.code == OK
    assert uploaded[0] in [t["track_id"] for t in listed.json()["tracks"]]
    # Other runs may add tracks in between: compare what both had then.
    a = {t["track_id"] for t in listed.json()["tracks"]}
    b = {t["track_id"] for t in searched.json()["tracks"]}
    assert a <= b


def test_order_is_artist_then_title_then_id(dtn, audio, tag):
    f = audio()
    for title, artist in [("B", "Zoe"), ("A", "Zoe"), ("C", "Ana")]:
        assert dtn.upload(audio(), f"{title} {tag}", artist).code == OK
    # Same title and artist, other audio: only the id tells them apart.
    dtn.upload(f, f"A {tag}", "Zoe")
    tracks = dtn.search(tag).json()["tracks"]
    keys = [(t["artist"], t["title"], t["track_id"]) for t in tracks]
    assert keys == sorted(keys)
    assert [t["artist"] for t in tracks][0] == "Ana"


def test_no_repeated_tracks(dtn, audio, tag):
    f = audio()
    for _ in range(3):
        dtn.upload(f, f"Repetida {tag}", "Ana")
    assert len(dtn.search(tag).json()["tracks"]) == 1


def test_a_query_over_200_characters_is_invalid(dtn):
    r = dtn.search("q" * 201)
    assert r.code == INVALID, r
    assert r.error()["error"] == "Invalid"


def test_withdrawn_tracks_are_not_listed(dtn, uploaded, tag):
    assert dtn.withdraw(uploaded[0]).code == OK
    body = dtn.search(tag).json()
    assert body["complete"] is True and body["tracks"] == []
    assert uploaded[0] not in [t["track_id"] for t in dtn.list().json()["tracks"]]
