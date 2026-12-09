#!/usr/bin/env bash
# Runs the throughput mode of bin/bench for every symbol x structure pair, ROUNDS times each, one process per run,
# appending to OUT. Each round runs all pairs once, in a new random order, so that no pair runs back to back and slow
# drift during the session (temperature, background load) spreads over all pairs evenly.
# Run it from the repository root, after building bin/bench: make bench-throughput.
set -euo pipefail

ROUNDS=${ROUNDS:-5}
WARMUP=${WARMUP:-1}
OUT=${OUT:-nasdaq-replay/results/metrics.csv}

# The names bench accepts (replay.Structures, replay.Symbols); bench rejects any name it does not know.
STRUCTURES=(google/btree btree rbtree avltree skiplist array)
SYMBOLS=(AMZN BMNR B IREZ NVDQ)

pairs=()
for symbol in "${SYMBOLS[@]}"; do
	for structure in "${STRUCTURES[@]}"; do
		pairs+=("$symbol $structure")
	done
done

mkdir -p "$(dirname "$OUT")"
total=$((ROUNDS * ${#pairs[@]}))
done_runs=0
for round in $(seq 1 "$ROUNDS"); do
	while read -r symbol structure; do
		done_runs=$((done_runs + 1))
		printf '[round %d/%d, run %d/%d] ' "$round" "$ROUNDS" "$done_runs" "$total"
		./bin/bench throughput "$structure" "$symbol" "$WARMUP" "$OUT"
	done < <(printf '%s\n' "${pairs[@]}" | shuf)
done
echo "done: $total runs appended to $OUT"
