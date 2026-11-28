"""Experiment E1: a storage source fails during playback.

The record, with the scenario, the predictions and the results, is
``docs/experiments/E1-caida-de-una-fuente.md``. Each repetition starts five
empty stores, uploads a 60 s tone, plays it headless at the real rate and,
when playback reaches second 12, injects the fault of its case. Every
repetition is one JSON line in ``results.jsonl``: the session summary, its
events, every read with the store that served it and its latency, and the
fault with its timing.

From ``prototype/``::

    python -m experiments.source_failure --out ../docs/experiments/E1-resultados
    python -m experiments.source_failure --summarize ../docs/experiments/E1-resultados
"""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import platform
import shutil
import signal
import statistics
import subprocess
import sys
import tempfile
import threading
import time
import uuid
from datetime import datetime, timezone
from pathlib import Path

import ray

from dtn import admin
from dtn.client import Client
from dtn.config import ClientConfig, StorageConfig
from dtn.media import FFMPEG
from dtn.objects import decode_object
from dtn.placement import placement_order
from dtn.playback import HeadlessOutput
from dtn.ray_cluster import RayCluster

TRACK_SECONDS = 60
FAULT_AT = 12.0  # playback position, in seconds, at which the fault is injected
# Segments are requested when the position is 16 s before their start: at even
# seconds. F1 kills halfway between two requests, so no read is pending and
# Ray has a second to restart the store before the next one.
F1_AT = 13.0
HANG_SECONDS = 12.0  # F4: how long the store stays frozen
KILL_LEAD = 0.05  # F2: seconds of audio between the kill and the request
CASES = ("F0", "F1", "F2", "F3", "F4", "F5", "F6")
DESCRIPTION = {
    "F0": "no fault",
    "F1": "kill -9 of the busiest store at second 13, halfway between two requests",
    "F2": "kill -9 of a segment's preferred store 50 ms of audio before its request",
    "F3": "busiest store removed for good",
    "F4": "busiest store frozen (SIGSTOP) for 12 s, then resumed",
    "F5": "two stores removed for good",
    "F6": "the three stores holding one segment removed for good",
}


# ---------------------------------------------------------------------------
# One repetition


class Repetition:
    def __init__(self, case: str, number: int, tone: Path, work: Path):
        self.case = case
        self.number = number
        self.namespace = f"e1-{uuid.uuid4().hex[:8]}"
        self.data_dir = work / self.namespace
        self.config = StorageConfig(data_dir=self.data_dir)
        self.handles = admin.start_stores(self.config, namespace=self.namespace)
        self.cluster = RayCluster(self.handles, self.config)
        self.client = Client(self.cluster, ClientConfig())
        self.track_id = self.client.upload(tone, {"title": "E1", "artist": "drop-the-node", "license": "CC0-1.0"})
        self.manifest = decode_object(self._get(self.track_id))
        self.index = {s.id: i for i, s in enumerate(self.manifest.segments)}
        self.index[self.manifest.init] = -1
        self.expected = hashlib.sha256(self._get(self.manifest.init))
        for s in self.manifest.segments:
            self.expected.update(self._get(s.id))
        self.t0 = 0.0
        self.reads: list[dict] = []
        self.events: list[dict] = []
        self.fault: dict = {"case": case, "description": DESCRIPTION[case]}
        self._trace_reads()

    def _get(self, obj_id):
        return self.cluster.get(obj_id, deadline=time.monotonic() + 10, op_id="e1-setup")

    def _now(self) -> float:
        return round(time.monotonic() - self.t0, 4)

    def _trace_reads(self) -> None:
        """Record every read of the playback: who served it, why and how long it took."""
        inner = self.cluster.get_traced
        lock = threading.Lock()

        def traced(obj_id, *, deadline, op_id):
            started = time.monotonic()
            record = {"t": self._now(), "segment": self.index.get(obj_id)}
            try:
                data, trace = inner(obj_id, deadline=deadline, op_id=op_id)
            except Exception as exc:
                record.update(error=type(exc).__name__, latency_ms=round((time.monotonic() - started) * 1000, 1))
                with lock:
                    self.reads.append(record)
                raise
            record.update(preferred=trace.preferred, store=trace.store, reason=trace.reason,
                          latency_ms=round((time.monotonic() - started) * 1000, 1))
            with lock:
                self.reads.append(record)
            return data, trace

        self.cluster.get_traced = traced

    # --- faults ------------------------------------------------------------

    def _pid(self, store: str) -> int:
        return ray.get(self.handles[store].process_id.remote(), timeout=10)

    def _busiest(self, session, exclude=()) -> str:
        """The store that is first in the placement order of most segments not yet requested."""
        pending = self.manifest.segments[session.status()["requested_segments"]:]
        counts = {s: 0 for s in self.cluster.stores if s not in exclude}
        for seg in pending:
            first = next(s for s in placement_order(seg.id, self.cluster.stores) if s in counts)
            counts[first] += 1
        return max(counts, key=lambda s: (counts[s], s))

    def _first_segment_requested_after(self, session, position: float) -> int:
        return next(i for i in range(len(self.manifest.segments)) if session.request_time(i) >= position)

    def _wait_position(self, session, position: float) -> bool:
        while session.status()["position_seconds"] < position:
            if session.status()["state"] in ("finished", "failed", "stopped"):
                return False
            time.sleep(0.002)
        return True

    def _watch_restart(self, store: str, old_pid: int, killed_at: float) -> None:
        """How long Ray takes to bring the killed store back, and with which process."""
        def run():
            limit = time.monotonic() + 30
            while time.monotonic() < limit:
                try:
                    pid = ray.get(self.handles[store].process_id.remote(), timeout=0.5)
                except Exception:  # noqa: BLE001 - not back yet
                    time.sleep(0.01)
                    continue
                self.fault["restart"] = {"old_pid": old_pid, "new_pid": pid,
                                         "seconds": round(time.monotonic() - self.t0 - killed_at, 3)}
                return
            self.fault["restart"] = {"old_pid": old_pid, "new_pid": None, "seconds": None}

        thread = threading.Thread(target=run, daemon=True)
        thread.start()
        return thread

    def inject(self, session) -> list:
        """Inject this case's fault; returns threads to wait for before reading the result."""
        case = self.case
        if case == "F0":
            return []
        if case == "F2":
            target = self._first_segment_requested_after(session, FAULT_AT)
            victim = placement_order(self.manifest.segments[target].id, self.cluster.stores)[0]
            pid = self._pid(victim)
            position = session.request_time(target) - KILL_LEAD
            if not self._wait_position(session, position):
                return []
            os.kill(pid, signal.SIGKILL)
            self.fault.update(victims=[victim], target_segment=target, at_t=self._now(), at_position=position)
            return [self._watch_restart(victim, pid, self.fault["at_t"])]
        if case == "F6":
            target = self._first_segment_requested_after(session, FAULT_AT + 1)
            victims = placement_order(self.manifest.segments[target].id, self.cluster.stores)[: self.cluster.replicas]
        if case == "F1":
            if not self._wait_position(session, F1_AT):
                return []
            victim = self._busiest(session)
            pid = self._pid(victim)
            os.kill(pid, signal.SIGKILL)
            self.fault.update(victims=[victim], at_t=self._now(), at_position=F1_AT)
            return [self._watch_restart(victim, pid, self.fault["at_t"])]
        if not self._wait_position(session, FAULT_AT):
            return []
        if case in ("F3", "F5"):
            victims = [self._busiest(session)]
            if case == "F5":
                victims.append(self._busiest(session, exclude=victims))
        if case in ("F3", "F5", "F6"):
            for v in victims:
                ray.kill(self.handles[v], no_restart=True)
            self.fault.update(victims=victims, at_t=self._now(), at_position=FAULT_AT)
            if case == "F6":
                self.fault["target_segment"] = target
            return []
        if case == "F4":
            victim = self._busiest(session)
            pid = self._pid(victim)
            os.kill(pid, signal.SIGSTOP)
            self.fault.update(victims=[victim], at_t=self._now(), at_position=FAULT_AT)

            def heal():
                try:
                    self._wait_position(session, FAULT_AT + HANG_SECONDS)
                finally:
                    os.kill(pid, signal.SIGCONT)
                    self.fault["healed_at_t"] = self._now()

            thread = threading.Thread(target=heal, daemon=True)
            thread.start()
            return [thread]
        raise ValueError(case)

    # --- run ---------------------------------------------------------------

    def run(self) -> dict:
        self.t0 = time.monotonic()
        session = self.client.open_playback(self.track_id, output=HeadlessOutput())
        session.subscribe(lambda e: self.events.append(
            {"kind": e.kind, "t": round(e.t, 4), "segment": e.segment, "data": e.data}))
        session.start()
        threads = []
        try:
            threads = self.inject(session)
            summary = session.wait(timeout=TRACK_SECONDS + 120)
        finally:
            if session.status()["state"] not in ("finished", "failed", "stopped"):
                session.stop()  # something went wrong: end it so the frozen store is resumed and nothing hangs
            for t in threads:
                t.join(timeout=35)
        return {
            "case": self.case,
            "repetition": self.number,
            "started_utc": datetime.now(timezone.utc).isoformat(timespec="seconds"),
            "track_id": self.track_id,
            "segments": len(self.manifest.segments),
            "fault": self.fault,
            "summary": summary.as_dict(),
            "audio_identical": session.delivered_digest == self.expected.hexdigest(),
            "events": self.events,
            "reads": self.reads,
        }

    def close(self) -> None:
        self.cluster.close()
        admin.stop_stores(self.config, namespace=self.namespace)
        shutil.rmtree(self.data_dir, ignore_errors=True)


# ---------------------------------------------------------------------------
# Summary


def _median(values):
    return round(statistics.median(values), 3) if values else None


def _range(values):
    if not values:
        return "—"
    lo, hi = min(values), max(values)
    return f"{lo:g}" if lo == hi else f"{lo:g}–{hi:g}"


def summarize(results: Path) -> str:
    runs = [json.loads(line) for line in (results / "results.jsonl").read_text().splitlines() if line.strip()]
    rows = ["| Caso | Rep. | Resultado | Cortes | Duración de cortes (s) | Cambios de fuente al arrancar | "
            "Cambios de fuente tras el fallo | Motivos tras el fallo | Audio idéntico | Tiempo hasta sonar (s, mediana) |",
            "|---|---|---|---|---|---|---|---|---|---|"]
    details = []
    for case in CASES:
        mine = [r for r in runs if r["case"] == case]
        if not mine:
            continue
        outcomes = {}
        for r in mine:
            key = r["summary"]["outcome"] + (f" ({r['summary']['error']})" if r["summary"]["error"] else "")
            outcomes[key] = outcomes.get(key, 0) + 1
        # Switches before the first segment plays come from the startup burst
        # (every read of the window at once, with a detector that has measured
        # nothing yet); the ones caused by the fault come after it.
        reasons, early, late = {}, [], []
        for r in mine:
            at = r["fault"].get("at_t", float("inf"))
            switches = [e for e in r["events"] if e["kind"] == "source_switch"]
            early.append(sum(e["t"] < at for e in switches))
            late.append(sum(e["t"] >= at for e in switches))
            for e in switches:
                if e["t"] >= at:
                    reasons[e["data"]["reason"]] = reasons.get(e["data"]["reason"], 0) + 1
        rows.append("| {} | {} | {} | {} | {} | {} | {} | {} | {}/{} | {} |".format(
            case, len(mine), ", ".join(f"{k} ×{v}" for k, v in outcomes.items()),
            _range([r["summary"]["stalls"] for r in mine]),
            _range([round(r["summary"]["stall_seconds"], 2) for r in mine]),
            _range(early), _range(late) if case != "F0" else "—",
            ", ".join(f"{k} {v}" for k, v in sorted(reasons.items())) or "—",
            sum(r["audio_identical"] for r in mine), len(mine),
            _median([r["summary"]["time_to_start"] for r in mine if r["summary"]["time_to_start"] is not None])))

        # Per-case details that answer the predictions.
        notes = []
        restarts = [r["fault"]["restart"] for r in mine if "restart" in r["fault"]]
        if restarts:
            secs = [x["seconds"] for x in restarts if x["seconds"] is not None]
            changed = sum(x["new_pid"] not in (None, x["old_pid"]) for x in restarts)
            notes.append(f"Ray devolvió el almacén con otro proceso en {changed}/{len(restarts)} repeticiones, "
                         f"en {_range([round(s, 2) for s in secs])} s.")
        after = []
        victim_reads_after = []
        for r in mine:
            at = r["fault"].get("at_t")
            if at is None:
                continue
            victims = set(r["fault"].get("victims", []))
            late = [x for x in r["reads"] if x["t"] >= at and "store" in x]
            after.extend(x["latency_ms"] for x in late if x["store"] != x["preferred"])
            healed = r["fault"].get("healed_at_t")
            if healed is not None:
                victim_reads_after.append(sum(1 for x in r["reads"] if x["t"] >= healed and x.get("store") in victims))
        if after:
            notes.append(f"Lecturas servidas por otra réplica tras el fallo: {len(after)}; latencia mediana "
                         f"{_median(after)} ms, máxima {max(after):g} ms.")
        if victim_reads_after:
            notes.append(f"Lecturas servidas por el almacén reanudado después de reanudarlo: "
                         f"{_range(victim_reads_after)} por repetición.")
        if case == "F2":
            costs = []
            for r in mine:
                target = r["fault"].get("target_segment")
                costs += [x["latency_ms"] for x in r["reads"] if x["segment"] == target and "store" in x]
            if costs:
                notes.append(f"Latencia de la lectura del segmento elegido: {_range(costs)} ms.")
        if case == "F6":
            for r in mine:
                ev = {e["kind"]: e for e in r["events"]}
                if "stall_start" in ev and "failed" in ev:
                    notes.append(f"Rep. {r['repetition']}: corte en t={ev['stall_start']['t']:.1f} s, "
                                 f"`failed` en t={ev['failed']['t']:.1f} s ({ev['failed']['data'].get('error')}), "
                                 f"segmentos entregados {r['summary']['segments_delivered']}/{r['segments']}.")
        if notes:
            details.append(f"**{case}.** " + " ".join(notes))
    return "\n".join(rows) + "\n\n" + "\n\n".join(details) + "\n"


# ---------------------------------------------------------------------------


def environment() -> dict:
    ffmpeg = subprocess.run([FFMPEG, "-version"], capture_output=True, text=True).stdout.splitlines()[0]
    return {"python": sys.version.split()[0], "ray": ray.__version__, "ffmpeg": ffmpeg,
            "platform": platform.platform(), "cpus": os.cpu_count(),
            "fault_at_position": FAULT_AT, "f1_at_position": F1_AT, "hang_seconds": HANG_SECONDS, "track_seconds": TRACK_SECONDS,
            "config": {k: v for k, v in os.environ.items() if k.startswith("DTN_")}}


def main(argv=None) -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--out", type=Path, help="directory for results.jsonl and environment.json")
    parser.add_argument("--cases", default=",".join(CASES))
    parser.add_argument("--repetitions", type=int, default=5)
    parser.add_argument("--summarize", type=Path, metavar="DIR", help="print the summary table of DIR and exit")
    args = parser.parse_args(argv)
    if args.summarize:
        print(summarize(args.summarize), end="")
        return 0
    if args.out is None:
        parser.error("--out is required")
    cases = [c.strip() for c in args.cases.split(",")]
    for c in cases:
        if c not in CASES:
            parser.error(f"unknown case {c}")
    args.out.mkdir(parents=True, exist_ok=True)
    (args.out / "environment.json").write_text(json.dumps(environment(), indent=2) + "\n")

    ray.init(num_cpus=4, include_dashboard=False, log_to_driver=False, namespace="e1")
    work = Path(tempfile.mkdtemp(prefix="e1-"))
    tone = work / "tone.flac"
    subprocess.run([FFMPEG, "-loglevel", "error", "-y", "-f", "lavfi", "-i",
                    f"sine=frequency=440:duration={TRACK_SECONDS}", str(tone)], check=True)
    try:
        with open(args.out / "results.jsonl", "a") as out:
            for number in range(1, args.repetitions + 1):
                for case in cases:  # interleaved, so a slow period of the machine spreads over every case
                    rep = Repetition(case, number, tone, work)
                    try:
                        record = rep.run()
                    finally:
                        rep.close()
                    out.write(json.dumps(record) + "\n")
                    out.flush()
                    s = record["summary"]
                    print(f"{case} #{number}: {s['outcome']} stalls={s['stalls']} switches={s['source_switches']} "
                          f"identical={record['audio_identical']}", flush=True)
    finally:
        ray.shutdown()
        shutil.rmtree(work, ignore_errors=True)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
