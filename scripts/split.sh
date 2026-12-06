#!/usr/bin/env bash
# Removes ALL bridges from island X to island Y's network: ./scripts/split.sh a b
set -euo pipefail
cd "$(dirname "$0")/.."
from=${1:?usage: split.sh <source-island> <target-island>}; to=${2:?}
for c in $(docker compose ps -q "$from"); do
  if docker inspect -f '{{range $n, $_ := .NetworkSettings.Networks}}{{$n}} {{end}}' "$c" | grep -q "minibtc_net_$to"; then
    docker network disconnect "minibtc_net_$to" "$c"
    echo "bridge $(docker inspect -f '{{.Name}}' "$c" | sed 's#^/minibtc-##') -> net_$to removed"
  fi
done
