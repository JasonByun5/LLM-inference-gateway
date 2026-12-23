set -euo pipefail
cd "$(dirname "$0")/.."

RATES=(${RATES:-0.5 1 2})
REPS=${REPS:-3}
DURATION=${DURATION:-30s}
WORKLOADS=(${WORKLOADS:-sessions unique})
CSV=${CSV:-loadgen.csv}
SLOTS=${SLOTS:-4}
PORTS=(${PORTS:-9001 9002 9003})
OVERLAP_WEIGHT=${OVERLAP_WEIGHT:-6}
LOAD_PENALTY=${LOAD_PENALTY:-5}
ONE="http://127.0.0.1:${PORTS[0]}"
ALL=""
for port in "${PORTS[@]}"; do
	ALL="${ALL:+$ALL,}http://127.0.0.1:${port}"
done
ROOT="/tmp/llm-gateway-bench"
LOGS="$ROOT/logs"
mkdir -p "$LOGS" bin

go build -o bin/gateway ./cmd/gateway
go build -o bin/loadgen ./cmd/loadgen

for port in "${PORTS[@]}"; do
	if ! curl -sf -o /dev/null "http://127.0.0.1:${port}/health"; then
		echo "llama-server is not healthy on :${port}" >&2
		exit 1
	fi
done

for port in "${PORTS[@]}"; do
	python3 - "$port" <<'PY' || exit 1
import json, sys, time, urllib.request
port = sys.argv[1]
prefix = f"Cache check {time.time_ns()}. " + "The quick brown fox jumps over the lazy dog. " * 40

def ask(question):
    body = json.dumps({"messages": [{"role": "user", "content": prefix + question}],
                       "max_tokens": 1, "cache_prompt": True}).encode()
    req = urllib.request.Request(f"http://127.0.0.1:{port}/v1/chat/completions", body,
                                 {"Content-Type": "application/json"})
    with urllib.request.urlopen(req, timeout=120) as resp:
        return json.load(resp).get("timings") or {}

ask("First question.")
t = ask("Second question.")
cached, evaluated = t.get("cache_n", 0), t.get("prompt_n", 0)
if cached <= evaluated:
    sys.exit(f"llama-server on :{port} does not reuse a shared prompt prefix: the second of two "
             f"prompts with the same opening took {cached} tokens from cache and evaluated {evaluated}.\n"
             "No routing policy can show a cache benefit on this server. "
             "Restart it with --swa-full (README, \"Run against llama.cpp\").")
PY
done

if (echo >/dev/tcp/127.0.0.1/8080) >/dev/null 2>&1; then
	echo "port 8080 is already in use. Stop the gateway already running there, then run this again." >&2
	exit 1
fi

gw_pid=""
cleanup() {
	if [[ -n "${gw_pid}" ]] && kill -0 "$gw_pid" 2>/dev/null; then
		kill "$gw_pid" 2>/dev/null || true
		wait "$gw_pid" 2>/dev/null || true
	fi
	gw_pid=""
}
trap cleanup EXIT

start_gateway() {
	local policy=$1
	local backends=$2
	local log=$3
	cleanup
	local args=(-backends "$backends" -policy "$policy" -slots "$SLOTS" -llama)
	if [[ "$policy" == "cache-aware" ]]; then
		args+=(-cache-block-size 256 -overlap-weight "$OVERLAP_WEIGHT" -load-penalty "$LOAD_PENALTY")
	fi
	./bin/gateway "${args[@]}" >"$log" 2>&1 &
	gw_pid=$!
	local i
	for i in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20; do
		if (echo >/dev/tcp/127.0.0.1/8080) >/dev/null 2>&1; then
			return 0
		fi
		sleep 0.2
	done
	echo "gateway failed to listen. log: $log" >&2
	tail -n 30 "$log" >&2 || true
	exit 1
}

policies=(control round-robin least-inflight cache-aware)
npolicies=${#policies[@]}

for workload in "${WORKLOADS[@]}"; do
	for rate in "${RATES[@]}"; do
		for ((rep = 1; rep <= REPS; rep++)); do
			for ((k = 0; k < npolicies; k++)); do
				policy=${policies[$(((k + rep - 1) % npolicies))]}
				backends="$ALL"
				gw_policy="$policy"
				if [[ "$policy" == "control" ]]; then
					backends="$ONE"
					gw_policy="round-robin"
				fi
				echo "---- workload=${workload} rate=${rate} policy=${policy} rep=${rep}"
				start_gateway "$gw_policy" "$backends" "$LOGS/${workload}-${policy}-r${rate}-rep${rep}.log"
				./bin/loadgen \
					-rate "$rate" \
					-duration "$DURATION" \
					-workload "$workload" \
					-policy "$policy" \
					-label "rep${rep}" \
					-max-tokens 16 \
					-csv "$CSV"
			done
		done
	done
done

cleanup
trap - EXIT

python3 - "$CSV" <<'PY'
import csv, sys
from collections import defaultdict
path = sys.argv[1]
groups = defaultdict(list)
skipped = 0
with open(path, newline="") as f:
    for row in csv.DictReader(f):
        if not row.get("workload"):
            continue
        # Rows without cached_pct were recorded before loadgen measured cache
        # hits and salted its prompts. They are not comparable with new rows.
        if not row.get("cached_pct"):
            skipped += 1
            continue
        groups[(row["workload"], row["policy"], row["rate"])].append(row)

print("\nmean of the per-run medians (ttft_p50 / total_p50, milliseconds)")
print("cached% is the share of prompt tokens the workers took from their KV cache")
print(f"{'workload':8} {'policy':16} {'rate':6} {'reps':4} {'cached%':8} {'ttft_p50':10} {'total_p50':10} {'ok':8}")
for key in sorted(groups, key=lambda k: (k[0], float(k[2]), k[1])):
    rows = groups[key]
    def mean(col):
        return sum(float(r[col]) for r in rows) / len(rows)
    print(f"{key[0]:8} {key[1]:16} {key[2]:6} {len(rows):4} {mean('cached_pct'):8.1f} {mean('ttft_p50'):10.1f} {mean('total_p50'):10.1f} {mean('ok'):8.1f}")
if skipped:
    print(f"\nleft out {skipped} older rows that have no cached_pct")
PY
