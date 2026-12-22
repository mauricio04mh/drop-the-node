#!/usr/bin/env bash
# Runs the nodes of the system on this machine: one container per store, each
# with its own fixed address (deploy/members.json) and its own volume.
#
#   cluster.sh build         build the image
#   cluster.sh up            build and start every node, and wait until all answer
#   cluster.sh status        ask every store who it is
#   cluster.sh stats         ask every store how it is doing
#   cluster.sh crash NODE    kill only the store; its supervisor starts it again
#   cluster.sh kill NODE     stop a node dead, as if its machine lost power
#   cluster.sh start NODE    start it again, with the disk it had
#   cluster.sh logs [OP_ID]  logs of every node, or only the lines of one operation
#   cluster.sh trace OP_ID   one operation, in order, through the nodes and the
#                            client (its log is DTN_LOG_FILE, or logs/dtn.log)
#   cluster.sh down          remove nodes and network; the data stays
#   cluster.sh wipe          the same, and delete the data
#
# DTN_* variables set when a node is created reach its store, except those this
# script decides. Docker never restarts a node by itself.
set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
members=$here/members.json
image=dtn-node
network=dtn-net
subnet=10.77.0.0/24

# "name ip" for each store. The member file keeps one store per line.
nodes() {
  sed -nE 's/.*"name": *"([^"]+)".*"address": *"([^":]+):.*/\1 \2/p' "$members"
}

container() { echo "dtn-$1"; }
volume() { echo "dtn-data-$1"; }

require_node() {
  nodes | grep -q "^$1 " || { echo "no such node: $1 (see $members)" >&2; exit 2; }
}

build() { docker build -q -t "$image" -f "$here/Dockerfile" "$here/.." >/dev/null; }

create_node() {
  local name=$1 ip=$2 settings=() v
  for v in $(compgen -e DTN_ || true); do
    case $v in
      DTN_MEMBERS_FILE | DTN_STORE_NAME | DTN_DATA_DIR | DTN_TLS_*) ;;
      *) settings+=(-e "$v") ;;
    esac
  done
  docker run -d --name "$(container "$name")" --hostname "$name" \
    --network "$network" --ip "$ip" --restart no \
    -v "$(volume "$name")":/data -v "$members":/etc/dtn/members.json:ro \
    -e DTN_STORE_NAME="$name" -e DTN_DATA_DIR=/data -e DTN_MEMBERS_FILE=/etc/dtn/members.json \
    ${settings[@]+"${settings[@]}"} "$image" >/dev/null
}

up() {
  build
  docker network inspect "$network" >/dev/null 2>&1 ||
    docker network create --subnet "$subnet" "$network" >/dev/null
  local name ip
  while read -r name ip; do
    if docker container inspect "$(container "$name")" >/dev/null 2>&1; then
      docker start "$(container "$name")" >/dev/null
    else
      create_node "$name" "$ip"
    fi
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
  docker run --rm -i --network "$network" -v "$members":/etc/dtn/members.json:ro \
    -e DTN_MEMBERS_FILE=/etc/dtn/members.json --entrypoint dtn-admin "$image" "$@"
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
  trace) [ -n "${2:-}" ] || { echo "trace needs an operation id" >&2; exit 2; }; trace "$2" ;;
  crash) require_node "${2:-}"; docker exec "$(container "$2")" pkill -KILL -x /usr/local/bin/dtn-store ;;
  kill) require_node "${2:-}"; docker kill "$(container "$2")" >/dev/null ;;
  start) require_node "${2:-}"; docker start "$(container "$2")" >/dev/null ;;
  *) sed -n '2,/^set /{/^set /d;s/^# \{0,1\}//;p;}' "${BASH_SOURCE[0]}"; exit 2 ;;
esac
