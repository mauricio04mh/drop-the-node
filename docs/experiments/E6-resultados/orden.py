"""Imprime el orden de colocación de un objeto (native/internal/placement).

Uso: python3 orden.py OBJECT_ID [S]
"""
import hashlib
import sys

obj = sys.argv[1]
stores = [f"store-{i}" for i in range(1, int(sys.argv[2] if len(sys.argv) > 2 else 5) + 1)]
score = lambda s: hashlib.sha256(s.encode() + b"\0" + obj.encode()).digest()
print(" ".join(sorted(stores, key=score, reverse=True)))
