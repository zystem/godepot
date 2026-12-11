#!/usr/bin/env bash
# What the tests need on this machine, started and stopped by one command:
#   a rqlite cluster of three nodes for godepot (127.0.0.1:24801), and a blobgate (127.0.0.1:24803) with a rqlite cluster of its own (127.0.0.1:24802), two nodes that are directories, one store
#   with dedup "tenant". Each cluster is reached through one address that sends each connection to a ready node in turn, as a Service of Kubernetes does (tools/rqcluster): never a single
#   rqlite node, which has no forwarding to a leader and no election.
# blobgate is the image BLOBGATE_IMAGE (for example ghcr.io/zystem/blobgate:0.17.1), or the program BLOBGATE_BIN (or `blobgate` in the PATH).
#   eval "$(tools/test/blobgate-stand.sh start)"   starts them, and sets the GODEPOT_* variables the tests read
#   tools/test/blobgate-stand.sh stop              stops and removes them
set -euo pipefail
dir="${GODEPOT_STAND_DIR:-${TMPDIR:-/tmp}/godepot-bg-stand}"
tenant=godepot secret=a-godepot-secret-16-chars admin=an-admin-token-16-chars
# GODEPOT_STAND_PORT: the first of the three ports of the stand (godepot's rqlite, blobgate's rqlite, blobgate), 24801 when it is not set; below 32768, out of the kernel's own range
base="${GODEPOT_STAND_PORT:-24801}"
[ "$base" -ge 1024 ] && [ $((base + 2)) -lt 32768 ] || { echo "blobgate-stand: GODEPOT_STAND_PORT=$base: the three ports must be from 1024 to 32767" >&2; exit 2; }
rq=$base bg_rq=$((base + 1)) port=$((base + 2))

wait_for() { for _ in $(seq 90); do curl -sf "$1" >/dev/null && return 0; sleep 0.5; done; echo "blobgate-stand: $1 does not answer" >&2; return 1; }
# GODEPOT_STAND_BLOBGATE_ENV: more settings for blobgate, space separated (BLOBGATE_THREADS=64)
env_for_blobgate=(BLOBGATE_RQLITE_URL="http://127.0.0.1:$bg_rq" BLOBGATE_PORT="$port" BLOBGATE_SHIM_PORT=0
  BLOBGATE_TENANTS="$tenant=$secret" BLOBGATE_ADMIN_TOKEN="$admin" BLOBGATE_SEAL_KEY=a-seal-key-16-chars-long ${GODEPOT_STAND_BLOBGATE_ENV:-})

# launch_program starts the program of blobgate (not the image) and records its pid.
launch_program() {
  bin="${BLOBGATE_BIN:-$(command -v blobgate || true)}"
  [ -x "$bin" ] || { echo "blobgate-stand: set BLOBGATE_IMAGE or BLOBGATE_BIN" >&2; exit 1; }
  env "${env_for_blobgate[@]}" nohup "$bin" >>"$dir/blobgate.log" 2>&1 &
  echo $! >"$dir/pid"
}

case "${1:-}" in
start)
  "$0" stop >/dev/null 2>&1 || true
  mkdir -p "$dir/n1" "$dir/n2" "$dir/p1"
  # the rqlite image is the one of internal/rqtest (rqtest.Image)
  (cd "$(dirname "$0")/../.." && go build -o "$dir/rqcluster" ./tools/rqcluster)
  for p in "$rq" "$bg_rq"; do
    nohup "$dir/rqcluster" -nodes 3 -listen "127.0.0.1:$p" >>"$dir/rqcluster-$p.log" 2>&1 &
    echo $! >"$dir/rqcluster-$p.pid"
  done
  for p in "$rq" "$bg_rq"; do
    for _ in $(seq 240); do
      grep -q '^rqlite: ' "$dir/rqcluster-$p.log" 2>/dev/null && break
      kill -0 "$(cat "$dir/rqcluster-$p.pid")" 2>/dev/null || break
      sleep 0.5
    done
    grep '^rqlite: ' "$dir/rqcluster-$p.log" >&2 || { echo "blobgate-stand: the rqlite cluster at $p did not start" >&2; cat "$dir/rqcluster-$p.log" >&2; exit 1; }
  done
  if [ -n "${BLOBGATE_IMAGE:-}" ]; then
    nodes='":local:/data/n1"},{"remote":":local:/data/n2"'
    docker run -d --name godepot-stand-bg --network host --read-only --tmpfs /data:rw,mode=1777,size=2g \
      $(printf -- '-e %s ' "${env_for_blobgate[@]}") "$BLOBGATE_IMAGE" >/dev/null
  else
    nodes="\":local:$dir/n1\"},{\"remote\":\":local:$dir/n2\""
    # GODEPOT_STAND_NODES=1: one node, for the tests that write a lot
    [ "${GODEPOT_STAND_NODES:-2}" = 1 ] && nodes="\":local:$dir/n1\""
    launch_program
  fi
  wait_for "http://127.0.0.1:$port/readyz"
  curl -sf -X PUT "http://127.0.0.1:$port/v1/admin/stores/main" -H "Authorization: Bearer $admin" \
    -d "{\"kind\":\"mirror\",\"default\":true,\"dedup\":\"tenant\",\"nodes\":[{\"remote\":$nodes}]}" >/dev/null
  # a store that cannot link, for the test that says so
  plain='":local:/data/p1"'; [ -n "${BLOBGATE_IMAGE:-}" ] || plain="\":local:$dir/p1\""
  curl -sf -X PUT "http://127.0.0.1:$port/v1/admin/stores/plain" -H "Authorization: Bearer $admin" \
    -d "{\"kind\":\"mirror\",\"nodes\":[{\"remote\":$plain}]}" >/dev/null
  echo "export GODEPOT_RQLITE_URL=http://127.0.0.1:$rq GODEPOT_BLOBGATE_URL=http://127.0.0.1:$port GODEPOT_BLOBGATE_TENANT=$tenant GODEPOT_BLOBGATE_SECRET=$secret GODEPOT_BLOBGATE_STORE=main GODEPOT_SEAL_KEY_FILE=$dir/seal.key"
  ;;
kill-blobgate) # kill -9 of the program (the stand of the program, not the image), as a power cut would
  kill -9 "$(cat "$dir/pid")"
  ;;
start-blobgate) # starts it again, on the same database and the same nodes
  launch_program
  wait_for "http://127.0.0.1:$port/readyz"
  ;;
stop)
  [ -f "$dir/pid" ] && kill "$(cat "$dir/pid")" 2>/dev/null || true
  for f in "$dir"/rqcluster-*.pid; do
    [ -f "$f" ] || continue
    pid="$(cat "$f")"; kill "$pid" 2>/dev/null || true
    # rqcluster removes its containers when it ends
    for _ in $(seq 40); do kill -0 "$pid" 2>/dev/null || break; sleep 0.25; done
  done
  docker rm -f godepot-stand-bg >/dev/null 2>&1 || true
  rm -rf "$dir"
  ;;
*) echo "usage: $0 start|stop|kill-blobgate|start-blobgate" >&2; exit 2 ;;
esac
