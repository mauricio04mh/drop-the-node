"""Reference vectors from the prototype, for the native implementation's tests.

Both implementations must produce the same bytes and identifiers for the same
manifest or tombstone, the same placement order, and the same normalization
and search results. This script runs the prototype's pure functions (no Ray
needed) and writes what they return; the Go tests read the file and compare.

Usage, from the repository root:

    python3 -I native/tools/gen_vectors.py prototype native/testdata/prototype_vectors.json
"""

import base64
import hashlib
import json
import sys

prototype, out = sys.argv[1], sys.argv[2]
sys.path.insert(0, prototype)

from dtn import objects, placement  # noqa: E402


def h(text: str) -> str:
    return hashlib.sha256(text.encode()).hexdigest()


def b64(data: bytes) -> str:
    return base64.b64encode(data).decode()


TEXTS = [
    "Mar de Ana",
    "Canción de cuna",
    'Quote " and backslash \\',
    "Tabs\tnew\nlines\r and \b\f",
    "Control \x01\x1f and DEL \x7f",
    "<script>&amp;</script>",
    "Line sep   para sep  ",
    "Emoji 🎵 and CJK 音楽",
    "Ñandú – “comillas” ½",
]

manifests = []
for i, title in enumerate(TEXTS):
    segments = [objects.Segment(id=h(f"seg-{i}-{k}"), duration_ms=2000 + k) for k in range(3)]
    meta = objects.Metadata(title=title, artist=f"Artista {i} ñ", license=objects.LICENSES[i % len(objects.LICENSES)])
    m = objects.make_manifest(meta, init=h(f"init-{i}"), original=h(f"orig-{i}"), segments=segments)
    data = objects.encode_manifest(m)
    manifests.append(
        {
            "title": m.title,
            "artist": m.artist,
            "license": m.license,
            "init": m.init,
            "original": m.original,
            "segments": [{"id": s.id, "duration_ms": s.duration_ms} for s in m.segments],
            "bytes": b64(data),
            "id": hashlib.sha256(data).hexdigest(),
            "decodes": objects.decode_object(data) is not None,
        }
    )

tombstones = []
for i, reason in enumerate(TEXTS):
    t = objects.Tombstone(track_id=h(f"track-{i}"), original=h(f"orig-{i}"), reason=reason)
    data = objects.encode_tombstone(t)
    tombstones.append(
        {
            "track_id": t.track_id,
            "original": t.original,
            "reason": t.reason,
            "bytes": b64(data),
            "id": hashlib.sha256(data).hexdigest(),
            "decodes": objects.decode_object(data) is not None,
        }
    )

first = base64.b64decode(manifests[0]["bytes"])
decode_cases = [
    {"bytes": manifests[0]["bytes"], "kind": "manifest"},
    {"bytes": tombstones[0]["bytes"], "kind": "tombstone"},
    {"bytes": b64(first.replace(b'"version":1', b'"version":1.0')), "kind": None},
    {"bytes": b64(first.replace(b",", b", ", 1)), "kind": None},
    {"bytes": b64(first.replace(b'"type":"manifest"', b'"type":"other"')), "kind": None},
    {"bytes": b64(b"\x00\x00\x00\x1cftypiso6"), "kind": None},
    {"bytes": b64(b'{"not":"a manifest"}'), "kind": None},
    {"bytes": b64(json.dumps(json.loads(first), sort_keys=True, separators=(",", ":")).encode()), "kind": None},
]
for case in decode_cases:
    obj = objects.decode_object(base64.b64decode(case["bytes"]))
    actual = None if obj is None else ("manifest" if isinstance(obj, objects.Manifest) else "tombstone")
    assert actual == case["kind"], (case, actual)

stores = ["store-1", "store-2", "store-3", "store-4", "store-5"]
orders = [{"id": h(f"object-{i}"), "order": list(placement.placement_order(h(f"object-{i}"), stores))} for i in range(40)]

normalize = [
    {"input": s, "output": objects.normalize_text(s)}
    for s in [
        "  Café  ",
        "　Wide space　",
        "\x1cSeparators\x1f",
        " nbsp ",
        " line ",
        "​zero width​",
        "\x85next line\x85",
        "Ａｂｃ",
    ]
]

matches = []
for title, artist in [("Canción de Cuna", "José Ñúñez"), ("Straße", "ﬁve ﬂowers"), ("Ⅻ Ångström", "İstanbul")]:
    m = objects.Manifest(title=title, artist=artist, license="CC0-1.0", duration_ms=0, init=h("i"), original=h("o"), segments=())
    for query in ["", "cancion", "CUNA jose", "nunez", "strasse", "five", "flowers", "xii", "angstrom", "istanbul", "i̇stanbul", "nada", "  cuna　canción "]:
        matches.append({"title": title, "artist": artist, "query": query, "matches": objects.matches(m, query)})

with open(out, "w", encoding="utf-8") as f:
    json.dump(
        {
            "manifests": manifests,
            "tombstones": tombstones,
            "decode": decode_cases,
            "stores": stores,
            "orders": orders,
            "normalize": normalize,
            "matches": matches,
        },
        f,
        ensure_ascii=False,
        indent=1,
    )
    f.write("\n")
