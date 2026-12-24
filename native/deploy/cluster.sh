#!/usr/bin/env bash
# Runs the nodes of the system on this machine: one container per store, each
# with its own fixed address (deploy/members.json) and its own volume.
#
#   cluster.sh build         build the image
#   cluster.sh up            build and start every node, and wait until all answer
#   cluster.sh status        ask every store who it is
#   cluster.sh stats         ask every store how it is doing
#   cluster.sh logs [OP_ID]  logs of every node, or only the lines of one operation
#   cluster.sh trace OP_ID   one operation, in order, through the nodes and the
#                            client (its log is DTN_LOG_FILE, or logs/dtn.log)
#   cluster.sh certs R/NAME  make a certificate for someone else: NAME with the
#                            role R (listener, uploader, curator or admin)
#   cluster.sh env NAME      the variables dtn needs to be NAME, for eval
#   cluster.sh down          remove nodes and network; the data stays
#   cluster.sh wipe          the same, and delete the data
#
# "up" makes what is missing in deploy/certs: the authority, a certificate per
# node, and one for each role with the name of the role. Each node gets only its
# own. The authority's key (ca.key) stays there: whoever has it can be anyone. To
# renew everything, or because a key was stolen: down, delete deploy/certs, up.
#
# Faults, each one written with its time to DTN_FAULT_LOG (logs/faults.jsonl):
#
#   cluster.sh crash NODE       kill only the store; its supervisor starts it again
#   cluster.sh kill NODE        stop a node dead, as if its machine lost power
#   cluster.sh start NODE       start it again, with the disk it had
#   cluster.sh lose-disk NODE   stop it dead and start it with an empty disk
#   cluster.sh freeze NODE      stop its store without ending it: it hangs
#   cluster.sh resume NODE      let it go on
#   cluster.sh corrupt NODE ID  change one byte of its copy of an object
#   cluster.sh netem NODE ...   what the node sends suffers this, in the words of
#                               tc netem: delay 300ms 50ms, loss 5%...
#   cluster.sh mute NODE        the node hears, but nothing it sends arrives
#   cluster.sh partition A B... cut the network between groups of nodes. A group
#                               is a list with commas; "client" is this machine,
#                               which reaches every group if it is in none.
#                               status, stats and trace still see every node
#   cluster.sh heal             undo partition, mute and netem in every node
#
# A node that starts again has a new network, without its netem or mute. It
# stays cut off by a partition, because the other groups still ignore it.
#
# DTN_* variables set when a node is created reach its store, except those this
# script decides. Docker never restarts a node by itself. VOLUME_PREFIX
# (dtn-data) chooses another set of disks.
set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
members=$here/members.json
certs=$here/certs
image=dtn-node
network=dtn-net
subnet=10.77.0.0/24
client_ip=10.77.0.1

# "name ip" for each store. The member file keeps one store per line.
nodes() {
  sed -nE 's/.*"name": *"([^"]+)".*"address": *"([^":]+):.*/\1 \2/p' "$members"
}

container() { echo "dtn-$1"; }
volume() { echo "${VOLUME_PREFIX:-dtn-data}-$1"; }

require_node() {
  nodes | grep -q "^$1 " || { echo "no such node: $1 (see $members)" >&2; exit 2; }
}

build() { docker build -q --target node -t "$image" -f "$here/Dockerfile" "$here/.." >/dev/null; }

# The key of the authority is seen only by this container, which ends at once.
certs() {
  mkdir -p -m 700 "$certs"
  docker run --rm --network none --user "$(id -u):$(id -g)" -v "$certs":/certs --entrypoint dtn-certs "$image" /certs "$@"
}

own_certs() {
  local name ip all=(listener/listener uploader/uploader curator/curator admin/admin)
  while read -r name ip; do all+=("store/$name"); done < <(nodes)
  certs "${all[@]}"
}

# Copied, not mounted: the key belongs to the user of the node, not to ours.
give_certs() {
  tar -C "$certs" --owner=10001 --group=10001 -cf - ca.crt "$1.crt" "$1.key" |
    docker cp -q - "$(container "$1"):/etc/dtn/tls"
}

env_of() {
  [ -f "$certs/$1.crt" ] || { echo "no certificate for $1: $0 certs ROLE/$1" >&2; exit 2; }
  printf 'export DTN_%s=%q\n' MEMBERS_FILE "$members" \
    TLS_CA "$certs/ca.crt" TLS_CERT "$certs/$1.crt" TLS_KEY "$certs/$1.key"
}

create_node() {
  local name=$1 ip=$2 settings=() v
  for v in $(compgen -e DTN_ || true); do
    case $v in
      DTN_MEMBERS_FILE | DTN_STORE_NAME | DTN_DATA_DIR | DTN_TLS_* | DTN_FAULT_LOG) ;;
      *) settings+=(-e "$v") ;;
    esac
  done
  docker create --name "$(container "$name")" --hostname "$name" \
    --network "$network" --ip "$ip" --restart no \
    -v "$(volume "$name")":/data -v "$members":/etc/dtn/members.json:ro \
    -e DTN_STORE_NAME="$name" -e DTN_DATA_DIR=/data -e DTN_MEMBERS_FILE=/etc/dtn/members.json \
    -e DTN_TLS_CA=/etc/dtn/tls/ca.crt -e DTN_TLS_CERT=/etc/dtn/tls/"$name".crt -e DTN_TLS_KEY=/etc/dtn/tls/"$name".key \
    ${settings[@]+"${settings[@]}"} "$image" >/dev/null
}

up() {
  build
  own_certs
  docker network inspect "$network" >/dev/null 2>&1 ||
    docker network create --subnet "$subnet" "$network" >/dev/null
  local name ip
  while read -r name ip; do
    docker container inspect "$(container "$name")" >/dev/null 2>&1 || create_node "$name" "$ip"
    give_certs "$name"
    docker start "$(container "$name")" >/dev/null
  done < <(nodes)
  local i
  for i in $(seq 20); do
    if status >/dev/null 2>&1; then status; return; fi
    sleep 0.5
  done
  status || true
  echo "not every node answers; see: $0 logs" >&2
  return 1
}

admin() {
  docker run --rm -i --network "$network" --user "$(id -u):$(id -g)" \
    -v "$members":/etc/dtn/members.json:ro -e DTN_MEMBERS_FILE=/etc/dtn/members.json \
    -v "$certs/ca.crt":/tls/ca.crt:ro -v "$certs/admin.crt":/tls/admin.crt:ro -v "$certs/admin.key":/tls/admin.key:ro \
    -e DTN_TLS_CA=/tls/ca.crt -e DTN_TLS_CERT=/tls/admin.crt -e DTN_TLS_KEY=/tls/admin.key --entrypoint dtn-admin "$image" "$@"
}

status() { admin status </dev/null; }
stats() { admin stats </dev/null; }

logs() {
  local name ip
  while read -r name ip; do
    docker logs "$(container "$name")" 2>&1 |
      if [ -n "${1:-}" ]; then grep -F "\"op_id\":\"$1\"" || true; else cat; fi
  done < <(nodes)
}

trace() {
  local client=${DTN_LOG_FILE:-logs/dtn.log}
  {
    logs "$1"
    if [ -f "$client" ]; then grep -F "\"op_id\":\"$1\"" "$client" || true; fi
  } | admin trace "$1"
}

# ---------------------------------------------------------------------------
# Faults

record() {
  local file=${DTN_FAULT_LOG:-logs/faults.jsonl}
  mkdir -p "$(dirname "$file")"
  printf '{"time":"%s","event":"fault","fault":"%s","args":"%s"}\n' \
    "$(date -u +%Y-%m-%dT%H:%M:%S.%NZ)" "$1" "${*:2}" >>"$file"
}

running() { [ "$(docker container inspect -f '{{.State.Running}}' "$(container "$1")" 2>/dev/null)" = true ]; }

signal_store() { docker exec "$(container "$1")" pkill "-$2" -x /usr/local/bin/dtn-store; }

lose_disk() {
  docker kill "$(container "$1")" >/dev/null 2>&1 || true
  docker run --rm -v "$(volume "$1")":/data --entrypoint find "$image" /data -mindepth 1 -delete
  docker start "$(container "$1")" >/dev/null
}

corrupt() {
  [[ $2 =~ ^[0-9a-f]{64}$ ]] || { echo "not an object id: $2" >&2; exit 2; }
  # The first byte of an object is never 0xff: text, or the size of a box.
  docker exec "$(container "$1")" sh -c \
    'test -f "$1" && printf "\377" | dd of="$1" bs=1 count=1 conv=notrunc 2>/dev/null' sh "/data/objects/$2" ||
    { echo "$1 has no copy of $2" >&2; exit 1; }
}

fault_tools() { docker build -q --target faults -t dtn-faults -f "$here/Dockerfile" "$here/.." >/dev/null; }

# Run a tool inside the network of a node.
in_network() {
  docker run --rm -i --network "container:$(container "$1")" --cap-drop ALL --cap-add NET_ADMIN dtn-faults "${@:2}"
}

netem() {
  running "$1" || { echo "$1 is not running" >&2; exit 1; }
  fault_tools
  in_network "$1" tc qdisc replace dev eth0 root netem "${@:2}"
}

# Rules replace the earlier ones in one step, so a partition can turn into
# another without the network being whole in between.
mute() {
  running "$1" || { echo "$1 is not running" >&2; exit 1; }
  fault_tools
  in_network "$1" nft -f - <<'EOF_RULES'
add table ip dtn_mute
delete table ip dtn_mute
table ip dtn_mute {
  chain output {
    type filter hook output priority 0
    oifname "eth0" drop
  }
}
EOF_RULES
}

# Each node ignores what comes from other groups. Nobody gets an error, as in
# a real partition: messages just do not arrive.
partition() {
  local -A group=() ip_of=([client]=$client_ip)
  local name ip g=0 list
  while read -r name ip; do ip_of[$name]=$ip; done < <(nodes)
  for list in "$@"; do
    g=$((g + 1))
    for name in ${list//,/ }; do
      [ -n "${ip_of[$name]:-}" ] || { echo "no such node: $name (see $members)" >&2; exit 2; }
      [ -z "${group[$name]:-}" ] || { echo "$name is in two groups" >&2; exit 2; }
      group[$name]=$g
    done
  done
  while read -r name ip; do
    [ -n "${group[$name]:-}" ] || { echo "$name is in no group" >&2; exit 2; }
  done < <(nodes)
  fault_tools
  local other ignored pids=() pid
  while read -r name ip; do
    if ! running "$name"; then
      echo "$name is not running: only the others will ignore it" >&2
      continue
    fi
    ignored=
    for other in "${!group[@]}"; do
      [ "${group[$other]}" = "${group[$name]}" ] || ignored+=${ignored:+, }${ip_of[$other]}
    done
    in_network "$name" nft -f - <<EOF_RULES &
add table ip dtn_partition
delete table ip dtn_partition
table ip dtn_partition {
  chain input {
    type filter hook input priority 0
    ${ignored:+ip saddr { $ignored \} drop}
  }
}
EOF_RULES
    pids+=($!)
  done < <(nodes)
  for pid in "${pids[@]}"; do wait "$pid" || { echo "the partition is not complete" >&2; exit 1; }; done
}

heal() {
  fault_tools
  local name ip pids=() pid
  while read -r name ip; do
    running "$name" || continue
    in_network "$name" sh -c '
      for t in dtn_partition dtn_mute; do nft add table ip $t && nft delete table ip $t || exit 1; done
      if tc qdisc show dev eth0 root | grep -q netem; then tc qdisc del dev eth0 root; fi' </dev/null & # or it would read the list
    pids+=($!)
  done < <(nodes)
  for pid in "${pids[@]}"; do wait "$pid" || { echo "not every node is healed" >&2; exit 1; }; done
}

# ---------------------------------------------------------------------------

down() {
  local name ip
  while read -r name ip; do
    docker rm -f "$(container "$name")" >/dev/null 2>&1 || true
  done < <(nodes)
  docker network rm "$network" >/dev/null 2>&1 || true
}

wipe() {
  down
  local name ip
  while read -r name ip; do
    docker volume rm "$(volume "$name")" >/dev/null 2>&1 || true
  done < <(nodes)
}

case ${1:-} in
  build | up | status | stats | down | wipe) "$1" ;;
  logs) logs "${2:-}" ;;
  certs) [ -n "${2:-}" ] || { echo "certs needs ROLE/NAME" >&2; exit 2; }; build; certs "${@:2}" ;;
  env) [ -n "${2:-}" ] || { echo "env needs a name" >&2; exit 2; }; env_of "$2" ;;
  trace) [ -n "${2:-}" ] || { echo "trace needs an operation id" >&2; exit 2; }; trace "$2" ;;
  crash) require_node "${2:-}"; signal_store "$2" KILL; record "$@" ;;
  freeze) require_node "${2:-}"; signal_store "$2" STOP; record "$@" ;;
  resume) require_node "${2:-}"; signal_store "$2" CONT; record "$@" ;;
  kill) require_node "${2:-}"; docker kill "$(container "$2")" >/dev/null; record "$@" ;;
  start) require_node "${2:-}"; docker start "$(container "$2")" >/dev/null; record "$@" ;;
  lose-disk) require_node "${2:-}"; lose_disk "$2"; record "$@" ;;
  corrupt) require_node "${2:-}"; corrupt "$2" "${3:-}"; record "$@" ;;
  netem) require_node "${2:-}"; [ $# -gt 2 ] || { echo "netem needs what to do" >&2; exit 2; }; netem "${@:2}"; record "$@" ;;
  mute) require_node "${2:-}"; mute "$2"; record "$@" ;;
  partition) [ $# -gt 2 ] || { echo "partition needs two groups or more" >&2; exit 2; }; partition "${@:2}"; record "$@" ;;
  heal) heal; record "$@" ;;
  *) sed -n '2,/^set /{/^set /d;s/^# \{0,1\}//;p;}' "${BASH_SOURCE[0]}"; exit 2 ;;
esac
