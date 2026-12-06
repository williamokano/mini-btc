#!/usr/bin/env bash
# Script for the 3-island experiment (see docker-compose.yml):
#
#   phase 0 (optional, TRUNK s): the 3 islands start merged and build a common trunk
#   phase 1 (ISOLATED s): triple split-brain, each island mines its own branch
#   phase 2 (AB s): A and B join; meanwhile island C receives many txs
#   phase 3: C joins the larger pool -> reorg on C; trunk txs survive
#   phase 4: a new node starts from genesis, discovers the network and syncs
#
# Follow it live at http://localhost:18080
#   usage: ./scripts/experiment.sh            (TRUNK=60 ISOLATED=90 AB=90 by default)
#          TRUNK=0 ./scripts/experiment.sh    (islands isolated since genesis)
set -euo pipefail
cd "$(dirname "$0")/.."
TRUNK=${TRUNK:-60}; ISOLATED=${ISOLATED:-90}; AB=${AB:-90}

hr() { printf '\n\033[1;33m== %s ==\033[0m\n' "$*"; }
countdown() { for ((i = $1; i > 0; i -= 30)); do sleep $((i < 30 ? i : 30)); ./scripts/status.sh | head -1; done; }

hr "preparing: clean environment"
docker compose --profile late --profile tools down -v --remove-orphans >/dev/null 2>&1 || true
docker compose up -d --build >/dev/null 2>&1
until curl -sf localhost:18080/api/snapshot >/dev/null; do sleep 1; done
want=$(docker compose ps -q a b c | wc -l)
until [ "$(curl -s localhost:18080/api/snapshot | python3 -c 'import json,sys;print(sum(n["online"] for n in json.load(sys.stdin)["nodes"]))')" -ge "$want" ]; do sleep 1; done
echo "$want nodes online. Topology: http://localhost:18080   Explorer: http://localhost:18080/explorer/"

if [ "$TRUNK" -gt 0 ]; then
  hr "phase 0: islands merged for ${TRUNK}s (common trunk)"
  ./scripts/merge.sh a b >/dev/null; ./scripts/merge.sh c a >/dev/null
  countdown "$TRUNK"
  ./scripts/split.sh a b; ./scripts/split.sh c a
fi

hr "phase 1: three islands isolated for ${ISOLATED}s"
countdown "$ISOLATED"
./scripts/status.sh

hr "phase 2: A and B join; island C receives many transactions for ${AB}s"
./scripts/merge.sh a b
txlog=$(mktemp)
docker compose run --rm --entrypoint txgen wallet -node http://c:8080 \
  -from alice,bob,carol,dave,erin,frank -to erin,frank,gina,hugo -rate 40 -outputs 10 \
  -duration "${AB}s" >"$txlog" 2>&1 &
txpid=$!
countdown "$AB"
wait $txpid || true
grep -E "done:" "$txlog" || tail -2 "$txlog"
./scripts/status.sh

hr "phase 3: island C joins the larger pool"
./scripts/merge.sh c a
./scripts/status.sh
echo "reorgs on island C nodes:"
docker compose logs c 2>&1 | grep REORG | sed 's/^.*\[reorg\] /  /' | sort | uniq -c | sort -rn | head -3

hr "phase 4: a new node starts from genesis"
docker compose --profile late up -d late >/dev/null 2>&1
python3 scripts/snap.py wait-synced late 180
./scripts/status.sh
rm -f "$txlog"
