"""What is not an operation of the contract but is in § 6: configuration
errors (code 1), no stores running (code 4) and the log file."""

import json
import re
from pathlib import Path

import pytest

from cli import NOT_FOUND, OK, UNAVAILABLE

CONFIG_ERROR = 1


@pytest.mark.parametrize("variable, value", [("DTN_NUM_STORES", "4"), ("DTN_REPLICAS", "2")])
def test_another_s_or_n_than_the_stores_is_a_configuration_error(dtn, variable, value):
    """§ 6: an S or an N different from the stores' ends with code 1, not with
    a result of the contract."""
    r = dtn.list(extra_env={variable: value})
    assert r.code == CONFIG_ERROR, r
    assert r.out == "", "nothing is printed as a result"


@pytest.mark.native_only("permissions: a missing certificate is a configuration error (§ 2.7, § 6)")
def test_without_a_certificate_nothing_reaches_a_store(dtn, workdir):
    r = dtn.list(extra_env={"DTN_TLS_CERT": str(workdir / "no-such-certificate.pem")})
    assert r.code == CONFIG_ERROR, r


def test_with_no_stores_running_writes_and_play_are_unavailable(dtn, no_stores, audio):
    """§ 6, code 4: "no hay almacenes en marcha a los que conectarse"."""
    up = dtn.upload(audio(), "Sin almacenes", "Ana", extra_env=no_stores)
    assert up.code == UNAVAILABLE, up
    assert dtn.play("c" * 64, extra_env=no_stores).code == UNAVAILABLE
    assert dtn.withdraw("c" * 64, extra_env=no_stores).code == UNAVAILABLE


NO_STORES_SEARCH = "search and list with no stores running (§ 6, code 4)"


@pytest.mark.prototype_only(NO_STORES_SEARCH)
def test_the_prototype_search_with_no_stores_is_unavailable(dtn, no_stores):
    r = dtn.list(extra_env=no_stores)
    assert r.code == UNAVAILABLE, r


@pytest.mark.native_only(NO_STORES_SEARCH)
def test_the_native_search_with_no_stores_is_empty_and_incomplete(dtn, no_stores):
    r = dtn.list(extra_env=no_stores)
    assert r.code == OK, r
    body = r.json()
    assert body["tracks"] == [] and body["complete"] is False
    assert sorted(body["unreachable"]) == [f"store-{i}" for i in range(1, 6)]


def test_every_operation_leaves_its_op_id_in_the_log_and_not_in_the_output(dtn):
    """§ 6: each command logs to DTN_LOG_FILE, never mixed with the output."""
    r = dtn.withdraw("b" * 64)
    assert r.code == NOT_FOUND, r
    op_id = r.error()["op_id"]
    assert re.fullmatch(r"[0-9a-f]+", op_id), op_id
    assert op_id in Path(dtn.log).read_text()
    assert r.out == ""
    # The error output holds the error object and nothing else (no log lines without -v).
    [line] = [x for x in r.err.splitlines() if x.strip()]
    assert json.loads(line)["op_id"] == op_id


@pytest.mark.known_defect(
    "contract § 2.1 says every error carries its op_id, but both versions give null when the operation never "
    "started; the contract is fixed in fix/contract-findings"
)
@pytest.mark.parametrize("case", ["configuration", "no stores running", "forbidden"])
def test_errors_before_the_operation_carry_an_op_id(dtn, target, no_stores, audio, case):
    """§ 2.1: "Todo error lleva un mensaje legible y el identificador de la operación"."""
    if case == "configuration":
        r = dtn.list(extra_env={"DTN_NUM_STORES": "4"})
    elif case == "no stores running":
        r = dtn.upload(audio(), "Sin almacenes", "Ana", extra_env=no_stores)
    else:
        if target != "native":
            pytest.skip("expected difference, only the native version: permissions (§ 2.7)")
        r = dtn("withdraw", "a" * 64, "--reason", "x", role="listener")
    assert r.code != OK, r
    assert r.error()["op_id"], r
