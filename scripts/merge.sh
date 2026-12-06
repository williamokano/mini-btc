#!/usr/bin/env bash
# Merges island X into island Y's network by creating K bridges: K nodes of X
# (picked at random) also join Y's network (with its "seed" alias). With several
# bridges, losing one node does not split the network again. The rest happens on
# its own: Y's nodes re-query the DNS seed, find the bridges, compare work and
# reorganize.
#   usage: ./scripts/merge.sh a b [K=2]
set -euo pipefail
cd "$(dirname "$0")/.."
from=${1:?usage: merge.sh <source-island> <target-island> [bridges]}; to=${2:?}; k=${3:-${BRIDGES:-2}}
already=0
for c in $(docker compose ps -q "$from"); do
  docker inspect -f '{{range $n, $_ := .NetworkSettings.Networks}}{{$n}} {{end}}' "$c" | grep -q "minibtc_net_$to" && already=$((already + 1))
done
for c in $(docker compose ps -q "$from" | shuf); do
  [ "$already" -ge "$k" ] && break
  if ! docker inspect -f '{{range $n, $_ := .NetworkSettings.Networks}}{{$n}} {{end}}' "$c" | grep -q "minibtc_net_$to"; then
    docker network connect --alias seed "minibtc_net_$to" "$c"
    echo "== bridge: $(docker inspect -f '{{.Name}}' "$c" | sed 's#^/minibtc-##') now also on net_$to =="
    already=$((already + 1))
  fi
done
python3 scripts/snap.py wait-merged "$from" "$to" 120
