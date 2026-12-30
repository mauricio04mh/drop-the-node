#!/usr/bin/env bash
# E6: las trazas de la parte 2 del informe (docs/informe/2-operacion-y-fallos.md).
#
#   docs/experiments/E6-trazas.sh e61|e62|e63|e63b [CARPETA]
#
# Desde la raíz del repo, con Docker, Go, ffmpeg, jq y python3. Deja todo en
# CARPETA (por defecto, docs/experiments/E6-resultados). e61 vacía el clúster
# (cluster.sh wipe) y sube una pista; e62 sube dos más y provoca kill + freeze;
# e63 usa las tres pistas y parte la red; e63b vacía el clúster, vuelve a subir
# las tres pistas y parte la red igual. Se ejecutan en ese orden.
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
out=$(mkdir -p "${2:-$root/docs/experiments/E6-resultados}" && cd "${2:-$root/docs/experiments/E6-resultados}" && pwd)
here=$root/docs/experiments/E6-resultados
cluster=$root/native/deploy/cluster.sh
audio=${TMPDIR:-/tmp}/dtn-e6-audio
mkdir -p "$audio"

# El valor de la tarea 19 para la versión nativa. El resto, por defecto.
export DTN_MIN_WRITE_MBPS=2.5
export DTN_LOG_FILE=$out/dtn.log DTN_HISTORY_FILE=$out/history.jsonl DTN_FAULT_LOG=$out/faults.jsonl

bin=$(mktemp -d)
(cd "$root/native" && go build -o "$bin/" ./cmd/dtn)
export PATH=$bin:$PATH
cd "$root/native"

as() { eval "$("$cluster" env "$1")"; }
tone() { [ -f "$audio/tono-$1-$2s.flac" ] || ffmpeg -loglevel error -y -f lavfi -i "sine=frequency=$1:duration=$2" -c:a flac "$audio/tono-$1-$2s.flac"; echo "$audio/tono-$1-$2s.flac"; }
upload() { as uploader; dtn --json upload "$(tone "$1" "$2")" --title "Tono $1" --artist drop-the-node --license CC0-1.0; }
# El op_id de la última operación de ese tipo en la historia del cliente.
last_op() { jq -r --arg o "$1" 'select(.event == "invoke" and .operation == $o) | .op_id' "$DTN_HISTORY_FILE" | tail -1; }
# Las líneas de una operación, de los almacenes y del cliente.
lines_of() { { "$cluster" logs "$1"; grep -F "\"op_id\":\"$1\"" "$DTN_LOG_FILE" || true; }; }
inventory() { docker exec "dtn-$1" ls /data/objects 2>/dev/null | sort; }
now() { date +%s.%N; }
since() { python3 -c "print(f'{$(now) - $1:.1f}')"; }
log() { echo "[$(date -u +%H:%M:%S)] $*" | tee -a "$out/$step.txt"; }

e61() {
  step=e61
  : >"$out/$step.txt"
  "$cluster" wipe
  "$cluster" up | tee -a "$out/$step.txt"
  upload 440 20 | tee "$out/e61-upload.json"
  op=$(last_op upload)
  log "op_id de la subida: $op"
  "$cluster" trace "$op" >"$out/e61-traza.txt"
  lines_of "$op" >"$out/e61-registros.jsonl"
  python3 "$here/comprobar_subida.py" "$out/e61-registros.jsonl" "$(jq -r .track_id "$out/e61-upload.json")" | tee -a "$out/$step.txt"
}

e62() {
  step=e62
  : >"$out/$step.txt"
  upload 523 60 | tee "$out/e62-upload-a.json"
  upload 659 60 | tee "$out/e62-upload-b.json"
  local a b manifest seg v1 v2 all t0 rec="" s
  a=$(jq -r .track_id "$out/e62-upload-a.json")
  b=$(jq -r .track_id "$out/e62-upload-b.json")
  manifest=$(docker exec "dtn-$(python3 "$here/orden.py" "$a" | cut -d' ' -f1)" cat "/data/objects/$a")
  seg=$(jq -r '.segments[15].id' <<<"$manifest") # el que empieza en el segundo 30
  read -r v1 v2 _ <<<"$(python3 "$here/orden.py" "$seg")"
  log "pista A $a, segmento 15 $seg, orden $(python3 "$here/orden.py" "$seg")"
  log "kill a $v1 y freeze a $v2"
  all=$(for s in store-1 store-2 store-3 store-4 store-5; do inventory "$s"; done | sort -u)
  log "objetos antes del fallo: $(wc -l <<<"$all")"

  as listener
  dtn --json play --headless "$a" >"$out/e62-play-a.jsonl" &
  local pa=$!
  sleep 5
  t0=$(now)
  "$cluster" kill "$v1"
  "$cluster" freeze "$v2"
  log "fallos provocados en $(since "$t0") s"
  "$cluster" status >>"$out/$step.txt" 2>&1 || true
  dtn --json play --headless "$b" >"$out/e62-play-b.jsonl" &
  local pb=$!

  # 3 copias de todo en los almacenes accesibles: con 3 vivos y N = 3, cada
  # uno tiene que tener todos los objetos.
  local live=()
  for s in store-1 store-2 store-3 store-4 store-5; do [ "$s" = "$v1" ] || [ "$s" = "$v2" ] || live+=("$s"); done
  while [ "$(python3 -c "print(int($(now) - $t0))")" -lt 150 ]; do
    if [ -z "$rec" ]; then
      local short=0
      for s in "${live[@]}"; do
        short=$((short + $(comm -23 <(echo "$all") <(inventory "$s") | grep -c . || true)))
      done
      if [ "$short" -eq 0 ]; then rec=$(since "$t0"); log "3 copias de todo en ${live[*]} a los $rec s"; "$cluster" status >>"$out/$step.txt" 2>&1 || true; fi
    fi
    sleep 1
  done
  [ -n "$rec" ] || log "sin 3 copias de todo a los 150 s"
  wait "$pa" "$pb" || log "una reproducción terminó con error"

  local t1
  t1=$(now)
  "$cluster" start "$v1"
  "$cluster" resume "$v2"
  until "$cluster" status >/dev/null 2>&1; do sleep 0.2; done
  log "los cinco responden a los $(since "$t1") s de deshacer los fallos"
  "$cluster" status >>"$out/$step.txt" 2>&1
  local fewer=0 o n
  for o in $all; do
    n=0
    for s in store-1 store-2 store-3 store-4 store-5; do docker exec "dtn-$s" test -f "/data/objects/$o" && n=$((n + 1)); done
    [ "$n" -ge 3 ] || fewer=$((fewer + 1))
  done
  log "objetos con menos de 3 copias tras deshacer: $fewer de $(wc -l <<<"$all")"
  log "copias en total: $(for s in store-1 store-2 store-3 store-4 store-5; do inventory "$s"; done | grep -cxFf <(echo "$all"))"

  for p in a b; do
    op=$(jq -r 'select(.op_id) | .op_id' "$out/e62-play-$p.jsonl" | head -1)
    log "reproducción $p: op_id $op; $(tail -1 "$out/e62-play-$p.jsonl")"
    "$cluster" trace "$op" >"$out/e62-traza-$p.txt"
    lines_of "$op" >"$out/e62-registros-$p.jsonl"
  done
  log "segmento 15 en la traza de A:"
  grep -F "${seg:0:10}" "$out/e62-traza-a.txt" | tee -a "$out/$step.txt"
}

# La partición deja al cliente con store-1 y store-2. Después de e62 (e63) o
# con el clúster limpio y las mismas pistas (e63b).
partition_run() {
  local a=store-1 b=store-2 t id p code
  log "partición: client,$a,$b | el resto"
  "$cluster" partition "client,$a,$b" store-3,store-4,store-5
  for id in $tracks; do
    log "pista ${id:0:10}…: manifiesto y segmentos con alguna copia en $a o $b: $(
      python3 "$here/a_mano.py" "$id" "$(docker exec "dtn-$(python3 "$here/orden.py" "$id" | cut -d' ' -f1)" cat "/data/objects/$id")" "$a" "$b")"
  done

  as uploader
  t=$(now); set +e; dtn --json upload "$(tone 784 20)" --title "Tono 784" --artist drop-the-node --license CC0-1.0 >"$out/$step-upload.json" 2>&1; code=$?; set -e
  log "upload: código $code en $(since "$t") s: $(cat "$out/$step-upload.json")"
  "$cluster" trace "$(last_op upload)" >"$out/$step-traza-upload.txt"
  as listener
  for c in search list; do
    t=$(now); set +e; if [ $c = search ]; then dtn --json search tono; else dtn --json list; fi >"$out/$step-$c.json" 2>&1; code=$?; set -e
    log "$c: código $code en $(since "$t") s: $(jq -c '{complete, unreachable, titles: [.tracks[].title]}' "$out/$step-$c.json")"
  done
  for id in $tracks; do
    p=$out/$step-play-${id:0:10}.jsonl
    t=$(now); set +e; dtn --json play --headless "$id" >"$p" 2>&1; code=$?; set -e
    log "play ${id:0:10}…: código $code en $(since "$t") s: $(grep -c '"segment_received"' "$p" || true) segmentos recibidos; $(grep -E '"(started|stall_start|stall_end)"' "$p" | jq -c '{event, segment, t, withdrawal_checked}' | tr '\n' ' ') $(tail -1 "$p")"
    "$cluster" trace "$(jq -r 'select(.op_id) | .op_id' "$p" | head -1)" >"$out/$step-traza-play-${id:0:10}.txt" || true
  done

  "$cluster" heal
  log "heal"
  as uploader
  t=$(now); set +e; dtn --json upload "$(tone 784 20)" --title "Tono 784" --artist drop-the-node --license CC0-1.0 >"$out/$step-upload-tras-heal.json" 2>&1; code=$?; set -e
  log "upload tras heal: código $code en $(since "$t") s: $(cat "$out/$step-upload-tras-heal.json")"
  as listener
  t=$(now); set +e; dtn --json search tono >"$out/$step-search-tras-heal.json" 2>&1; code=$?; set -e
  log "search tras heal: código $code en $(since "$t") s: $(jq -c '{complete, unreachable, titles: [.tracks[].title]}' "$out/$step-search-tras-heal.json")"
}

e63() {
  step=e63
  : >"$out/$step.txt"
  tracks=$(jq -r .track_id "$out/e61-upload.json" "$out/e62-upload-a.json" "$out/e62-upload-b.json")
  partition_run
}

e63b() {
  step=e63b
  : >"$out/$step.txt"
  "$cluster" wipe
  "$cluster" up >>"$out/$step.txt"
  tracks=$(for t in "440 20" "523 60" "659 60"; do upload $t | jq -r .track_id; done)
  partition_run
}

"${1:?e61, e62, e63 o e63b}"
