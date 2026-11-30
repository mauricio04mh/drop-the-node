"""Start, inspect, crash and stop the stores and the repair agent.

Stores and the agent are detached named actors, so they keep running between
commands. Every command attaches to an already running Ray cluster on this
machine, started beforehand with ``ray start --head``.

    python -m dtn.admin start           # start the S stores and the agent (no-op if running)
    python -m dtn.admin status          # ping every store; last repair round
    python -m dtn.admin repair          # run a repair round now
    python -m dtn.admin crash store-2   # kill -9 the process of one store (or "repair")
    python -m dtn.admin freeze store-2  # freeze one store (SIGSTOP): alive but answering nothing
    python -m dtn.admin resume store-2  # let a frozen store go on (SIGCONT)
    python -m dtn.admin corrupt store-2 OBJECT_ID  # damage that store's copy of one object on disk
    python -m dtn.admin stop            # remove the stores and the agent for good
"""

import argparse
import json
import os
import signal
import sys
import time
from dataclasses import replace
from pathlib import Path
from datetime import datetime, timezone

import ray

from dtn.config import (
    DEFAULT_NAMESPACE,
    ConfigError,
    StorageConfig,
    check_cluster_params,
    load_namespace,
    load_storage_config,
)
from dtn.repair import ACTOR_NAME as REPAIR_NAME
from dtn.repair import RepairActor, repair_options
from dtn.store_actor import DEFAULT_CODEC, Codec, StoreActor, store_options

NAMESPACE = DEFAULT_NAMESPACE
# Records S and N in DTN_DATA_DIR the first time the stores start.
CLUSTER_FILE = "cluster.json"


def code_runtime_env() -> dict:
    """Ray runtime environment that ships the ``dtn`` package to the actor processes.

    Ray adds to its worker processes only the folder the driver runs from, not
    the driver's sys.path or PYTHONPATH, so stores started from any other folder
    would die while being created. Ray accepts a local package only when
    connecting, so every driver that creates actors connects with it.
    """
    return {"py_modules": [str(Path(__file__).resolve().parent)]}


def start_stores(
    config: StorageConfig,
    *,
    namespace: str = NAMESPACE,
    codec: Codec = DEFAULT_CODEC,
    timeout: float = 60.0,
) -> dict:
    """Start every store, or attach to the ones already running. Idempotent.

    Returns ``{logical name: actor handle}`` once every store answers a ping.
    Raises ``ConfigError`` if the data directory or the running stores use
    another S or N than ``config``.
    """
    # Workers may run in another directory: pass them an absolute path.
    config = replace(config, data_dir=config.data_dir.resolve())
    claim_data_dir(config)
    handles = {
        name: StoreActor.options(
            **store_options(name, config, namespace), get_if_exists=True
        ).remote(name, config, codec)
        for name in config.store_names
    }
    replies = ray.get([h.ping.remote() for h in handles.values()], timeout=timeout)
    # Stores already running keep the configuration they were started with.
    check_cluster_params(config, dict(zip(handles, replies)))
    return handles


def claim_data_dir(config: StorageConfig) -> None:
    """Record S and N in the data directory the first time; refuse others later.

    The data outlives the processes. Changing S would reorder the placement
    of every stored object, and changing N how many copies each must have.
    """
    path = config.data_dir / CLUSTER_FILE
    expected = config.cluster_params()
    if path.exists():
        recorded = json.loads(path.read_text())
        if recorded != expected:
            raise ConfigError(
                f"{path} records {recorded}, but this process uses {expected}. "
                "Start with the same DTN_NUM_STORES and DTN_REPLICAS, or use an empty DTN_DATA_DIR."
            )
        return
    config.data_dir.mkdir(parents=True, exist_ok=True)
    tmp = path.with_suffix(".tmp")
    tmp.write_text(json.dumps(expected, sort_keys=True))
    os.replace(tmp, path)


def start_repair(config: StorageConfig, *, namespace: str = NAMESPACE, timeout: float = 60.0):
    """Start the repair agent, or attach to the running one. Start the stores first."""
    config = replace(config, data_dir=config.data_dir.resolve())
    handle = RepairActor.options(**repair_options(namespace), get_if_exists=True).remote(
        config, namespace
    )
    ray.get(handle.process_id.remote(), timeout=timeout)
    return handle


def get_repair(*, namespace: str = NAMESPACE):
    return ray.get_actor(REPAIR_NAME, namespace=namespace)


def get_stores(config: StorageConfig, *, namespace: str = NAMESPACE) -> dict:
    """Handles of the running stores, by logical name. Raises ``ValueError``
    if one was never started."""
    return {name: ray.get_actor(name, namespace=namespace) for name in config.store_names}


def crash_store(name: str, *, namespace: str = NAMESPACE) -> int:
    """Kill the process of a store (or of the agent, ``"repair"``) with SIGKILL,
    like a real crash, and return its PID.

    Unlike ``ray.kill``, the actor gets no chance to clean up, and Ray treats it
    as an unexpected death: it restarts the actor and fails calls in flight.
    """
    handle = ray.get_actor(name, namespace=namespace)
    pid = ray.get(handle.process_id.remote(), timeout=10)
    os.kill(pid, signal.SIGKILL)
    return pid


def _frozen_file(config: StorageConfig, name: str) -> Path:
    return Path(config.data_dir) / f"{name}.frozen"


def _is_ray_worker(pid: int) -> bool:
    """Whether ``pid`` is still a Ray worker: a PID written down earlier may
    belong to some other program by now, and must not get signals."""
    try:
        return b"ray::" in Path(f"/proc/{pid}/cmdline").read_bytes()
    except OSError:
        return False


def _is_stopped(pid: int) -> bool:
    """Whether ``pid`` is stopped by a signal (state T in /proc)."""
    try:
        stat = Path(f"/proc/{pid}/stat").read_text()
    except OSError:
        return False
    return stat[stat.rindex(")") + 2] == "T"


def _frozen_pid(config: StorageConfig, name: str) -> int | None:
    """PID of ``name`` if it is frozen now: written down by ``freeze_store``,
    still a Ray worker, and still stopped."""
    try:
        pid = int(_frozen_file(config, name).read_text())
    except (OSError, ValueError):
        return None
    return pid if _is_ray_worker(pid) and _is_stopped(pid) else None


def freeze_store(config: StorageConfig, name: str, *, namespace: str = NAMESPACE) -> int:
    """Freeze a store's process with SIGSTOP and return its PID.

    The store stays alive but answers nothing, like a hung process or one cut
    off by the network: Ray does not notice, and only the clients' timeouts
    do (decision «Cómo se detecta que un almacén falla»). A frozen process
    cannot be asked for its PID, so it is written next to the data, where
    ``resume_store`` finds it from any process.
    """
    if name not in config.store_names:
        raise ValueError(f"unknown store {name!r}")
    frozen = _frozen_pid(config, name)
    if frozen is not None:
        return frozen  # already frozen: asking it for its PID would never be answered
    pid = ray.get(ray.get_actor(name, namespace=namespace).process_id.remote(), timeout=10)
    _frozen_file(config, name).write_text(str(pid))
    os.kill(pid, signal.SIGSTOP)
    # The signal is delivered asynchronously: wait until the kernel has stopped it.
    limit = time.monotonic() + 2
    while not _is_stopped(pid) and time.monotonic() < limit:
        time.sleep(0.005)
    return pid


def resume_store(config: StorageConfig, name: str) -> int | None:
    """Let a store frozen with ``freeze_store`` go on (SIGCONT). Returns its
    PID, or None if it was not frozen."""
    path = _frozen_file(config, name)
    try:
        pid = int(path.read_text())
    except (OSError, ValueError):
        return None
    if _is_ray_worker(pid):
        os.kill(pid, signal.SIGCONT)
    path.unlink(missing_ok=True)
    return pid


def frozen_stores(config: StorageConfig) -> list[str]:
    """Stores frozen with ``freeze_store`` and not resumed yet."""
    return [name for name in config.store_names if _frozen_pid(config, name) is not None]


def corrupt_copy(config: StorageConfig, name: str, obj_id: str) -> bool:
    """Damage the copy of ``obj_id`` that store ``name`` keeps on disk, as a
    disk going bad would: one byte flipped in place. Returns False if the
    store has no copy. The store notices when it reads it or scrubs it
    (decision «Cómo se detecta la corrupción»)."""
    if name not in config.store_names:
        raise ValueError(f"unknown store {name!r}")
    path = Path(config.data_dir) / name / "objects" / obj_id
    try:
        with open(path, "r+b") as f:
            f.seek(0, os.SEEK_END)
            middle = f.tell() // 2
            f.seek(middle)
            byte = f.read(1)
            if not byte:
                return False
            f.seek(middle)
            f.write(bytes([byte[0] ^ 0xFF]))
            f.flush()
            os.fsync(f.fileno())
    except FileNotFoundError:
        return False
    return True


def last_repair(*, namespace: str = NAMESPACE, timeout: float = 5.0):
    """The report of the last repair round, or None if there was none yet."""
    return ray.get(get_repair(namespace=namespace).last_report.remote(), timeout=timeout)


def run_repair(*, namespace: str = NAMESPACE):
    """Run a repair round now and return its report."""
    return ray.get(get_repair(namespace=namespace).run_now.remote())


def stop_stores(config: StorageConfig, *, namespace: str = NAMESPACE) -> None:
    """Remove every store and the agent for good (no restart). Data stays on disk."""
    for name in config.store_names:
        resume_store(config, name)  # a frozen process would never finish its cleanup
    for name in (*config.store_names, REPAIR_NAME):
        try:
            ray.kill(ray.get_actor(name, namespace=namespace), no_restart=True)
        except ValueError:
            pass  # not running


def status(config: StorageConfig, *, namespace: str = NAMESPACE, timeout: float = 5.0) -> dict:
    """``{name: ping reply}`` for each store, or the error it gave."""
    result, refs = {}, {}
    for name in config.store_names:  # ask all at once: frozen stores do not add up their waits
        try:
            refs[name] = ray.get_actor(name, namespace=namespace).ping.remote(op_id="admin-status")
        except Exception as e:  # report every failure, whatever its kind
            result[name] = f"{type(e).__name__}: {e}"
    deadline = time.monotonic() + timeout
    for name, ref in refs.items():
        try:
            result[name] = ray.get(ref, timeout=max(0.0, deadline - time.monotonic()))
        except Exception as e:  # report every failure, whatever its kind
            ray.cancel(ref)
            result[name] = f"{type(e).__name__}: {e}"
    return {name: result[name] for name in config.store_names}


def _now() -> str:
    return datetime.now(timezone.utc).isoformat(timespec="milliseconds")


def main(argv=None) -> int:
    parser = argparse.ArgumentParser(prog="python -m dtn.admin", description=__doc__.splitlines()[0])
    parser.add_argument("--namespace", default=None, help="Ray namespace (default: DTN_RAY_NAMESPACE or dtn)")
    commands = parser.add_subparsers(dest="command", required=True)
    commands.add_parser("start", help="start the stores")
    commands.add_parser("status", help="ping every store; last repair round")
    commands.add_parser("repair", help="run a repair round now")
    crash = commands.add_parser("crash", help='kill -9 one store, or "repair"')
    crash.add_argument("store")
    freeze = commands.add_parser("freeze", help="freeze one store (SIGSTOP)")
    freeze.add_argument("store")
    resume = commands.add_parser("resume", help="let a frozen store go on (SIGCONT)")
    resume.add_argument("store")
    corrupt = commands.add_parser("corrupt", help="damage one store's copy of an object on disk")
    corrupt.add_argument("store")
    corrupt.add_argument("object_id")
    commands.add_parser("stop", help="remove the stores and the agent")
    args = parser.parse_args(argv)

    try:
        config = load_storage_config()
        if args.namespace is None:
            args.namespace = load_namespace()
    except ConfigError as e:
        print(f"configuration error: {e}", file=sys.stderr)
        return 1
    try:
        ray.init(address="auto", namespace=args.namespace, log_to_driver=False, runtime_env=code_runtime_env())
    except ConnectionError:
        print("No Ray cluster is running here. Start one with: ray start --head", file=sys.stderr)
        return 1

    if args.command == "start":
        try:
            start_stores(config, namespace=args.namespace)
        except ConfigError as e:
            print(f"configuration error: {e}", file=sys.stderr)
            return 1
        start_repair(config, namespace=args.namespace)
        print(f"started {len(config.store_names)} stores and the repair agent in {config.data_dir.resolve()}")
        print(f"config {config.as_dict()}")
    elif args.command == "status":
        for name, reply in status(config, namespace=args.namespace).items():
            print(f"{name}  {reply}")
        try:
            report = last_repair(namespace=args.namespace)
            print(f"repair  {report.as_dict() if report else 'no round yet'}")
        except Exception as e:
            print(f"repair  {type(e).__name__}: {e}")
    elif args.command == "repair":
        report = run_repair(namespace=args.namespace)
        print(f"{_now()} repair {report.as_dict()}")
    elif args.command == "crash":
        pid = crash_store(args.store, namespace=args.namespace)
        print(f"{_now()} crashed {args.store} (pid {pid}) with SIGKILL")
    elif args.command == "freeze":
        pid = freeze_store(config, args.store, namespace=args.namespace)
        print(f"{_now()} froze {args.store} (pid {pid}) with SIGSTOP")
    elif args.command == "resume":
        pid = resume_store(config, args.store)
        print(f"{_now()} resumed {args.store} (pid {pid})" if pid else f"{args.store} was not frozen")
    elif args.command == "corrupt":
        done = corrupt_copy(config, args.store, args.object_id)
        print(f"{_now()} damaged {args.store}'s copy of {args.object_id}" if done
              else f"{args.store} has no copy of {args.object_id}")
    elif args.command == "stop":
        stop_stores(config, namespace=args.namespace)
        print("stopped the stores and the repair agent")
    return 0


if __name__ == "__main__":
    sys.exit(main())
