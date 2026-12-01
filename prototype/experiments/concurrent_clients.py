"""Experiment E2: several clients play the same track while a store fails.

The record, with the scenario, the predictions and the results, is
``docs/experiments/E2-varios-clientes.md``. Each repetition starts five empty
stores, uploads a 60 s tone and starts K client *processes*, each one a
separate Ray driver with its own ``RayCluster`` and its own headless playback
at the real rate, as K people would run ``dtn play``. At second 12 of the
playback the harness injects the fault of its case. Every repetition is one
JSON line in ``results.jsonl`` with, for every client, the session summary,
its events and every read with the store that served it and its latency.

From ``prototype/``::

    python -m experiments.concurrent_clients --out ../docs/experiments/E2-resultados
    python -m experiments.concurrent_clients --summarize ../docs/experiments/E2-resultados
"""

from __future__ import annotations

import argparse
import hashlib
import json
import logging
import os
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
from experiments.source_failure import FAULT_AT, TRACK_SECONDS, environment

BUFFER_SECONDS = 16  # DTN_BUFFER_SECONDS default: segments are requested this long before they play
GO_DELAY = 1.0  # seconds between "every client is ready" and the common start
STARTUP_WINDOW = 0.5  # seconds after the start that count as the startup burst
STEADY_FROM = 3.0  # seconds after which reads are in the steady state
CASES = ("G0", "G1", "G2")
DESCRIPTION = {
    "G0": "no fault",
    "G1": "kill -9 of the busiest store at second 12, just before a round of requests",
    "G2": "the two busiest stores removed for good at second 12",
}


# ---------------------------------------------------------------------------
# One client process


def run_worker(args) -> int:
    """One client: connect, tell the harness it is ready, play when told, print the record."""
    ray.init(address=args.address, namespace=args.namespace, log_to_driver=False, logging_level=logging.ERROR)
    config = StorageConfig(data_dir=Path(args.data_dir))
    cluster = RayCluster.connect(config, namespace=args.namespace)
    client = Client(cluster, ClientConfig())
    clock = {"go": None}
    index: dict[str, int] = {}
    reads: list[dict] = []
    lock = threading.Lock()
    inner = cluster.get_traced

    def now() -> float | None:
        return None if clock["go"] is None else round(time.time() - clock["go"], 4)

    def traced(obj_id, *, deadline, op_id):
        started = time.monotonic()
        record = {"t": now(), "segment": index.get(obj_id)}
        try:
            data, trace = inner(obj_id, deadline=deadline, op_id=op_id)
        except Exception as exc:
            record.update(error=type(exc).__name__, latency_ms=round((time.monotonic() - started) * 1000, 1))
            with lock:
                reads.append(record)
            raise
        record.update(preferred=trace.preferred, store=trace.store, reason=trace.reason,
                      latency_ms=round((time.monotonic() - started) * 1000, 1))
        with lock:
            reads.append(record)
        return data, trace

    cluster.get_traced = traced
    session = client.open_playback(args.track_id, output=HeadlessOutput())
    index.update({s.id: i for i, s in enumerate(session.manifest.segments)})
    index[session.manifest.init] = -1
    events: list[dict] = []
    # The session clock starts when it is opened, before the common start: stamp
    # events with the time since the start, the one the fault is injected at.
    session.subscribe(lambda e: events.append({"kind": e.kind, "t": now(), "segment": e.segment, "data": e.data}))
    print("READY", flush=True)
    clock["go"] = float(sys.stdin.readline().split()[1])
    time.sleep(max(0.0, clock["go"] - time.time()))
    session.start()
    try:
        summary = session.wait(timeout=TRACK_SECONDS + 120)
    finally:
        if session.status()["state"] not in ("finished", "failed", "stopped"):
            session.stop()
    record = {"summary": summary.as_dict(), "audio_identical": session.delivered_digest == args.expected,
              "events": events, "reads": reads}
    print("RESULT " + json.dumps(record), flush=True)
    cluster.close()
    ray.shutdown()
    return 0


# ---------------------------------------------------------------------------
# The harness


class Worker:
    """A client process seen from the harness."""

    def __init__(self, command: list[str], log: Path):
        self._log = log.open("w")
        self.proc = subprocess.Popen(command, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=self._log,
                                     text=True, cwd=Path(__file__).resolve().parent.parent)
        self.ready = threading.Event()
        self.result: dict | None = None
        self._reader = threading.Thread(target=self._read, daemon=True)
        self._reader.start()

    def _read(self) -> None:
        for line in self.proc.stdout:
            if line.startswith("READY"):
                self.ready.set()
            elif line.startswith("RESULT "):
                self.result = json.loads(line[len("RESULT "):])

    def go(self, epoch: float) -> None:
        self.proc.stdin.write(f"GO {epoch}\n")
        self.proc.stdin.flush()

    def finish(self, timeout: float) -> dict:
        try:
            self.proc.wait(timeout=timeout)
        except subprocess.TimeoutExpired:
            self.proc.kill()
        self._reader.join(timeout=5)
        self._log.close()
        if self.result is None:
            tail = Path(self._log.name).read_text().splitlines()[-5:]
            return {"error": "no result", "exit_code": self.proc.returncode, "stderr_tail": tail}
        return self.result


class Repetition:
    def __init__(self, clients: int, case: str, number: int, tone: Path, work: Path):
        self.clients = clients
        self.case = case
        self.number = number
        self.work = work
        self.namespace = f"e2-{uuid.uuid4().hex[:8]}"
        self.data_dir = work / self.namespace
        self.config = StorageConfig(data_dir=self.data_dir)
        self.handles = admin.start_stores(self.config, namespace=self.namespace)
        self.cluster = RayCluster(self.handles, self.config)
        client = Client(self.cluster, ClientConfig())
        self.track_id = client.upload(tone, {"title": "E2", "artist": "drop-the-node", "license": "CC0-1.0"})
        self.manifest = decode_object(self._get(self.track_id))
        digest = hashlib.sha256(self._get(self.manifest.init))
        for s in self.manifest.segments:
            digest.update(self._get(s.id))
        self.expected = digest.hexdigest()
        self.fault: dict = {"case": case, "description": DESCRIPTION[case]}

    def _get(self, obj_id):
        return self.cluster.get(obj_id, deadline=time.monotonic() + 10, op_id="e2-setup")

    def _busiest(self, count: int) -> list[str]:
        """The stores that are first in the placement order of most segments requested after the fault."""
        counts = {s: 0 for s in self.cluster.stores}
        start_ms = 0
        for seg in self.manifest.segments:
            if start_ms / 1000 - BUFFER_SECONDS >= FAULT_AT:
                counts[placement_order(seg.id, self.cluster.stores)[0]] += 1
            start_ms += seg.duration_ms
        return sorted(counts, key=lambda s: (-counts[s], s))[:count]

    def _inject(self, go: float) -> None:
        time.sleep(max(0.0, go + FAULT_AT - time.time()))
        if self.case == "G1":
            victim = self._busiest(1)[0]
            old_pid = ray.get(self.handles[victim].process_id.remote(), timeout=10)
            os.kill(old_pid, signal.SIGKILL)
            self.fault.update(victims=[victim], at_t=round(time.time() - go, 4))
            self._watch_restart(victim, old_pid, go)
        elif self.case == "G2":
            victims = self._busiest(2)
            for v in victims:
                ray.kill(self.handles[v], no_restart=True)
            self.fault.update(victims=victims, at_t=round(time.time() - go, 4))

    def _watch_restart(self, store: str, old_pid: int, go: float) -> None:
        """How long Ray takes to bring the killed store back, and with which process."""
        def run():
            killed_at = self.fault["at_t"]
            limit = time.monotonic() + 30
            while time.monotonic() < limit:
                try:
                    pid = ray.get(self.handles[store].process_id.remote(), timeout=0.5)
                except Exception:  # noqa: BLE001 - not back yet
                    time.sleep(0.01)
                    continue
                self.fault["restart"] = {"old_pid": old_pid, "new_pid": pid,
                                         "seconds": round(time.time() - go - killed_at, 3)}
                return
            self.fault["restart"] = {"old_pid": old_pid, "new_pid": None, "seconds": None}

        self._restart_thread = threading.Thread(target=run, daemon=True)
        self._restart_thread.start()

    def run(self) -> dict:
        address = ray.get_runtime_context().gcs_address
        workers = [Worker([sys.executable, "-m", "experiments.concurrent_clients", "--worker",
                           "--address", address, "--namespace", self.namespace, "--data-dir", str(self.data_dir),
                           "--track-id", self.track_id, "--expected", self.expected],
                          self.work / f"{self.namespace}-client{i}.log") for i in range(self.clients)]
        try:
            for w in workers:
                if not w.ready.wait(timeout=90):
                    raise RuntimeError("a client did not become ready")
            go = time.time() + GO_DELAY
            for w in workers:
                w.go(go)
            self._inject(go)
            results = [w.finish(timeout=TRACK_SECONDS + 120) for w in workers]
            if hasattr(self, "_restart_thread"):
                self._restart_thread.join(timeout=35)
        finally:
            for w in workers:
                if w.proc.poll() is None:
                    w.proc.kill()
        return {
            "clients": self.clients,
            "case": self.case,
            "repetition": self.number,
            "started_utc": datetime.now(timezone.utc).isoformat(timespec="seconds"),
            "track_id": self.track_id,
            "segments": len(self.manifest.segments),
            "fault": self.fault,
            "results": results,
        }

    def close(self) -> None:
        self.cluster.close()
        admin.stop_stores(self.config, namespace=self.namespace)
        shutil.rmtree(self.data_dir, ignore_errors=True)


# ---------------------------------------------------------------------------
# Summary


def _percentile(values, q):
    if not values:
        return None
    ordered = sorted(values)
    return ordered[min(len(ordered) - 1, round(q * (len(ordered) - 1)))]


def _range(values):
    if not values:
        return "—"
    lo, hi = min(values), max(values)
    return f"{lo:g}" if lo == hi else f"{lo:g}–{hi:g}"


def summarize(results: Path) -> str:
    runs = [json.loads(line) for line in (results / "results.jsonl").read_text().splitlines() if line.strip()]
    outcome_rows = ["| Clientes | Caso | Repeticiones | Clientes terminados | Cortes (máx. por cliente) | "
                    "Audio idéntico | Tiempo hasta sonar (s, mediana / máx.) |", "|---|---|---|---|---|---|---|"]
    load_rows = ["| Clientes | Lecturas del arranque | De ellas, servidas por otra réplica | Latencia de esas lecturas (ms, mediana / p95) | "
                 "Lecturas en régimen normal | Latencia (ms, mediana / p95 / máx.) | Cambios de fuente al arrancar (por cliente) |",
                 "|---|---|---|---|---|---|---|"]
    fault_rows = ["| Clientes | Caso | Cambios de fuente tras el fallo (por cliente) | Motivos | Reinicio de Ray (s) |",
                  "|---|---|---|---|---|"]
    groups: dict[tuple, list] = {}
    for r in runs:
        groups.setdefault((r["clients"], r["case"]), []).append(r)
    for (k, case), mine in sorted(groups.items()):
        clients = [c for r in mine for c in r["results"]]
        ok = [c for c in clients if "summary" in c]
        finished = sum(c["summary"]["outcome"] == "finished" for c in ok)
        # The session clock starts when it is opened, before the common start:
        # the time to start is when the "started" event happened since the start.
        starts = [e["t"] for c in ok for e in c["events"] if e["kind"] == "started"]
        outcome_rows.append("| {} | {} | {} | {}/{} | {} | {}/{} | {} / {} |".format(
            k, case, len(mine), finished, len(clients), _range([c["summary"]["stalls"] for c in ok]),
            sum(c["audio_identical"] for c in ok), len(clients),
            round(statistics.median(starts), 3) if starts else "—", round(max(starts), 3) if starts else "—"))
        if case == "G0":
            early_reads, steady, per_client = [], [], []
            for c in ok:
                reads = [x for x in c["reads"] if x["t"] is not None and "store" in x]
                early = [x for x in reads if x["t"] < STARTUP_WINDOW]
                early_reads += early
                steady += [x["latency_ms"] for x in reads if x["t"] >= STEADY_FROM]
                per_client.append(sum(e["kind"] == "source_switch" and e["t"] < STARTUP_WINDOW for e in c["events"]))
            dup = sum(x["store"] != x["preferred"] for x in early_reads)
            lat = [x["latency_ms"] for x in early_reads]
            load_rows.append("| {} | {} | {} ({:.0f} %) | {} / {} | {} | {} / {} / {} | {} |".format(
                k, len(early_reads), dup, 100 * dup / max(1, len(early_reads)),
                _percentile(lat, 0.5), _percentile(lat, 0.95), len(steady),
                _percentile(steady, 0.5), _percentile(steady, 0.95), max(steady) if steady else "—", _range(per_client)))
        else:
            reasons, per_client = {}, []
            for r in mine:
                at = r["fault"].get("at_t")
                for c in r["results"]:
                    if "summary" not in c or at is None:
                        continue
                    late = [e for e in c["events"] if e["kind"] == "source_switch" and e["t"] >= at]
                    per_client.append(len(late))
                    for e in late:
                        reasons[e["data"]["reason"]] = reasons.get(e["data"]["reason"], 0) + 1
            restarts = [r["fault"]["restart"]["seconds"] for r in mine if r["fault"].get("restart", {}).get("seconds") is not None]
            fault_rows.append("| {} | {} | {} | {} | {} |".format(
                k, case, _range(per_client), ", ".join(f"{a} {b}" for a, b in sorted(reasons.items())) or "—",
                _range([round(s, 2) for s in restarts])))
    errors = [(r["clients"], r["case"], r["repetition"], c) for r in runs for c in r["results"] if "error" in c]
    out = ["### Resultado", *outcome_rows, "", "### Carga (sin fallo)", *load_rows, "", "### Tras el fallo", *fault_rows]
    if errors:
        out += ["", "### Clientes que no dieron resultado"] + [f"- {k} clientes, {case} #{n}: {c}" for k, case, n, c in errors]
    return "\n".join(out) + "\n"


# ---------------------------------------------------------------------------


def main(argv=None) -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--out", type=Path, help="directory for results.jsonl and environment.json")
    parser.add_argument("--cases", default=",".join(CASES))
    parser.add_argument("--clients", default="1,4,8", help="numbers of simultaneous clients, comma separated")
    parser.add_argument("--repetitions", type=int, default=3)
    parser.add_argument("--summarize", type=Path, metavar="DIR", help="print the summary tables of DIR and exit")
    worker = parser.add_argument_group("internal: one client process")
    worker.add_argument("--worker", action="store_true")
    worker.add_argument("--address")
    worker.add_argument("--namespace")
    worker.add_argument("--data-dir")
    worker.add_argument("--track-id")
    worker.add_argument("--expected")
    args = parser.parse_args(argv)
    if args.worker:
        return run_worker(args)
    if args.summarize:
        print(summarize(args.summarize), end="")
        return 0
    if args.out is None:
        parser.error("--out is required")
    cases = [c.strip() for c in args.cases.split(",")]
    for c in cases:
        if c not in CASES:
            parser.error(f"unknown case {c}")
    counts = [int(n) for n in args.clients.split(",")]
    args.out.mkdir(parents=True, exist_ok=True)
    (args.out / "environment.json").write_text(
        json.dumps({**environment(), "clients": counts, "cases": cases, "repetitions": args.repetitions}, indent=2) + "\n")

    ray.init(num_cpus=4, include_dashboard=False, log_to_driver=False, namespace="e2")
    work = Path(tempfile.mkdtemp(prefix="e2-"))
    tone = work / "tone.flac"
    subprocess.run([FFMPEG, "-loglevel", "error", "-y", "-f", "lavfi", "-i",
                    f"sine=frequency=440:duration={TRACK_SECONDS}", str(tone)], check=True)
    try:
        with open(args.out / "results.jsonl", "a") as out:
            for number in range(1, args.repetitions + 1):
                for k in counts:
                    for case in cases:  # interleaved, so a slow period of the machine spreads over every combination
                        rep = Repetition(k, case, number, tone, work)
                        try:
                            record = rep.run()
                        finally:
                            rep.close()
                        out.write(json.dumps(record) + "\n")
                        out.flush()
                        done = [c for c in record["results"] if "summary" in c]
                        print(f"{k} clients, {case} #{number}: "
                              f"{sum(c['summary']['outcome'] == 'finished' for c in done)}/{k} finished, "
                              f"stalls={[c['summary']['stalls'] for c in done]}, "
                              f"identical={sum(c['audio_identical'] for c in done)}/{k}", flush=True)
    finally:
        ray.shutdown()
        shutil.rmtree(work, ignore_errors=True)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
