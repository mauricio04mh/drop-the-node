"""Dice qué objetos de una pista tienen alguna copia en los almacenes dados.

Uso: python3 a_mano.py TRACK_ID MANIFIESTO_JSON ALMACÉN...

Mira el disco de cada almacén (docker exec), no el orden de colocación: tras
una reparación puede haber copias fuera de los 3 primeros.
"""
import json
import subprocess
import sys

track, manifest, stores = sys.argv[1], json.loads(sys.argv[2]), sys.argv[3:]
have = set()
for s in stores:
    out = subprocess.run(["docker", "exec", f"dtn-{s}", "ls", "/data/objects"], capture_output=True, text=True).stdout
    have |= set(out.split())
need = [("manifiesto", track), ("inicio", manifest["init"])]
need += [(f"segmento {i}", s["id"]) for i, s in enumerate(manifest["segments"])]
missing = [name for name, obj in need if obj not in have]
print(f"{len(need) - len(missing)} de {len(need)}" + (f"; faltan: {', '.join(missing)}" if missing else ""))
