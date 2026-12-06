#!/usr/bin/env bash
# Scenario "three islands, then the smallest becomes the main chain", in phases:
#
#   ./scripts/scenario.sh split    removes every bridge; separate txs on each island
#   ./scripts/scenario.sh ab       reconnects A<->B (C stays isolated)
#   ./scripts/scenario.sh c-load   stops A/B txs; MANY txs on C (shows txs add no "weight")
#   ./scripts/scenario.sh c-power  pauses A/B miners and boosts C until C has MORE WORK
#   ./scripts/scenario.sh c-merge  reconnects C: A and B reorganize onto C's chain
#   ./scripts/scenario.sh restore  removes the boost, unpauses miners, stops generators
#
# Tx logs (for scripts/feemarket.py) go to $OUT (default /tmp/minibtc-scenario).
set -euo pipefail
cd "$(dirname "$0")/.."
OUT=${OUT:-/tmp/minibtc-scenario}; mkdir -p "$OUT"; chmod 777 "$OUT"
hr() { printf '\n\033[1;33m== %s ==\033[0m\n' "$*"; }

txgen() { # txgen <name> <island> <sources> <rate/s> [extra args...]
  local name=$1 isl=$2 from=$3 rate=$4; shift 4
  docker rm -f "minibtc-txgen-$name" >/dev/null 2>&1 || true
  docker compose run -d --rm --no-deps --name "minibtc-txgen-$name" -v "$OUT:/out" --entrypoint txgen wallet \
    -node "http://$isl:8080" -from "$from" -to "$from" -outputs 2 -rate "$rate" -duration 60m \
    -log "/out/$name.jsonl" "$@" >/dev/null
  echo "generator $name: island $isl, source $from, $rate tx/s"
}
stopgen() { for n in "$@"; do docker stop "minibtc-txgen-$n" >/dev/null 2>&1 && echo "generator $n stopped" || true; done; }
work() { python3 - <<'PY'
import json, urllib.request
s = json.load(urllib.request.urlopen("http://localhost:18080/api/snapshot"))
isl = lambda n: n.rsplit("-", 1)[0]
for c in s["chains"]:
    islands = sorted({isl(n) for n in c["nodes"]})
    print(f"  islands {','.join(islands):<10} height {c['height']:>4} work {int(c['work']):>16,}  ({len(c['nodes'])} nodes)")
PY
}

case "${1:-}" in
split)
  hr "removing every bridge"
  ./scripts/split.sh a b; ./scripts/split.sh c a
  hr "separate transactions on each island"
  txgen a a alice,carol 3; txgen b b bob,dave 3; txgen c c erin,frank 3
  ;;
ab)
  hr "reconnecting A <-> B (C stays isolated)"
  ./scripts/merge.sh a b
  docker compose logs --since 30s a b 2>&1 | grep REORG | sed 's/^.*\[reorg\] /  /' | head -3
  ;;
c-load)
  hr "stopping txs on A/B; MANY txs on C (high and low fee)"
  stopgen a b
  txgen cload c erin,frank 20 -fee 0.0001 -fee-high 0.005 -high-pct 20
  ;;
c-power)
  hr "pausing the A and B miners; boosting C (+4 threads)"
  docker compose pause miner-a miner-b >/dev/null
  docker rm -f minibtc-miner-c-boost >/dev/null 2>&1 || true
  docker compose run -d --rm --no-deps --name minibtc-miner-c-boost miner-c \
    -node http://c:8080 -payout erin,frank -threads 4 -tag boost -max-txs "${MAX_TXS:-50}" >/dev/null
  echo "waiting for C's work to exceed A+B's..."
  until python3 - <<'PY'
import json, sys, urllib.request
s = json.load(urllib.request.urlopen("http://localhost:18080/api/snapshot"))
best = s["chains"][0]
sys.exit(0 if all(n.startswith("c-") for n in best["nodes"]) else 1)
PY
  do sleep 5; done
  work
  ;;
c-merge)
  hr "reconnecting C to the rest of the network"
  ./scripts/merge.sh c a
  docker compose logs --since 40s a b 2>&1 | grep REORG | sed 's/^.*\[reorg\] /  /' | sort | uniq -c | sort -rn | head -3
  ;;
restore)
  hr "back to normal"
  docker rm -f minibtc-miner-c-boost >/dev/null 2>&1 || true
  docker compose unpause miner-a miner-b >/dev/null 2>&1 || true
  stopgen a b c cload
  ;;
work) work ;;
*) sed -n '2,12p' "$0"; exit 1 ;;
esac
