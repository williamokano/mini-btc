#!/usr/bin/env bash
# Remove TODAS as pontes da ilha X para a rede da ilha Y: ./scripts/split.sh a b
set -euo pipefail
cd "$(dirname "$0")/.."
from=${1:?uso: split.sh <ilha-origem> <ilha-destino>}; to=${2:?}
for c in $(docker compose ps -q "$from"); do
  if docker inspect -f '{{range $n, $_ := .NetworkSettings.Networks}}{{$n}} {{end}}' "$c" | grep -q "minibtc_net_$to"; then
    docker network disconnect "minibtc_net_$to" "$c"
    echo "ponte $(docker inspect -f '{{.Name}}' "$c" | sed 's#^/minibtc-##') -> net_$to removida"
  fi
done
