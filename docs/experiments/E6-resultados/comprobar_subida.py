"""Comprueba la traza de una subida (E6.1) a partir de sus líneas de registro.

Uso: python3 comprobar_subida.py REGISTROS.jsonl TRACK_ID

REGISTROS.jsonl son las líneas del op_id de la subida, de los almacenes y del
cliente: `cluster.sh logs OP_ID` más las del cliente en DTN_LOG_FILE.
"""
import hashlib
import json
import sys
from collections import defaultdict
from datetime import datetime

STORES = [f"store-{i}" for i in range(1, 6)]
N = 3


def order(obj_id):
    # El orden de colocación de native/internal/placement: SHA-256(nombre ‖ 0 ‖ id).
    score = lambda s: hashlib.sha256(s.encode() + b"\0" + obj_id.encode()).digest()
    return sorted(STORES, key=score, reverse=True)


def when(line):
    t = line["time"]
    # La hora trae nanosegundos; datetime solo admite microsegundos.
    head, _, rest = t.partition(".")
    frac = "".join(c for c in rest if c.isdigit())[:6]
    zone = rest[len("".join(c for c in rest if c.isdigit())):]
    zone = "+00:00" if zone in ("Z", "") else zone
    return datetime.fromisoformat(f"{head}.{frac}{zone}")


def main(path, track):
    lines = [json.loads(l) for l in open(path) if l.strip()]
    stores = [l for l in lines if l.get("node", "client") != "client"]
    tomb = {l["node"] for l in stores if l.get("call") == "tombstones" and l["event"] == "response" and l.get("result") == "ok"}
    puts = defaultdict(list)
    for l in stores:
        if l.get("call") == "put" and l["event"] == "response":
            puts[l["id"]].append(l)
    attempts = {l.get("attempt") for l in stores}

    print(f"lápidas: respondieron {len(tomb)} de 5 ({', '.join(sorted(tomb))})")
    print(f"objetos escritos: {len(puts)} (manifiesto incluido)")
    ok = True
    for obj, rs in sorted(puts.items(), key=lambda kv: min(when(r) for r in kv[1])):
        got = sorted(r["node"] for r in rs)
        want = sorted(order(obj)[:N])
        mark = "ok" if got == want and all(r["result"] == "ok" for r in rs) else "DISTINTO"
        ok &= mark == "ok"
        tag = " (manifiesto)" if obj == track else ""
        print(f"  {obj[:10]}…{tag}: {', '.join(got)}; los 3 primeros de su orden: {', '.join(want)}: {mark}")
    first_manifest = min(when(r) for r in puts[track]) if track in puts else None
    last_other = max(when(r) for o, rs in puts.items() if o != track for r in rs)
    print(f"el manifiesto empieza después de la última respuesta de las demás escrituras: {first_manifest > last_other}"
          f" ({(first_manifest - last_other).total_seconds() * 1000:.1f} ms después)")
    print(f"intentos distintos de 1: {sorted(a for a in attempts if a not in (None, 1))}")
    client = [l for l in lines if l.get("node") == "client" and l.get("event") == "operation" and "ms" in l]
    for l in client:
        print(f"operación completa en el cliente: {l['ms']} ms, resultado {l['result']}")
    print("todo como se predijo" if ok and first_manifest > last_other else "hay diferencias")


if __name__ == "__main__":
    main(*sys.argv[1:])
