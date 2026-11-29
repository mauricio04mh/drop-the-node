"""Local web panel: listen to music and watch the distributed system.

Decision «Cómo se usa el sistema desde un navegador». A layer over the client
library and ``dtn.admin``: the audio still plays and is measured in the
``play`` engine, in this process, through the computer's speakers; the page
shows and controls.

    python -m dtn.panel [--headless]     # then open http://127.0.0.1:8410

Only this machine can use it: it listens on the loopback interface, refuses
other addresses and foreign ``Host`` headers, and every order needs the
``X-DTN-Panel`` header, which another web page cannot send without the
panel's consent (it never gives it).
"""

from __future__ import annotations

import argparse
import ipaddress
import json
import logging
import sys
import tempfile
import threading
from collections import Counter
from dataclasses import asdict
from http import HTTPStatus
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from typing import Callable, Protocol
from urllib.parse import parse_qs, urlsplit

from dtn.client import Client
from dtn.config import ConfigError, StorageConfig
from dtn.errors import Conflict, DtnError, Invalid, NotFound, Unavailable
from dtn.placement import placement_order

log = logging.getLogger("dtn.panel")

STATIC = Path(__file__).with_name("panel_static")
ORDER_HEADER = "X-DTN-Panel"
HTTP_STATUS = {Invalid: 400, NotFound: 404, Conflict: 409, Unavailable: 503}
ENDED = ("finished", "failed", "stopped")


class BadRequest(Exception):
    """A request the panel itself cannot understand (not a contract error)."""


# ---------------------------------------------------------------------------
# The system view: what the panel needs from dtn.admin


class System(Protocol):
    stores: tuple[str, ...]

    def status(self) -> dict[str, dict | str]: ...
    def frozen(self) -> list[str]: ...
    def crash(self, store: str) -> int: ...
    def freeze(self, store: str) -> int: ...
    def resume(self, store: str) -> int | None: ...
    def corrupt(self, store: str, obj_id: str) -> bool: ...
    def repair(self) -> dict: ...
    def last_repair(self) -> dict | None: ...


class AdminSystem:
    """``System`` over ``dtn.admin``: the stores and the agent in Ray."""

    def __init__(self, config: StorageConfig, namespace: str):
        self.config = config
        self.namespace = namespace
        self.stores = tuple(config.store_names)

    def status(self):
        from dtn import admin
        return admin.status(self.config, namespace=self.namespace, timeout=2.0)

    def frozen(self):
        from dtn import admin
        return admin.frozen_stores(self.config)

    def crash(self, store):
        from dtn import admin
        return admin.crash_store(store, namespace=self.namespace)

    def freeze(self, store):
        from dtn import admin
        return admin.freeze_store(self.config, store, namespace=self.namespace)

    def resume(self, store):
        from dtn import admin
        return admin.resume_store(self.config, store)

    def corrupt(self, store, obj_id):
        from dtn import admin
        return admin.corrupt_copy(self.config, store, obj_id)

    def repair(self):
        from dtn import admin
        return admin.run_repair(namespace=self.namespace).as_dict()

    def last_repair(self):
        from dtn import admin
        report = admin.last_repair(namespace=self.namespace)
        return report.as_dict() if report else None


# ---------------------------------------------------------------------------
# The panel: everything the HTTP layer calls, testable without HTTP


def error_body(exc: Exception) -> tuple[int, dict]:
    """HTTP status and JSON body for an error: the contract class, its message and op_id."""
    if isinstance(exc, DtnError):
        status = next((code for cls, code in HTTP_STATUS.items() if isinstance(exc, cls)), 500)
        return status, {"error": type(exc).__name__, "message": exc.message, "op_id": exc.op_id}
    if isinstance(exc, BadRequest):
        return 400, {"error": "BadRequest", "message": str(exc), "op_id": None}
    if isinstance(exc, ConfigError):
        return 500, {"error": "ConfigError", "message": str(exc), "op_id": None}
    return 500, {"error": "InternalError", "message": repr(exc), "op_id": None}


class Panel:
    def __init__(self, client: Client, system: System, *, headless: bool = False,
                 output_factory: Callable[[], object] | None = None):
        self.client = client
        self.system = system
        self.headless = headless
        self.output_factory = output_factory
        self._lock = threading.Lock()
        self._session = None
        self._track: dict | None = None
        self._segments: list[dict] = []

    # --- tracks ----------------------------------------------------------

    def tracks(self, query: str) -> dict:
        result = self.client.search(query) if query.strip() else self.client.list()
        return {"tracks": [asdict(t) for t in result.tracks], "complete": result.complete,
                "unreachable": list(result.unreachable)}

    def upload(self, data: bytes, filename: str, metadata: dict) -> dict:
        suffix = Path(filename).suffix[:16] if filename else ""
        with tempfile.TemporaryDirectory(prefix="dtn-panel-") as tmp:
            path = Path(tmp) / f"upload{suffix}"
            path.write_bytes(data)
            return {"track_id": self.client.upload(path, metadata)}

    def withdraw(self, track_id: str, reason: str) -> dict:
        self.client.withdraw(track_id, reason)
        return {"withdrawn": track_id}

    # --- playback --------------------------------------------------------

    def play(self, track_id: str) -> dict:
        """Start playing ``track_id``. A track already playing is stopped first:
        there is one player, as in a music app."""
        with self._lock:
            previous = self._session
            if previous is not None:
                previous.stop()
            output = self.output_factory() if self.output_factory else None
            session = self.client.open_playback(track_id, headless=self.headless, output=output)
            m = session.manifest
            start = 0
            segments = []
            for i, seg in enumerate(m.segments):
                order = placement_order(seg.id, self.system.stores)
                # The whole order: the page works out which live store will serve each pending segment.
                segments.append({"index": i, "id": seg.id, "start": start / 1000,
                                 "duration": seg.duration_ms / 1000, "preferred": order[0], "order": order})
                start += seg.duration_ms
            self._session = session
            self._segments = segments
            self._track = {"track_id": track_id, "title": m.title, "artist": m.artist,
                           "duration": m.duration_ms / 1000, "license": m.license}
            session.start()
            return {"op_id": session.op_id}

    def _current(self):
        with self._lock:
            session = self._session
        if session is None:
            raise BadRequest("nothing is playing")
        return session

    def stop(self) -> dict:
        session = self._current()
        session.stop()
        return {"summary": session.wait(10).as_dict()}

    def pause(self) -> dict:
        return {"paused": self._current().pause()}

    def resume(self) -> dict:
        return {"resumed": self._current().resume()}

    def playback(self, since: int) -> dict:
        """The current session: its track, segments, status and the events from
        index ``since`` on, exactly as ``dtn play --json`` prints them."""
        with self._lock:
            session, track, segments = self._session, self._track, self._segments
        if session is None:
            return {"session": None, "events": [], "next": 0}
        events = session.events
        since = max(0, min(since, len(events)))
        status = session.status()
        ended = status["state"] in ENDED
        # The store first in the placement order of most segments not requested
        # yet: the one whose loss affects most reads from now on.
        pending = Counter(s["preferred"] for s in segments[status["requested_segments"]:])
        return {
            "session": {
                "op_id": session.op_id,
                "track": track,
                "status": status,
                "segments": segments,
                "pending_by_preferred": dict(pending),
                "summary": session.summary().as_dict() if ended else None,
            },
            "events": [e.as_dict() for e in events[since:]],
            "next": len(events),
        }

    def close(self) -> None:
        with self._lock:
            if self._session is not None:
                self._session.stop()

    # --- system ----------------------------------------------------------

    def system_view(self) -> dict:
        stores = {}
        for name, reply in self.system.status().items():
            stores[name] = {"ok": True, "reply": reply} if isinstance(reply, dict) else {"ok": False, "error": reply}
        try:
            repair = self.system.last_repair()
            repair_error = None
        except Exception as exc:  # noqa: BLE001 - shown, not fatal
            repair, repair_error = None, f"{type(exc).__name__}: {exc}"
        return {"stores": stores, "frozen": self.system.frozen(), "repair": repair,
                "repair_error": repair_error, "replicas": self.client.cluster.replicas}

    def _check_store(self, store: str) -> str:
        if store not in self.system.stores:
            raise BadRequest(f"unknown store {store!r}")
        return store

    # Every fault provoked is logged with its time (principle P8).

    def crash(self, store: str) -> dict:
        pid = self.system.crash(self._check_store(store))
        log.info("fault crash store=%s pid=%s (SIGKILL)", store, pid)
        return {"store": store, "pid": pid}

    def freeze_store(self, store: str) -> dict:
        pid = self.system.freeze(self._check_store(store))
        log.info("fault freeze store=%s pid=%s (SIGSTOP)", store, pid)
        return {"store": store, "pid": pid}

    def resume_store(self, store: str) -> dict:
        pid = self.system.resume(self._check_store(store))
        log.info("fault resume store=%s pid=%s (SIGCONT)", store, pid)
        return {"store": store, "pid": pid}

    def corrupt_store(self, store: str) -> dict:
        """Damage this store's copy of the next segment it would serve: the
        first pending segment of the track playing whose preferred store it
        is, so the damage is read soon and shows as a source switch."""
        self._check_store(store)
        with self._lock:
            session, segments = self._session, self._segments
        if session is None or session.status()["state"] in ENDED:
            raise BadRequest("play a track first: the copy damaged is one of its next segments")
        pending = segments[session.status()["requested_segments"]:]
        for seg in pending:
            if seg["preferred"] == store and self.system.corrupt(store, seg["id"]):
                log.info("fault corrupt store=%s segment=%s object=%s", store, seg["index"], seg["id"])
                return {"store": store, "segment": seg["index"], "object": seg["id"]}
        raise BadRequest(f"{store} is not the preferred store of any segment still to be requested")

    def repair(self) -> dict:
        return {"report": self.system.repair()}


# ---------------------------------------------------------------------------
# HTTP


def _is_loopback(address: str) -> bool:
    try:
        return ipaddress.ip_address(address.split("%")[0]).is_loopback
    except ValueError:
        return False


class Handler(BaseHTTPRequestHandler):
    server_version = "dtn-panel"
    panel: Panel  # set by make_server
    port: int

    def log_message(self, fmt, *args):  # route the access log through logging
        log.debug("%s %s", self.address_string(), fmt % args)

    # --- guards ----------------------------------------------------------

    def _allowed(self, order: bool) -> bool:
        if not _is_loopback(self.client_address[0]):
            self._send_json(403, {"error": "Forbidden", "message": "the panel only serves this machine",
                                  "op_id": None})
            return False
        host = (self.headers.get("Host") or "").lower()
        if host not in {f"127.0.0.1:{self.port}", f"localhost:{self.port}", f"[::1]:{self.port}"}:
            # Another name pointing here (DNS rebinding) would let a web page read the panel.
            self._send_json(403, {"error": "Forbidden", "message": "unexpected Host header", "op_id": None})
            return False
        if order and self.headers.get(ORDER_HEADER) != "1":
            # A plain form or a cross-site request cannot carry this header.
            self._send_json(403, {"error": "Forbidden", "message": f"orders need the {ORDER_HEADER} header",
                                  "op_id": None})
            return False
        return True

    # --- responses -------------------------------------------------------

    def _send(self, status: int, body: bytes, content_type: str) -> None:
        self.send_response(status)
        self.send_header("Content-Type", content_type)
        self.send_header("Content-Length", str(len(body)))
        self.send_header("Cache-Control", "no-store")
        self.send_header("X-Content-Type-Options", "nosniff")
        self.send_header("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'")
        self.end_headers()
        self.wfile.write(body)

    def _send_json(self, status: int, doc: dict) -> None:
        self._send(status, json.dumps(doc, ensure_ascii=False).encode(), "application/json; charset=utf-8")

    def _run(self, action: Callable[[], dict]) -> None:
        # Orders are logged when they arrive and when they are answered
        # (principle P7); the page's frequent reads only at debug level.
        level = logging.INFO if self.command == "POST" else logging.DEBUG
        path = urlsplit(self.path).path
        log.log(level, "request %s %s", self.command, path)
        try:
            self._send_json(200, action())
            log.log(level, "answer %s %s 200", self.command, path)
        except Exception as exc:  # noqa: BLE001 - every failure becomes a JSON error
            status, doc = error_body(exc)
            if status == 500:
                log.exception("panel request %s %s", self.command, self.path)
            log.log(level, "answer %s %s %d %s op=%s", self.command, path, status, doc["error"], doc["op_id"])
            self._send_json(status, doc)

    def _body(self, limit: int) -> bytes:
        try:
            length = int(self.headers.get("Content-Length") or 0)
        except ValueError:
            raise BadRequest("bad Content-Length") from None
        if length < 0 or length > limit:
            raise BadRequest(f"body too large: at most {limit} bytes")
        return self.rfile.read(length)

    def _json_body(self) -> dict:
        raw = self._body(64 * 1024)
        try:
            doc = json.loads(raw or b"{}")
        except ValueError:
            raise BadRequest("the body is not JSON") from None
        if not isinstance(doc, dict):
            raise BadRequest("the body must be a JSON object")
        return doc

    @staticmethod
    def _field(doc: dict, name: str) -> str:
        value = doc.get(name)
        if not isinstance(value, str):
            raise BadRequest(f"missing {name!r}")
        return value

    # --- routes ----------------------------------------------------------

    def do_GET(self):
        if not self._allowed(order=False):
            return
        url = urlsplit(self.path)
        query = {k: v[-1] for k, v in parse_qs(url.query).items()}
        if url.path in ("/", "/index.html"):
            self._send(200, (STATIC / "index.html").read_bytes(), "text/html; charset=utf-8")
        elif url.path == "/panel.js":
            self._send(200, (STATIC / "panel.js").read_bytes(), "text/javascript; charset=utf-8")
        elif url.path == "/api/tracks":
            self._run(lambda: self.panel.tracks(query.get("q", "")))
        elif url.path == "/api/playback":
            def since():
                try:
                    return int(query.get("since", "0"))
                except ValueError:
                    raise BadRequest("since must be an integer") from None
            self._run(lambda: self.panel.playback(since()))
        elif url.path == "/api/system":
            self._run(self.panel.system_view)
        else:
            self._send_json(404, {"error": "NoRoute", "message": url.path, "op_id": None})

    def do_POST(self):
        if not self._allowed(order=True):
            return
        url = urlsplit(self.path)
        query = {k: v[-1] for k, v in parse_qs(url.query).items()}
        p = self.panel
        routes = {
            "/api/upload": lambda: p.upload(
                self._body(p.client.config.max_upload_bytes), query.get("filename", ""),
                {"title": query.get("title", ""), "artist": query.get("artist", ""),
                 "license": query.get("license", "")}),
            "/api/withdraw": lambda: (lambda d: p.withdraw(self._field(d, "track_id"), self._field(d, "reason")))(
                self._json_body()),
            "/api/play": lambda: p.play(self._field(self._json_body(), "track_id")),
            "/api/stop": p.stop,
            "/api/pause": p.pause,
            "/api/resume": p.resume,
            "/api/system/crash": lambda: p.crash(self._field(self._json_body(), "store")),
            "/api/system/freeze": lambda: p.freeze_store(self._field(self._json_body(), "store")),
            "/api/system/resume": lambda: p.resume_store(self._field(self._json_body(), "store")),
            "/api/system/corrupt": lambda: p.corrupt_store(self._field(self._json_body(), "store")),
            "/api/system/repair": p.repair,
        }
        action = routes.get(url.path)
        if action is None:
            self._send_json(404, {"error": "NoRoute", "message": url.path, "op_id": None})
            return
        self._run(action)

    def do_OPTIONS(self):
        # No CORS: a cross-site preflight gets no permission, so the browser
        # never sends the order.
        self._send_json(405, {"error": "MethodNotAllowed", "message": "no cross-site requests", "op_id": None})


def make_server(panel: Panel, port: int) -> ThreadingHTTPServer:
    """An HTTP server for ``panel`` on 127.0.0.1:``port`` (0 picks a free port)."""
    server = ThreadingHTTPServer(("127.0.0.1", port), Handler)
    server.daemon_threads = True
    server.RequestHandlerClass = type("PanelHandler", (Handler,), {"panel": panel,
                                                                   "port": server.server_address[1]})
    return server


def main(argv=None) -> int:
    from dtn.cli import default_client
    from dtn.config import load_log_file, load_namespace, load_panel_port, load_storage_config
    from dtn.logs import setup_logging

    parser = argparse.ArgumentParser(prog="python -m dtn.panel", description=__doc__.splitlines()[0])
    parser.add_argument("--headless", action="store_true", help="play without sound (same clock and measurements)")
    args = parser.parse_args(argv)
    try:
        # Same file as the dtn commands, and on the terminal too (P6, P7).
        log_file = setup_logging(load_log_file(), verbose=True)
        port = load_panel_port()
        client = default_client()
        system = AdminSystem(load_storage_config(), load_namespace())
    except (ConfigError, DtnError) as exc:
        print(f"error: {error_body(exc)[1]['message']}", file=sys.stderr)
        return 1
    panel = Panel(client, system, headless=args.headless)
    server = make_server(panel, port)
    # The whole configuration in the log at start (principle P6).
    log.info("panel started port=%d headless=%s namespace=%s storage=%s client=%s", port, args.headless,
             system.namespace, system.config.as_dict(), client.config.as_dict())
    print(f"drop-the-node panel on http://127.0.0.1:{port}  (Ctrl-C to quit); log in {log_file}", flush=True)
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        pass
    finally:
        panel.close()
        server.server_close()
    return 0


if __name__ == "__main__":
    sys.exit(main())
