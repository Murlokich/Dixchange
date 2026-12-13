#!/usr/bin/env bash
# Runs one mode of bin/bench (MODE: throughput, the default, latency, or memory) for every symbol x structure pair,
# ROUNDS times each, one process per run. Each mode appends to its own file in the results directory DIR: <mode>.csv
# (memory also writes memory_series.csv and profiles/, and takes no warm-up). STRUCTURE_SET picks the structures:
# regular (the benchmarked ones, default), levelmap (the same with a price -> level hash map, named <structure>+map)
# or tuning (the parameter grid, replay.TuningStructures; run it on the tuning symbol: make bench-tuning). Each round
# runs all pairs once, in a new random order, so that no pair runs back to back and slow drift during the session
# (temperature, background load) spreads over all pairs evenly.
# Run it from the repository root, after building bin/bench: make bench-throughput, bench-latency, bench-memory or
# bench-tuning.
set -euo pipefail

MODE=${MODE:-throughput}
ROUNDS=${ROUNDS:-5}
WARMUP=${WARMUP:-1}
DIR=${DIR:-nasdaq-replay/results/final}
STRUCTURE_SET=${STRUCTURE_SET:-regular}
# Free text saying what these runs are for, written to the CSV's tag column.
TAG=${TAG:-}
# The CPUs bench may run on, as a taskset list, e.g. 0-11; empty: any. The make targets set it to the fast cores: on a
# CPU with fast and slow ones, a run that lands on a slow core is not comparable with the others (and the throughput
# mode's CPU counters, opened on the fast cores' counter unit, would miss its work there).
CPUS=${CPUS:-}
# The bench binary to run; another build can be compared with the current one (e.g. a build of an earlier commit).
BENCH=${BENCH:-./bin/bench}

# The structure names come from bench itself (replay.Structures, LevelMapStructures or TuningStructures). STRUCTURES
# overrides them, space-separated (e.g. STRUCTURES=array to rerun only the array).
if [[ -n ${STRUCTURES:-} ]]; then
	read -r -a STRUCTURES <<<"$STRUCTURES"
else
	mapfile -t STRUCTURES < <("$BENCH" list "$STRUCTURE_SET")
fi
# SYMBOLS overrides the symbols, space-separated. VYM is in the input too but not in the default: it is only for
# tuning structure parameters (see nasdaq-data/eda.ipynb). bench rejects any name it does not know.
read -r -a SYMBOLS <<<"${SYMBOLS:-AMZN BMNR B IREZ NVDQ}"

pairs=()
for symbol in "${SYMBOLS[@]}"; do
	for structure in "${STRUCTURES[@]}"; do
		pairs+=("$symbol $structure")
	done
done

bench=("$BENCH")
if [[ -n $CPUS ]]; then
	bench=(taskset -c "$CPUS" "$BENCH")
	echo "running on CPUs $CPUS"
fi

total=$((ROUNDS * ${#pairs[@]}))
done_runs=0
for round in $(seq 1 "$ROUNDS"); do
	while read -r symbol structure; do
		done_runs=$((done_runs + 1))
		printf '[round %d/%d, run %d/%d] ' "$round" "$ROUNDS" "$done_runs" "$total"
		if [[ $MODE == memory ]]; then
			"${bench[@]}" memory "$structure" "$symbol" "$TAG" "$DIR"
		else
			"${bench[@]}" "$MODE" "$structure" "$symbol" "$WARMUP" "$TAG" "$DIR"
		fi
	done < <(printf '%s\n' "${pairs[@]}" | shuf)
done
echo "done: $total runs appended to $DIR/$MODE.csv"
