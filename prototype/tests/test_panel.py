"""The web panel's server (issue #12): routes, guards and the playback it drives.

Runs on the in-memory cluster with real ffmpeg, a fake system and headless
output at 8x, over real HTTP on a free loopback port.
"""

import http.client
import json
import shutil
import subprocess
import threading
import time

import pytest

from dtn.client import Client
from dtn.config import ClientConfig, ConfigError, load_panel_port
from dtn.fake_cluster import FakeCluster
from dtn.panel import ORDER_HEADER, Panel, _is_loopback, make_server
from dtn.playback import HeadlessOutput

pytestmark = pytest.mark.skipif(shutil.which("ffmpeg") is None, reason="ffmpeg is not installed")

META = {"title": "Tono", "artist": "Prueba", "license": "CC0-1.0"}


class FakeSystem:
    def __init__(self, stores):
        self.stores = tuple(stores)
        self.calls = []
        self.down = set()

    def status(self):
        return {s: (f"ActorDiedError: {s} is gone" if s in self.down else {"store": s, "objects": 1})
                for s in self.stores}

    def frozen(self):
        return sorted(self.down)

    def crash(self, store):
        self.calls.append(("crash", store))
        return 4242

    def freeze(self, store):
        self.calls.append(("freeze", store))
        self.down.add(store)
        return 4243

    def resume(self, store):
        self.calls.append(("resume", store))
        was = store in self.down
        self.down.discard(store)
        return 4243 if was else None

    def corrupt(self, store, obj_id):
        self.calls.append(("corrupt", store, obj_id))
        return True

    def repair(self):
        self.calls.append(("repair",))
        return {"op_id": "r1", "copies_made": 0}

    def last_repair(self):
        return None


@pytest.fixture(scope="module")
def tone_bytes(tmp_path_factory):
    path = tmp_path_factory.mktemp("audio") / "tone.flac"
    subprocess.run(["ffmpeg", "-loglevel", "error", "-y", "-f", "lavfi", "-i", "sine=frequency=440:duration=20",
                    str(path)], check=True)
    return path.read_bytes()


@pytest.fixture
def env():
    cluster = FakeCluster()
    system = FakeSystem(cluster.stores)
    panel = Panel(Client(cluster, ClientConfig()), system, output_factory=lambda: HeadlessOutput(speed=8))
    server = make_server(panel, 0)
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    yield panel, system, server.server_address[1], cluster
    panel.close()
    server.shutdown()
    server.server_close()


def request(port, method, path, body=None, *, headers=None, order=True, host=None):
    conn = http.client.HTTPConnection("127.0.0.1", port, timeout=60)
    h = {"Host": host or f"127.0.0.1:{port}"}
    if order:
        h[ORDER_HEADER] = "1"
    if isinstance(body, dict):
        body = json.dumps(body).encode()
        h["Content-Type"] = "application/json"
    h.update(headers or {})
    conn.request(method, path, body=body, headers=h)
    resp = conn.getresponse()
    raw = resp.read()
    conn.close()
    ctype = resp.getheader("Content-Type", "")
    return resp.status, (json.loads(raw) if ctype.startswith("application/json") else raw), resp


def upload(port, data, **meta):
    from urllib.parse import urlencode
    q = urlencode({**META, **meta, "filename": "tone.flac"})
    return request(port, "POST", f"/api/upload?{q}", data)


def wait_until(predicate, timeout=60):
    end = time.monotonic() + timeout
    while time.monotonic() < end:
        value = predicate()
        if value:
            return value
        time.sleep(0.05)
    raise AssertionError("timed out")


# --- the page ----------------------------------------------------------------


def test_serves_the_page_and_its_script(env):
    _, _, port, _ = env
    status, body, resp = request(port, "GET", "/", order=False)
    assert status == 200 and b"<html" in body and resp.getheader("Content-Type").startswith("text/html")
    assert "default-src 'self'" in resp.getheader("Content-Security-Policy")
    status, body, _ = request(port, "GET", "/panel.js", order=False)
    assert status == 200 and b"fetch" in body


# --- only this machine ---------------------------------------------------------


def test_listens_only_on_loopback(env):
    panel = env[0]
    server = make_server(panel, 0)
    try:
        assert server.server_address[0] == "127.0.0.1"
    finally:
        server.server_close()


@pytest.mark.parametrize("address,ok", [("127.0.0.1", True), ("127.5.5.5", True), ("::1", True),
                                         ("192.168.1.20", False), ("10.0.0.1", False), ("8.8.8.8", False),
                                         ("not an address", False)])
def test_only_loopback_addresses_are_accepted(address, ok):
    assert _is_loopback(address) is ok


def test_a_foreign_host_header_is_refused(env):
    """A web page that points its own name at 127.0.0.1 (DNS rebinding) sends its name as Host."""
    _, _, port, _ = env
    status, doc, _ = request(port, "GET", "/api/tracks", order=False, host=f"evil.example:{port}")
    assert status == 403 and doc["error"] == "Forbidden"
    status, _, _ = request(port, "GET", "/api/tracks", order=False, host=f"localhost:{port}")
    assert status == 200


def test_an_order_without_the_panel_header_is_refused(env):
    """What a cross-site form or a link could send: no custom header."""
    _, system, port, _ = env
    status, doc, _ = request(port, "POST", "/api/system/crash", {"store": "store-1"}, order=False)
    assert status == 403 and "X-DTN-Panel" in doc["message"]
    assert system.calls == []


def test_cross_site_preflight_gets_no_permission(env):
    _, _, port, _ = env
    status, _, resp = request(port, "OPTIONS", "/api/system/crash", order=False,
                              headers={"Origin": "https://evil.example", "Access-Control-Request-Method": "POST"})
    assert status == 405 and resp.getheader("Access-Control-Allow-Origin") is None


# --- listen: upload, find, play, stop, withdraw ---------------------------------


def test_upload_find_play_stop_and_withdraw(env, tone_bytes):
    panel, _, port, _ = env
    status, doc, _ = upload(port, tone_bytes)
    assert status == 200
    track_id = doc["track_id"]

    status, doc, _ = request(port, "GET", "/api/tracks?q=tono", order=False)
    assert status == 200 and doc["complete"] and [t["track_id"] for t in doc["tracks"]] == [track_id]

    status, doc, _ = request(port, "POST", "/api/play", {"track_id": track_id})
    assert status == 200 and doc["op_id"]
    wait_until(lambda: request(port, "GET", "/api/playback", order=False)[1]["session"]["status"]["state"]
               == "playing")
    status, doc, _ = request(port, "POST", "/api/stop")
    assert status == 200 and doc["summary"]["outcome"] == "stopped"
    session = panel._session
    assert session._decoder.poll() is not None  # ffmpeg released
    assert session._output._stop.is_set()  # audio output closed

    status, doc, _ = request(port, "POST", "/api/withdraw", {"track_id": track_id, "reason": "licencia dudosa"})
    assert status == 200 and doc == {"withdrawn": track_id}
    assert request(port, "GET", "/api/tracks?q=", order=False)[1]["tracks"] == []


def test_the_page_gets_the_same_events_as_dtn_play_json(env, tone_bytes):
    """Read in chunks with ``since``, the events are the session's, in order,
    each exactly what ``dtn play --json`` prints (``PlaybackEvent.as_dict``)."""
    panel, _, port, _ = env
    track_id = upload(port, tone_bytes)[1]["track_id"]
    request(port, "POST", "/api/play", {"track_id": track_id})
    got, since = [], 0
    while True:
        doc = request(port, "GET", f"/api/playback?since={since}", order=False)[1]
        got += doc["events"]
        since = doc["next"]
        if doc["session"]["summary"] is not None and since == len(panel._session.events):
            break
        time.sleep(0.05)
    session = panel._session
    assert got == [e.as_dict() for e in session.events]
    assert doc["session"]["summary"]["outcome"] == "finished"
    kinds = [e["event"] for e in got]
    assert kinds.count("segment_received") == len(doc["session"]["segments"])


def test_playback_view_shows_segments_and_who_is_preferred(env, tone_bytes):
    panel, _, port, _ = env
    track_id = upload(port, tone_bytes)[1]["track_id"]
    request(port, "POST", "/api/play", {"track_id": track_id})
    doc = request(port, "GET", "/api/playback", order=False)[1]["session"]
    segs = doc["segments"]
    assert [s["index"] for s in segs] == list(range(len(segs)))
    assert all(s["preferred"] in panel.system.stores for s in segs)
    assert all(sorted(s["order"]) == sorted(panel.system.stores) and s["order"][0] == s["preferred"] for s in segs)
    remaining = len(segs) - doc["status"]["requested_segments"]
    assert sum(doc["pending_by_preferred"].values()) == remaining
    assert doc["track"]["title"] == "Tono"


def test_playing_another_track_stops_the_first(env, tone_bytes):
    panel, _, port, _ = env
    first = upload(port, tone_bytes)[1]["track_id"]
    second = upload(port, tone_bytes, title="Otro tono")[1]["track_id"]
    request(port, "POST", "/api/play", {"track_id": first})
    session = panel._session
    request(port, "POST", "/api/play", {"track_id": second})
    assert session.wait(10).outcome == "stopped"
    assert panel._session.track_id == second


# --- contract errors: clear message and op_id ----------------------------------


def test_contract_errors_carry_class_message_and_op_id(env, tone_bytes):
    _, _, port, _ = env
    status, doc, _ = request(port, "POST", "/api/play", {"track_id": "a" * 64})
    assert status in (404, 503) and doc["error"] in ("NotFound", "Unavailable") and doc["op_id"]

    status, doc, _ = request(port, "POST", "/api/play", {"track_id": "nope"})
    assert status == 400 and doc["error"] == "Invalid" and doc["message"]

    track_id = upload(port, tone_bytes)[1]["track_id"]
    status, doc, _ = request(port, "POST", "/api/withdraw", {"track_id": track_id, "reason": "  "})
    assert status == 400 and doc["error"] == "Invalid"

    status, doc, _ = upload(port, tone_bytes, license="")
    assert status == 400 and doc["error"] == "Invalid"


def test_malformed_requests_are_bad_requests_not_crashes(env):
    _, _, port, _ = env
    status, doc, _ = request(port, "POST", "/api/play", b"not json", headers={"Content-Type": "application/json"})
    assert status == 400 and doc["error"] == "BadRequest"
    status, doc, _ = request(port, "POST", "/api/play", {})
    assert status == 400 and "track_id" in doc["message"]
    status, doc, _ = request(port, "POST", "/api/stop")
    assert status == 400 and "nothing" in doc["message"]
    status, doc, _ = request(port, "GET", "/api/playback?since=x", order=False)
    assert status == 400
    status, doc, _ = request(port, "GET", "/api/nothing", order=False)
    assert status == 404


def test_withdrawn_track_cannot_be_played(env, tone_bytes):
    _, _, port, _ = env
    track_id = upload(port, tone_bytes)[1]["track_id"]
    request(port, "POST", "/api/withdraw", {"track_id": track_id, "reason": "prueba"})
    status, doc, _ = request(port, "POST", "/api/play", {"track_id": track_id})
    assert status == 404 and doc["error"] == "NotFound" and doc["op_id"]


# --- system --------------------------------------------------------------------


def test_system_view_crash_freeze_resume_and_repair(env):
    _, system, port, _ = env
    assert request(port, "POST", "/api/system/freeze", {"store": "store-2"})[1] == {"store": "store-2", "pid": 4243}
    view = request(port, "GET", "/api/system", order=False)[1]
    assert view["stores"]["store-2"]["ok"] is False and view["frozen"] == ["store-2"]
    assert view["stores"]["store-1"]["ok"] is True and view["replicas"] == 3
    assert request(port, "POST", "/api/system/resume", {"store": "store-2"})[1]["pid"] == 4243
    assert request(port, "POST", "/api/system/resume", {"store": "store-2"})[1]["pid"] is None
    assert request(port, "POST", "/api/system/crash", {"store": "store-1"})[1] == {"store": "store-1", "pid": 4242}
    assert request(port, "POST", "/api/system/repair")[1]["report"]["op_id"] == "r1"
    assert system.calls == [("freeze", "store-2"), ("resume", "store-2"), ("resume", "store-2"),
                            ("crash", "store-1"), ("repair",)]


def test_damage_a_copy_of_a_segment_still_to_be_requested(env, tone_bytes):
    panel, system, port, _ = env
    status, doc, _ = request(port, "POST", "/api/system/corrupt", {"store": "store-1"})
    assert status == 400 and "play a track first" in doc["message"]
    track_id = upload(port, tone_bytes)[1]["track_id"]
    request(port, "POST", "/api/play", {"track_id": track_id})
    request(port, "POST", "/api/pause")  # keep segments pending while we choose
    view = request(port, "GET", "/api/playback", order=False)[1]["session"]
    pending = view["segments"][view["status"]["requested_segments"]:]
    store = pending[0]["preferred"]
    status, doc, _ = request(port, "POST", "/api/system/corrupt", {"store": store})
    assert status == 200 and doc["segment"] == pending[0]["index"] and doc["object"] == pending[0]["id"]
    assert system.calls[-1] == ("corrupt", store, pending[0]["id"])


def test_unknown_store_is_refused(env):
    _, system, port, _ = env
    status, doc, _ = request(port, "POST", "/api/system/crash", {"store": "store-9; rm -rf /"})
    assert status == 400 and system.calls == []


# --- configuration ---------------------------------------------------------------


def test_panel_port_is_read_from_the_environment():
    assert load_panel_port({}) == 8410
    assert load_panel_port({"DTN_PANEL_PORT": "9000"}) == 9000
    for bad in ("0", "70000", "abc"):
        with pytest.raises(ConfigError):
            load_panel_port({"DTN_PANEL_PORT": bad})


def test_pause_and_resume_from_the_panel(env, tone_bytes):
    _, _, port, _ = env
    track_id = upload(port, tone_bytes)[1]["track_id"]
    request(port, "POST", "/api/play", {"track_id": track_id})
    wait_until(lambda: request(port, "GET", "/api/playback", order=False)[1]["session"]["status"]["state"]
               == "playing")
    assert request(port, "POST", "/api/pause")[1] == {"paused": True}
    first = request(port, "GET", "/api/playback", order=False)[1]["session"]["status"]
    time.sleep(0.5)
    second = request(port, "GET", "/api/playback", order=False)[1]["session"]["status"]
    assert first["state"] == second["state"] == "paused"
    assert first["position_seconds"] == second["position_seconds"]
    assert request(port, "POST", "/api/resume")[1] == {"resumed": True}
    assert request(port, "POST", "/api/resume")[1] == {"resumed": False}
    events = [e["event"] for e in request(port, "GET", "/api/playback", order=False)[1]["events"]]
    assert events.count("paused") == 1 and events.count("resumed") == 1


def test_pause_with_nothing_playing_is_a_bad_request(env):
    _, _, port, _ = env
    status, doc, _ = request(port, "POST", "/api/pause")
    assert status == 400 and "nothing" in doc["message"]


def test_every_fault_provoked_is_logged(env, caplog):
    """Principle P8: each injected fault is in the log, with its time."""
    _, _, port, _ = env
    with caplog.at_level("INFO", logger="dtn.panel"):
        request(port, "POST", "/api/system/crash", {"store": "store-1"})
        request(port, "POST", "/api/system/freeze", {"store": "store-2"})
        request(port, "POST", "/api/system/resume", {"store": "store-2"})
    faults = [r.getMessage() for r in caplog.records if r.getMessage().startswith("fault ")]
    assert faults == ["fault crash store=store-1 pid=4242 (SIGKILL)", "fault freeze store=store-2 pid=4243 (SIGSTOP)",
                      "fault resume store=store-2 pid=4243 (SIGCONT)"]


def test_orders_are_logged_on_arrival_and_answer(env, caplog):
    """Principle P7: who receives a request logs its arrival and its answer."""
    _, _, port, _ = env
    with caplog.at_level("INFO", logger="dtn.panel"):
        request(port, "POST", "/api/stop")
    lines = [r.getMessage() for r in caplog.records if r.getMessage().startswith(("request", "answer"))]
    assert lines == ["request POST /api/stop", "answer POST /api/stop 400 BadRequest op=None"]
