"""The panel's view of the system over real stores: what «Sistema» calls in dtn.admin."""

import time
import uuid

import pytest

from dtn import admin
from dtn.config import StorageConfig
from dtn.panel import AdminSystem


@pytest.fixture
def system(ray_runtime, tmp_path):
    namespace = f"panel-{uuid.uuid4().hex[:8]}"
    config = StorageConfig(data_dir=tmp_path / "data")
    admin.start_stores(config, namespace=namespace)
    admin.start_repair(config, namespace=namespace)
    yield AdminSystem(config, namespace)
    admin.stop_stores(config, namespace=namespace)


def wait_ok(system, store, timeout=15):
    end = time.monotonic() + timeout
    while time.monotonic() < end:
        if isinstance(system.status()[store], dict):
            return True
        time.sleep(0.1)
    return False


def test_status_lists_every_store(system):
    status = system.status()
    assert list(status) == list(system.stores)
    assert all(isinstance(reply, dict) and reply["store"] == name for name, reply in status.items())


def test_frozen_store_answers_nothing_until_resumed(system):
    pid = system.freeze("store-2")
    try:
        assert system.frozen() == ["store-2"]
        started = time.monotonic()
        status = system.status()
        assert time.monotonic() - started < 4  # all stores asked at once, not one wait after another
        assert isinstance(status["store-2"], str) and isinstance(status["store-1"], dict)
    finally:
        assert system.resume("store-2") == pid
    assert system.frozen() == [] and wait_ok(system, "store-2")
    assert system.resume("store-2") is None  # resuming twice is harmless


def test_damaged_copy_is_refused_by_its_store(system):
    from dtn.errors import Corrupt
    from dtn.ray_cluster import RayCluster

    cluster = RayCluster.connect(system.config, namespace=system.namespace)
    try:
        data = b"x" * 1000
        import hashlib
        obj_id = hashlib.sha256(data).hexdigest()
        cluster.put(obj_id, data, deadline=time.monotonic() + 10, op_id="t")
        holder = next(s for s in system.stores if (system.config.data_dir / s / "objects" / obj_id).exists())
        assert system.corrupt(holder, obj_id)
        assert not system.corrupt(holder, "0" * 64)  # no copy, nothing done
        import ray
        with pytest.raises(Corrupt):
            ray.get(ray.get_actor(holder, namespace=system.namespace).get.remote(obj_id, op_id="t"))
        # A read through the cluster still returns the right bytes, from another replica.
        got, trace = cluster.get_traced(obj_id, deadline=time.monotonic() + 10, op_id="t")
        assert got == data
    finally:
        cluster.close()


def test_crashed_store_is_restarted_by_ray(system):
    before = system.status()["store-3"]["incarnation"]
    assert system.crash("store-3") > 0
    assert wait_ok(system, "store-3")
    assert system.status()["store-3"]["incarnation"] != before


def test_repair_round_and_its_report(system):
    assert system.last_repair() is None or "op_id" in system.last_repair()
    report = system.repair()
    assert list(report["unreachable"]) == [] and report["copies_failed"] == 0
    assert system.last_repair()["op_id"] == report["op_id"]



def test_freezing_a_frozen_store_answers_at_once(system):
    pid = system.freeze("store-4")
    try:
        started = time.monotonic()
        assert system.freeze("store-4") == pid
        assert time.monotonic() - started < 1
    finally:
        system.resume("store-4")
    assert system.frozen() == []
