"""Uploads a file with the prototype's client to its in-memory cluster and
prints the track id, to compare it with the one of the native client. Needs
ffmpeg but not Ray.

    python3 -B tools/prototype_upload.py ../prototype FILE TITLE ARTIST LICENSE
"""

import sys

sys.path.insert(0, sys.argv[1])

from dtn.client import Client  # noqa: E402
from dtn.fake_cluster import FakeCluster  # noqa: E402

file, title, artist, license = sys.argv[2:6]
print(Client(FakeCluster()).upload(file, {"title": title, "artist": artist, "license": license}))
