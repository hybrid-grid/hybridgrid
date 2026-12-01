#!/usr/bin/env bash
# Experiments for the round-trip time (RTT) probe of the latency-aware
# schedulers (scheduler review finding L1). Results and their analysis:
# docs/thesis/thi-nghiem-rtt.md; analysis script: scripts/analyze_rtt.py.
#
# Four workers run on this machine, each behind its own route of
# test/tools/netemproxy with a different one-way delay, so the coordinator
# and the client reach them over links of known latency.
#
#   E0  proxy calibration: TCP echo round trips through each route
#   E1  probe accuracy: the coordinator's measured RTT per worker, at rest,
#       and its response to a step change of one link's delay
#   E2  LinUCB feature [8] per candidate, old vs new coordinator
#   E3  build time and task placement, old vs new, p2c and hybrid-linucb,
#       in randomized complete blocks
#
# Usage:
#   BIN_OLD=<dir with hg-coord before the fix> BIN_NEW=<dir with hg-coord,
#   hg-worker, hgbuild, netemproxy after it> WORKLOAD=<C/C++ project with a
#   Makefile> scripts/exp_rtt.sh
set -euo pipefail

BIN_OLD="${BIN_OLD:?BIN_OLD required}"
BIN_NEW="${BIN_NEW:?BIN_NEW required}"
export BIN_NEW
WORKLOAD="${WORKLOAD:?WORKLOAD required}"
OUT="${OUT:-/tmp/exp_rtt_$(date +%Y%m%d_%H%M%S)}"
REPS="${REPS:-8}"
JOBS="${JOBS:-8}"
SLOTS="${SLOTS:-2}"                 # max parallel tasks per worker
DELAYS="${DELAYS:-0 1 5 25}"        # one-way delay per worker, ms
SEED="${SEED:-20261201}"
ARMS="${ARMS:-old:p2c new:p2c old:hybrid-linucb new:hybrid-linucb}"
TOKEN=exp-rtt
COORD=127.0.0.1:9000
OPS=127.0.0.1:8080
CONTROL=127.0.0.1:7070

mkdir -p "$OUT/runs" "$OUT/logs"
echo "Output: $OUT"
{
	echo "date: $(date -u +%Y-%m-%dT%H:%M:%SZ)"
	echo "host: $(uname -sm), $(sysctl -n hw.ncpu 2>/dev/null || nproc) CPUs"
	echo "delays_ms_one_way: $DELAYS"
	echo "reps: $REPS"
	echo "jobs: $JOBS"
	echo "slots_per_worker: $SLOTS"
	echo "seed: $SEED"
	echo "arms: $ARMS"
	echo "workload: $WORKLOAD ($(ls "$WORKLOAD"/src | wc -l | tr -d ' ') sources)"
} >"$OUT/meta.txt"

PIDS=""
COORD_PID=""
cleanup() {
	[ -n "$COORD_PID" ] && kill "$COORD_PID" 2>/dev/null || true
	for p in $PIDS; do kill "$p" 2>/dev/null || true; done
	wait 2>/dev/null || true
}
trap cleanup EXIT

# --- proxy and workers (shared by every run) ---------------------------------
routes=""
i=0
for d in $DELAYS; do
	routes="$routes -route w$i,127.0.0.1:$((61000 + i)),127.0.0.1:$((51000 + i)),$d"
	i=$((i + 1))
done
NWORKERS=$i
# shellcheck disable=SC2086
"$BIN_NEW/netemproxy" $routes -control "$CONTROL" >"$OUT/logs/proxy.log" 2>&1 &
PIDS="$PIDS $!"
# Workers exit if their first handshake fails, so they start once the
# first coordinator is up; after that they re-register by themselves
# whenever a new coordinator replaces the previous one.
WORKERS_UP=""
start_workers() {
	local i=0 d
	for d in $DELAYS; do
		"$BIN_NEW/hg-worker" serve --coordinator "$COORD" --token "$TOKEN" --worker-id "w$i" \
			--port $((51000 + i)) --http-port $((52000 + i)) --advertise-address "127.0.0.1:$((61000 + i))" \
			--max-parallel "$SLOTS" --project-store-dir "$OUT/stores/w$i" --usage-interval 0 \
			>>"$OUT/logs/worker-w$i.log" 2>&1 &
		PIDS="$PIDS $!"
		i=$((i + 1))
	done
	WORKERS_UP=1
}

start_coord() { # bin scheduler tag [extra flags]
	local bin=$1 sched=$2 tag=$3
	shift 3
	rm -rf "$OUT/data/$tag"
	local diag=""
	case "$sched" in *linucb*) diag=--diag-candidates ;; esac
	# shellcheck disable=SC2086
	"$bin/hg-coord" serve --token "$TOKEN" --scheduler="$sched" --warm-start=10 \
		--data-dir "$OUT/data/$tag" --task-log "$OUT/runs/$tag.jsonl" $diag ${1+"$@"} \
		>"$OUT/logs/coord-$tag.log" 2>&1 &
	COORD_PID=$!
	sleep 1
	[ -z "$WORKERS_UP" ] && start_workers
	local waited=0
	until [ "$(grep -c 'Worker registered' "$OUT/logs/coord-$tag.log" 2>/dev/null || true)" -ge "$NWORKERS" ]; do
		sleep 1
		waited=$((waited + 1))
		if [ $waited -gt 60 ]; then
			echo "workers did not register with $tag" >&2
			exit 1
		fi
	done
	sleep 12 # same settling time for every arm: two probe rounds at 5s
}

stop_coord() {
	kill "$COORD_PID" 2>/dev/null || true
	wait "$COORD_PID" 2>/dev/null || true
	COORD_PID=""
	sleep 2
}

new_flags() { # the probe flag only exists after the fix
	if [ "$1" = new ]; then echo "--rtt-probe-interval=${2:-5s}"; fi
}

build() { # tag -> appends "tag,seconds,exit" to builds.csv
	local tag=$1
	make -C "$WORKLOAD" clean >/dev/null
	local t0 t1 rc=0
	t0=$(python3 -c 'import time; print(time.time())')
	(cd "$WORKLOAD" && HG_TOKEN=$TOKEN HG_NO_CACHE=1 "$BIN_NEW/hgbuild" --coordinator "$COORD" --no-fallback \
		make -j"$JOBS" >"$OUT/logs/build-$tag.log" 2>&1) || rc=$?
	t1=$(python3 -c 'import time; print(time.time())')
	echo "$tag,$(python3 -c "print(round($t1-$t0,3))"),$rc" >>"$OUT/builds.csv"
}

# --- E0: proxy calibration ----------------------------------------------------
echo "E0: calibrating the proxy"
python3 - "$OUT/e0_calibration.csv" "$DELAYS" <<'EOF'
import socket, subprocess, sys, threading, time, os, statistics
out, delays = sys.argv[1], sys.argv[2].split()
srv = socket.socket(); srv.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
srv.bind(("127.0.0.1", 0)); srv.listen(16); port = srv.getsockname()[1]
def echo():
    while True:
        c, _ = srv.accept()
        def h(c=c):
            while (d := c.recv(4096)):
                c.sendall(d)
        threading.Thread(target=h, daemon=True).start()
threading.Thread(target=echo, daemon=True).start()
binp = os.environ.get("BIN_NEW")
routes = []
for i, d in enumerate(delays):
    routes += ["-route", f"c{i},127.0.0.1:{63000+i},127.0.0.1:{port},{d}"]
p = subprocess.Popen([os.path.join(binp, "netemproxy")] + routes, stderr=subprocess.DEVNULL)
time.sleep(1)
with open(out, "w") as f:
    f.write("route,one_way_ms,sample,rtt_ms\n")
    for i, d in enumerate(delays):
        s = socket.create_connection(("127.0.0.1", 63000 + i)); s.setsockopt(socket.IPPROTO_TCP, socket.TCP_NODELAY, 1)
        for k in range(100):
            t = time.perf_counter(); s.sendall(b"x"); s.recv(1); rtt = (time.perf_counter() - t) * 1000
            if k >= 5:
                f.write(f"c{i},{d},{k},{rtt:.4f}\n")
        s.close()
p.kill()
EOF

# --- E1: probe accuracy and step response -------------------------------------
echo "E1: probe accuracy"
start_coord "$BIN_NEW" p2c e1 --rtt-probe-interval=1s
last=$((NWORKERS - 1))
step_from=$(echo "$DELAYS" | awk '{print $NF}')
echo "t,worker,rtt_ms,one_way_ms_w$last" >"$OUT/e1_rtt.csv"
for t in $(seq 0 119); do
	[ "$t" -eq 60 ] && curl -s "$CONTROL/delay?route=w$last&ms=0" >/dev/null
	delay=$step_from
	[ "$t" -ge 60 ] && delay=0
	curl -s "$OPS/worker-rtt" | python3 -c '
import sys, json
t, d = sys.argv[1], sys.argv[2]
for w, v in sorted(json.load(sys.stdin)["workers"].items()):
    print(f"{t},{w},{v:.4f},{d}")' "$t" "$delay" >>"$OUT/e1_rtt.csv"
	sleep 1
done
curl -s "$CONTROL/delay?route=w$last&ms=$step_from" >/dev/null
stop_coord

# --- E2 + E3: randomized complete blocks --------------------------------------
echo "tag,seconds,exit" >"$OUT/builds.csv"
for rep in $(seq 1 "$REPS"); do
	order=$(python3 -c "import random,sys; a=sys.argv[2].split(); random.Random(int(sys.argv[1])).shuffle(a); print(' '.join(a))" \
		"$((SEED + rep))" "$ARMS")
	echo "block $rep: $order"
	for arm in $order; do
		ver=${arm%%:*}
		sched=${arm#*:}
		tag="r${rep}-${ver}-${sched}"
		bin=$BIN_OLD
		[ "$ver" = new ] && bin=$BIN_NEW
		# shellcheck disable=SC2046
		start_coord "$bin" "$sched" "$tag" $(new_flags "$ver")
		build "$tag"
		stop_coord
		sleep 3
	done
done
echo "done: $OUT"
